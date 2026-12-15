package Xtrachain::Backup;

# Backup operations on top of Percona XtraBackup: full and incremental
# backups, chain preparation, verification, listing, retention and restore.
#
# Layout under backup_root:
#   <YYYYMMDD-HHMMSS>-full/
#   <YYYYMMDD-HHMMSS>-inc/
#      manager.json            what this tool knows about the backup
#      xtrabackup_checkpoints  written by xtrabackup (from_lsn/to_lsn)
#
# Restore and validate never prepare the live chain: they stage a copy, prepare
# the copy, and use that. That is what lets a chain keep taking increments while
# still being restorable on demand.
use strict;
use warnings;
use Cwd ();
use File::Basename ();
use File::Find ();
use File::Path qw(make_path remove_tree);
use File::Spec ();
use Digest::SHA ();
use Fcntl qw(O_RDWR O_CREAT LOCK_EX LOCK_NB LOCK_UN);
use JSON::PP ();
use POSIX qw(strftime mktime);

my $NAME_RE = qr/\A(\d{8}-\d{6})-(full|inc)\z/;

sub new {
    my ($class, %args) = @_;
    return bless {
        config     => $args{config},
        log        => $args{log},
        run        => $args{run},
        force      => $args{force} ? 1 : 0,
        yes        => $args{yes} ? 1 : 0,
        keep_stage => $args{keep_stage} ? 1 : 0,
    }, $class;
}

sub config { $_[0]{config} }
sub log    { $_[0]{log} }
sub run    { $_[0]{run} }

sub root {
    my $self = shift;
    my $root = $self->config->backup_root;

    unless (-d $root) {
        eval { make_path($root); 1 } or do {
            my $why = $@ || 'mkdir failed';
            $why =~ s/\s+\z//;
            die "cannot create the backup root $root: $why\n"
                . "backup_root may point anywhere, but this account has to be able to write there;\n"
                . "create the directory once and give it to the service account:\n"
                . "  install -d -o xtrachain -g mysql -m 0750 '$root'\n";
        };
        eval { chmod 0700, $root };    # backups hold the database itself
    }

    unless (-w $root && -x $root) {
        my $account = (getpwuid $<)[0] || "uid $<";
        die "the backup root $root is not writable by $account;\n"
            . "an existing directory is never re-owned behind your back, so fix it once:\n"
            . "  chown -R xtrachain:mysql '$root'\n";
    }

    return $root;
}

# The scheduler state, so a restore can tell the next backup (scheduled or from
# the CLI) that the chain is gone and a full one has to come first.
sub chain_state {
    my $self = shift;
    require Xtrachain::Schedule;
    return Xtrachain::Schedule->new(
        file => File::Spec->catfile($self->config->state_dir, 'schedule.json'));
}

# ---------------------------------------------------------------- metadata --

sub read_meta {
    my ($self, $dir) = @_;
    my $file = File::Spec->catfile($dir, 'manager.json');
    return undef unless -f $file;
    open my $fh, '<', $file or return undef;
    my $raw = do { local $/; <$fh> };
    close $fh;
    my $data = eval { JSON::PP->new->utf8->decode($raw) };
    return ref $data eq 'HASH' ? $data : undef;
}

# Written to a temporary file and renamed into place, so an interrupted write
# leaves the old record (or no record) and never half a JSON file.
sub write_meta {
    my ($self, $dir, $meta) = @_;
    make_path($dir) unless -d $dir;
    my $file = File::Spec->catfile($dir, 'manager.json');
    my $tmp  = "$file.tmp.$$";
    open my $fh, '>', $tmp or die "cannot write $tmp: $!\n";
    print {$fh} JSON::PP->new->utf8->canonical->pretty->encode($meta);
    close $fh or do { unlink $tmp; die "cannot write $tmp: $!\n" };
    rename $tmp, $file or do { unlink $tmp; die "cannot write $file: $!\n" };
    return 1;
}

# A backup holds a directory tree that no one else can complete for us. The
# manifest is the SHA-256 of every data file, recorded when the backup ends, so
# a later verify or restore can prove the bytes are still the ones written.
# Files that xtrabackup or this tool rewrites after that point are left out.
my %MANIFEST_SKIP = map { $_ => 1 }
    qw(manager.json xtrabackup_checkpoints xtrabackup_info xtrabackup_logfile);

sub _tree_files {
    my ($self, $dir, $skip) = @_;
    my @paths;
    File::Find::find(
        {   no_chdir => 1,
            wanted   => sub {
                return unless -f $_;
                my $rel = File::Spec->abs2rel($_, $dir);
                $rel =~ tr{\\}{/};
                return if $skip && $skip->{$rel};
                return if $rel =~ /(?:\A|\/)\./ || $rel =~ /\.tmp\.\d+\z/;
                push @paths, $rel;
            },
        },
        $dir,
    );
    return sort @paths;
}

# SHA-256 over the sorted "hash size path" lines of every file under $dir.
sub tree_digest {
    my ($self, $dir, $skip) = @_;
    return undef unless -d $dir;
    my $ctx = Digest::SHA->new(256);
    my ($files, $bytes) = (0, 0);
    for my $rel ($self->_tree_files($dir, $skip)) {
        my $file = File::Spec->catfile($dir, split m{/}, $rel);
        open my $fh, '<:raw', $file or return undef;
        my $sha = Digest::SHA->new(256);
        $sha->addfile($fh);
        close $fh;
        my $size = -s $file;
        $ctx->add($sha->hexdigest . '  ' . $size . '  ' . $rel . "\n");
        $files++;
        $bytes += $size;
    }
    return { algorithm => 'sha256', files => $files, bytes => $bytes,
             digest => $ctx->hexdigest };
}

# The manifest of one backup: its data files only.
sub dir_manifest {
    my ($self, $dir) = @_;
    return $self->tree_digest($dir, \%MANIFEST_SKIP);
}

# The files a restore has to place in the datadir, for the check after the
# copy: the backup's own records, backup-my.cnf and the binlog index that
# xtrabackup --copy-back skips or writes again are not part of the restored
# database and are left out.
sub _copy_skip {
    my ($self, $rel) = @_;
    return 0 if $rel =~ m{/};
    return 1 if $rel eq 'manager.json' || $rel eq 'backup-my.cnf';
    return 1 if $rel =~ /\Axtrabackup_/ || $rel =~ /\.index\z/;
    return 0;
}

# Per-file SHA-256 and size of the files a restore copies, for the copy check.
sub _file_hashes {
    my ($self, $dir) = @_;
    return undef unless -d $dir;
    my %out;
    for my $rel ($self->_tree_files($dir, undef)) {
        next if $self->_copy_skip($rel);
        my $file = File::Spec->catfile($dir, split m{/}, $rel);
        open my $fh, '<:raw', $file or return undef;
        my $sha = Digest::SHA->new(256);
        $sha->addfile($fh);
        close $fh;
        $out{$rel} = $sha->hexdigest . ' ' . (-s $file);
    }
    return \%out;
}

# Every data file of the prepared backup must be in the datadir with the same
# hash. Extra files that were already in the datadir are not part of the check.
sub verify_copy {
    my ($self, $source, $datadir) = @_;
    my $want = $self->_file_hashes($source);
    my $got  = $self->_file_hashes($datadir);
    return (undef, 0) unless $want && $got;
    my @bad;
    for my $rel (sort keys %$want) {
        push @bad, $rel if !defined $got->{$rel} || $got->{$rel} ne $want->{$rel};
    }
    return (\@bad, scalar keys %$want);
}

# One lock for the backup root: two backups or a backup and a restore must
# never work on the same chain at the same time, whether they come from the UI,
# the scheduler or the command line.
sub with_lock {
    my ($self, $what, $code) = @_;
    return $code->() if $self->run->dry_run;
    my $root = $self->root;
    my $path = File::Spec->catfile($root, '.lock');
    sysopen my $fh, $path, O_RDWR | O_CREAT, 0600
        or die "cannot open the lock file $path: $!\n";
    unless (flock $fh, LOCK_EX | LOCK_NB) {
        close $fh;
        die "another backup or restore is already running; wait for it to finish\n";
    }
    print {$fh} "$$\n";
    my $want = wantarray;
    my @result;
    my $ok = eval { @result = $code->(); 1 };
    my $err = $@;
    flock $fh, LOCK_UN;
    close $fh;
    die $err unless $ok;
    return $want ? @result : $result[0];
}

sub read_checkpoints {
    my ($self, $dir) = @_;
    my $file = File::Spec->catfile($dir, 'xtrabackup_checkpoints');
    my %cp;
    return \%cp unless -f $file;
    open my $fh, '<', $file or return \%cp;
    while (my $line = <$fh>) {
        chomp $line;
        next unless $line =~ /\A([A-Za-z0-9_]+)\s*=\s*(.*)\z/;
        $cp{$1} = $2;
    }
    close $fh;
    return \%cp;
}

sub dir_size {
    my ($self, $dir) = @_;
    my $total = 0;
    File::Find::find(
        {   no_chdir => 1,
            wanted   => sub { $total += -s $_ if -f $_ },
        },
        $dir,
    );
    return $total;
}

sub human_size {
    my $bytes = shift || 0;
    my @units = (qw(B KiB MiB GiB TiB));
    my $i = 0;
    while ($bytes >= 1024 && $i < $#units) {
        $bytes /= 1024;
        $i++;
    }
    return $i == 0 ? sprintf('%d %s', $bytes, $units[$i])
                   : sprintf('%.1f %s', $bytes, $units[$i]);
}

# -------------------------------------------------------------------- scan --

sub entries {
    my $self = shift;
    my $root = $self->root;

    opendir my $dh, $root or die "cannot read backup root $root: $!\n";
    my @names = grep { /\A\d{8}-\d{6}-(?:full|inc)\z/ && -d File::Spec->catdir($root, $_) }
        readdir $dh;
    closedir $dh;

    my @entries;
    for my $name (sort @names) {
        my ($stamp, $type) = $name =~ $NAME_RE;
        my $dir = File::Spec->catdir($root, $name);
        push @entries, {
            name        => $name,
            dir         => $dir,
            stamp       => $stamp,
            type        => $type,
            meta        => $self->read_meta($dir),
            checkpoints => $self->read_checkpoints($dir),
        };
    }
    return \@entries;
}

sub find {
    my ($self, $name) = @_;
    return undef unless defined $name;
    my ($entry) = grep { $_->{name} eq $name } @{ $self->entries };
    return $entry;
}

sub latest_entry {
    my ($self) = @_;
    my $entries = $self->entries;
    return @$entries ? $entries->[-1] : undef;
}

# A backup that finished and has checkpoints, so its data is complete. A failed
# run leaves an almost empty directory behind: nothing can be built on it or
# restored from it.
sub restorable {
    my ($self, $entry) = @_;
    return 0 unless $entry;
    my $meta = $entry->{meta} || {};
    return 0 if defined $meta->{status} && $meta->{status} ne 'ok';
    my $cp = $entry->{checkpoints} || {};
    return defined $cp->{to_lsn} && length $cp->{to_lsn} ? 1 : 0;
}

# A backup an increment may build on: complete, and not already prepared (a
# prepared base cannot take another increment).
sub usable {
    my ($self, $entry) = @_;
    return 0 unless $self->restorable($entry);
    my $cp = $entry->{checkpoints} || {};
    return 0 if ($cp->{backup_type} || '') =~ /prepared/;
    return 1;
}

# The newest backup an increment can build on. Failed and prepared backups are
# skipped (with a warning), so one bad run cannot poison the rest of the chain.
sub chain_tip {
    my ($self) = @_;
    my $entries = $self->entries;
    return undef unless @$entries;

    my $newest = $entries->[-1];
    my @usable = grep { $self->usable($_) } @$entries;

    if (!@usable) {
        $self->log->warn("no usable backup to build on; newest is $newest->{name}");
        return undef;
    }

    my $tip = $usable[-1];
    if ($tip->{name} ne $newest->{name}) {
        my @skipped = map { $_->{name} } grep { !$self->usable($_) } @$entries;
        $self->log->warn('skipping unusable backup(s): ' . join(', ', @skipped));
    }
    return $tip;
}

# The full backup and the increments up to (and including) $name.
sub chain_for {
    my ($self, $name) = @_;
    my $entries = $self->entries;
    my %by_name = map { $_->{name} => $_ } @$entries;
    my $start   = $by_name{$name};
    die "no backup named $name under " . $self->root . "\n" if !$start;

    # The chain is followed through the basedir each backup recorded. The order
    # of the names is not enough: two backups can share a second, and then a new
    # full sorts in front of an increment that belongs to the older one. A backup
    # from before basedir was recorded falls back to the newest finished full in
    # front of it, which is what the names say.
    my (@chain, %seen);
    my $current = $start;
    while ($current && !$seen{$current->{name}}) {
        $seen{$current->{name}} = 1;
        unshift @chain, $current;
        last if $current->{type} eq 'full';
        my $base = $current->{meta}{basedir};
        if (defined $base && length $base && $by_name{$base}
            && !$seen{$base} && $self->restorable($by_name{$base})) {
            $current = $by_name{$base};
            next;
        }
        $current = $self->_full_before($entries, $current);
    }

    die "no finished full backup before $name, so it cannot be restored\n"
        if !@chain || $chain[0]{type} ne 'full' || !$self->restorable($chain[0]);

    return \@chain;
}

# The newest finished full backup in front of $entry in the list. It is the
# fallback for an increment that recorded no basedir.
sub _full_before {
    my ($self, $entries, $entry) = @_;
    my $index = -1;
    for my $i (0 .. $#$entries) {
        $index = $i if $entries->[$i]{name} eq $entry->{name};
    }
    for my $i (reverse 0 .. $index - 1) {
        next unless $entries->[$i]{type} eq 'full';
        next unless $self->restorable($entries->[$i]);
        return $entries->[$i];
    }
    return undef;
}

# ---------------------------------------------------------------- commands --

# The directory the next backup takes. A job carries its id in the environment
# (Xtrachain::Jobs sets it), so a backup started from the UI or the scheduler is named
# after the job that made it: the row in the table and its log then share one
# name. Without a job the clock names it.
sub _backup_name {
    my ($self, $kind) = @_;
    my $job = $ENV{XTRACHAIN_JOB_ID} || '';
    return $job if $job =~ /\A[0-9]{8}-[0-9]{6}-\Q$kind\E\z/;
    return strftime('%Y%m%d-%H%M%S', localtime) . "-$kind";
}

# ----------------------------------------------------------------- replica --

# Does this host need --slave-info? "auto" asks MySQL first, then looks for a
# relay log in the datadir, which only a replica keeps.
sub replica_info {
    my ($self) = @_;
    my $mode = $self->config->replica_mode;
    return { on => 1, why => 'set in the configuration' } if $mode eq 'on';
    return { on => 0, why => 'set to off in the configuration' } if $mode eq 'off';

    if (my $status = $self->_replica_from_status) {
        return $status;
    }
    if (my $why = $self->_replica_from_relay_log) {
        return { on => 1, why => $why };
    }
    return { on => 0, why => 'no replica channel and no relay log in the datadir' };
}

# The client reads the same option file as xtrabackup, so a stored password and
# the socket are honoured. SHOW REPLICA STATUS needs MySQL 8.0.22 or newer;
# SHOW SLAVE STATUS covers the rest. Undef means the client is missing or could
# not run, so the caller falls back to the datadir.
sub _replica_from_status {
    my ($self) = @_;
    my $client = _find_program('mysql') or return undef;

    $self->apply_password_env;
    my @defaults = $self->defaults_args;
    for my $query ('SHOW REPLICA STATUS', 'SHOW SLAVE STATUS') {
        my ($lines, $rc) = $self->run->capture(
            $client, @defaults, '--batch', '--skip-column-names', '-e', $query);
        next unless defined $rc && $rc == 0;
        for my $line (@{ $lines || [] }) {
            return { on => 1, why => 'this server has a replica channel' }
                if defined $line && $line =~ /\S/;
        }
        return { on => 0, why => 'the server has no replica channel' };
    }
    return undef;
}

sub _replica_from_relay_log {
    my ($self) = @_;
    my $datadir = $self->config->datadir;
    return undef unless length $datadir && -d $datadir;

    opendir my $dh, $datadir or return undef;
    my @names = sort readdir $dh;
    closedir $dh;
    for my $name (@names) {
        next unless $name =~ /(?:^|-)relay(?:-bin)?\.(?:index|\d+)\z/;
        return "the datadir holds a relay log ($name)";
    }
    return undef;
}

sub _find_program {
    my $name = shift;
    for my $dir (split /:/, $ENV{PATH} || '') {
        next unless length $dir;
        my $path = File::Spec->catfile($dir, $name);
        return $path if -f $path && -x _;
    }
    return undef;
}

# --safe-slave-backup goes with --slave-info: xtrabackup 8.0 refuses the flag
# alone when GTID is off and the SQL thread has workers (the default). An
# operator who typed their own version keeps it, timeout and all.
sub slave_info_args {
    my ($self) = @_;
    my $info = $self->replica_info;
    return () unless $info->{on};

    $self->log->info("replica ($info->{why}): adding --slave-info");
    $self->{slave_info} = 1;
    my @args = ('--slave-info');
    push @args, '--safe-slave-backup'
        unless grep { /\A--safe-slave-backup/ } $self->config->extra_args;
    return @args;
}

# Put the flag in manager.json, so the backup says what it holds.
sub note_slave_info {
    my ($self, $dir, $meta) = @_;
    return unless $self->{slave_info};
    $meta->{slave_info} = 1;
    $self->write_meta($dir, $meta);
    return 1;
}

sub take_full {
    my ($self) = @_;
    return $self->with_lock('full backup', sub { $self->_take_full(@_) });
}

sub _take_full {
    my ($self) = @_;
    $self->apply_password_env;
    $self->check_datadir_access;
    $self->check_free_space($self->root, $self->config->datadir, 'full backup');
    my $cfg   = $self->config;
    my $name  = $self->_backup_name('full');
    my $stamp = substr $name, 0, 15;
    my $dir   = File::Spec->catdir($self->root, $name);

    die "backup directory already exists: $dir\n" if -e $dir;

    $self->log->info("full backup $name -> $dir");
    my $started = time;
    my $rc = $self->run->run(
        $cfg->xtrabackup_bin,
        $self->defaults_args,
        '--backup',
        '--target-dir=' . $dir,
        $self->slave_info_args,
        $self->tuning_args,
    );
    $self->cleanup_defaults;

    return 0 if $self->run->dry_run;

    if ($rc != 0) {
        $self->write_meta($dir, {
            name => $name, type => 'full', status => 'failed', exit => $rc,
            started => $stamp, finished => strftime('%Y%m%d-%H%M%S', localtime),
        });
        $self->log->error("xtrabackup exited $rc; partial backup left in $dir");
        # A full backup that did not finish is never a base, and it is not part
        # of the chain either: the chain still ends at the last backup that
        # finished, so increments can go on from there. take_incremental checks
        # that chain before it starts.
        $self->log->warn("$name failed and is skipped; the chain still ends at the"
            . ' last finished backup');
        return 1;
    }

    my $full_meta = $self->record($name, $dir, 'full', $started, undef);
    $self->note_slave_info($dir, $full_meta);
    if (($full_meta->{status} || '') ne 'ok') {
        $self->log->error("full backup $name did not leave a complete backup; marked failed");
        return 1;
    }
    $self->chain_state->clear_full_required;    # a full backup starts a new chain
    return 0;
}

sub take_incremental {
    my ($self) = @_;
    return $self->with_lock('incremental backup', sub { $self->_take_incremental(@_) });
}

sub _take_incremental {
    my ($self) = @_;
    $self->apply_password_env;
    $self->check_datadir_access;
    $self->check_free_space($self->root, $self->config->datadir, 'incremental backup');
    my $cfg = $self->config;

    if (my $why = $self->chain_state->full_required) {
        die "a full backup must come first ($why); the chain was reset by that"
            . " restore and the datadir changed, so the old chain cannot continue —"
            . " take a full backup first (`xtrachain full`)\n";
    }

    my $tip = $self->chain_tip
        or die "no full backup found; run `xtrachain full` first\n";
    if (($tip->{checkpoints}{backup_type} || '') =~ /prepared/) {
        die "$tip->{name} is already prepared and cannot take more increments\n";
    }

    # The chain, not the list, decides: a failed full is skipped above, so an
    # increment still goes on from the last backup that finished. The check reads
    # the recorded checkpoints only and costs nothing.
    if (my @problems = $self->_chain_problems($tip->{name})) {
        die "the chain ending at $tip->{name} is broken ($problems[0]);"
            . " take a full backup first (`xtrachain full`)\n";
    }

    my $name  = $self->_backup_name('inc');
    my $stamp = substr $name, 0, 15;
    my $dir   = File::Spec->catdir($self->root, $name);
    die "backup directory already exists: $dir\n" if -e $dir;

    $self->log->info("incremental backup $name based on $tip->{name}");
    my $started = time;
    my $rc = $self->run->run(
        $cfg->xtrabackup_bin,
        $self->defaults_args,
        '--backup',
        '--target-dir=' . $dir,
        '--incremental-basedir=' . $tip->{dir},
        $self->slave_info_args,
        $self->tuning_args,
    );
    $self->cleanup_defaults;

    return 0 if $self->run->dry_run;

    if ($rc != 0) {
        $self->write_meta($dir, {
            name => $name, type => 'inc', status => 'failed', exit => $rc,
            basedir => $tip->{name},
            started => $stamp, finished => strftime('%Y%m%d-%H%M%S', localtime),
        });
        $self->log->error("xtrabackup exited $rc; partial backup left in $dir");
        return 1;
    }

    # The increment must continue the chain it was built on. A mismatch means
    # another backup ran in between or the data is not what we asked for: such
    # an increment cannot be applied, so it is failed here and never offered as
    # a restore point.
    my $cp       = $self->read_checkpoints($dir);
    my $expected = $tip->{checkpoints}{to_lsn};
    my $actual   = $cp->{from_lsn};
    if (defined $expected && defined $actual && $expected ne $actual) {
        $self->write_meta($dir, {
            name => $name, type => 'inc', status => 'failed', reason => 'lsn-mismatch',
            basedir => $tip->{name}, from_lsn => $actual, to_lsn => $cp->{to_lsn},
            started => $stamp, finished => strftime('%Y%m%d-%H%M%S', localtime),
        });
        $self->log->error(
            "LSN mismatch: $tip->{name} ends at $expected but $name starts at $actual; "
            . 'marked failed, the chain still ends at the last good backup'
        );
        return 1;
    }

    my $meta = $self->record($name, $dir, 'inc', $started, $tip->{name});
    $self->note_slave_info($dir, $meta);
    if (($meta->{status} || '') ne 'ok') {
        $self->log->error("incremental $name did not leave a complete backup; marked failed");
        return 1;
    }

    return 0;
}

sub record {
    my ($self, $name, $dir, $type, $started, $basedir) = @_;
    my $cp = $self->read_checkpoints($dir);
    my $meta = {
        name     => $name,
        type     => $type,
        status   => 'ok',
        started  => strftime('%Y%m%d-%H%M%S', localtime($started)),
        finished => strftime('%Y%m%d-%H%M%S', localtime),
        seconds  => time - $started,
        started_at  => $started,
        finished_at => time,
        bytes    => $self->dir_size($dir),
        from_lsn => $cp->{from_lsn},
        to_lsn   => $cp->{to_lsn},
        backup_type => $cp->{backup_type},
        basedir  => $basedir,
        prepared => 0,
        # What this backup was written with. A restore decrypts and unpacks it
        # with these, not with whatever the config says by then: an operator may
        # turn encryption or compression on or off between a full and its
        # increments, and an old chain still has to open.
        compress => $self->config->compress,
        encrypt  => $self->config->encrypt,
    };
    if ($self->config->encrypt ne 'none') {
        $meta->{encrypt_key_file} = $self->config->encrypt_key_file;
        my $id = $self->{encrypt_key_id};
        $id = $self->config->encrypt_key_id unless defined $id && length $id;
        $meta->{encrypt_key_id} = $id if defined $id && length $id;
    }
    # A backup is only ok when the tool can prove what it wrote: the checkpoints
    # must name an end LSN, a full must hold its system tablespace, and every
    # data file goes into the SHA-256 manifest.
    my $ours = $self->dir_manifest($dir);
    $meta->{manifest} = $ours if $ours;
    if (!defined $cp->{to_lsn} || !length $cp->{to_lsn}) {
        $meta->{status} = 'failed';
        $meta->{reason} = 'no-checkpoints';
    } elsif ($type eq 'full' && !$self->has_system_tablespace($dir)) {
        $meta->{status} = 'failed';
        $meta->{reason} = 'missing-system-tablespace';
    } elsif (!$ours) {
        $meta->{status} = 'failed';
        $meta->{reason} = 'unreadable-backup';
    }
    $self->write_meta($dir, $meta);
    $self->log->info(sprintf '%s finished in %ds, %s, to_lsn %s',
        $name, $meta->{seconds}, human_size($meta->{bytes}), $meta->{to_lsn} // '?');
    return $meta;
}

# Apply the log of a chain. $base is the full backup entry, @$chain the full
# plus increments. Works on any directory pair, so it serves both the in-place
# prepare command and the staged copy used by validate/restore.
# The temporary option file from defaults_args() must go away whatever happens.
sub prepare_dirs {
    my ($self, $base, $chain) = @_;
    my $rc  = eval { $self->_prepare_dirs($base, $chain) };
    my $err = $@;
    $self->cleanup_defaults;
    die $err if $err;
    return defined $rc ? $rc : 1;
}

sub _prepare_dirs {
    my ($self, $base, $chain) = @_;
    $self->apply_password_env;
    my $cfg = $self->config;

    # Decrypt first, then decompress: xtrabackup compresses a file and encrypts
    # the result, so the compressed name is what the encrypted file holds.
    for my $entry (@$chain) {
        return 1 if $self->decrypt_entry($entry) != 0;
        return 1 if $self->decompress_entry($entry) != 0;
    }

    my @prepare = ($cfg->xtrabackup_bin, $self->defaults_args, '--prepare');
    my @conn    = ();

    if (@$chain == 1) {
        my $rc = $self->run->run(@prepare, '--target-dir=' . $base->{dir}, @conn);
        return 1 if $rc != 0;
        return 0;
    }

    my $rc = $self->run->run(
        @prepare, '--apply-log-only', '--target-dir=' . $base->{dir}, @conn);
    return 1 if $rc != 0;

    for my $i (1 .. $#$chain) {
        my $entry = $chain->[$i];
        my $last  = ($i == $#$chain);
        my @argv = (
            @prepare,
            ($last ? () : '--apply-log-only'),
            '--target-dir=' . $base->{dir},
            '--incremental-dir=' . $entry->{dir},
            @conn,
        );
        $rc = $self->run->run(@argv);
        return 1 if $rc != 0;
    }
    return 0;
}

sub prepare {
    my ($self, $name) = @_;
    return $self->with_lock('prepare', sub { $self->_prepare($name) });
}

sub _prepare {
    my ($self, $name) = @_;
    my $entry = $self->find($name);
    die "$name did not finish, so it has nothing to prepare\n"
        unless $self->restorable($entry);

    my $chain = $self->chain_for($name);
    my $base  = $chain->[0];

    die "the chain for $name does not start with a full backup\n"
        unless $base->{type} eq 'full';
    if (($base->{checkpoints}{backup_type} || '') =~ /prepared/) {
        die "$base->{name} is already prepared\n";
    }

    $self->log->info('preparing chain: ' . join(' -> ', map { $_->{name} } @$chain));
    return 1 if $self->prepare_dirs($base, $chain) != 0;

    if (!$self->run->dry_run) {
        my $meta = $self->read_meta($base->{dir}) || {
            name => $base->{name}, type => $base->{type}, status => 'ok',
        };
        $meta->{prepared} = 1;
        $meta->{prepared_at} = strftime('%Y%m%d-%H%M%S', localtime);
        $meta->{prepared_chain} = scalar @$chain;
        $self->write_meta($base->{dir}, $meta);
    }

    if ($self->run->dry_run) {
        $self->log->info("dry run: chain for $base->{name} would be prepared");
        return 0;
    }

    $self->log->info("chain prepared; restore from $base->{name}");
    return 0;
}

sub list_backups {
    my ($self) = @_;
    my $entries = $self->entries;
    if (!@$entries) {
        $self->log->info('no backups under ' . $self->root);
        return 0;
    }

    printf "%-22s %-5s %-8s %10s %-14s %s\n",
        'NAME', 'TYPE', 'STATUS', 'SIZE', 'TO_LSN', 'PREPARED';
    for my $entry (@$entries) {
        my $meta = $entry->{meta} || {};
        my $size = defined $meta->{bytes} ? human_size($meta->{bytes}) : human_size($self->dir_size($entry->{dir}));
        printf "%-22s %-5s %-8s %10s %-14s %s\n",
            $entry->{name},
            $entry->{type},
            $meta->{status} // 'incomplete',
            $size,
            $entry->{checkpoints}{to_lsn} // '-',
            ($meta->{prepared} ? 'yes' : 'no');
    }
    return 0;
}

sub status {
    my ($self) = @_;
    my $entries = $self->entries;
    $self->log->info('backup root: ' . $self->root);
    $self->log->info('backups: ' . scalar(@$entries)
        . ' (' . scalar(grep { $_->{type} eq 'full' } @$entries) . ' full, '
        . scalar(grep { $_->{type} eq 'inc' } @$entries) . ' incremental)');
    my $latest = @$entries ? $entries->[-1] : undef;
    if (!$latest) {
        $self->log->info('no backups yet');
        return 0;
    }
    my $meta = $latest->{meta} || {};
    $self->log->info(sprintf 'newest: %s (%s, %s, to_lsn %s)',
        $latest->{name},
        $latest->{type},
        $meta->{status} // 'incomplete',
        $latest->{checkpoints}{to_lsn} // '-');
    $self->log->info('prepared: ' . ($meta->{prepared} ? 'yes' : 'no'));
    return 0;
}

# A full backup holds ibdata1, but --compress and --encrypt rename it:
# ibdata1.zst, ibdata1.qp.xbcrypt and so on. Look for any of those names (and
# for the redo log, which a real backup always carries) instead of only the
# plain one, so a complete compressed or encrypted full is not called broken.
sub has_system_tablespace {
    my ($self, $dir) = @_;
    return 0 unless -d $dir;
    return 1 if -e File::Spec->catfile($dir, 'xtrabackup_logfile');

    opendir my $dh, $dir or return 0;
    my @hit = grep { /\Aibdata1(?:\.|\z)/ } readdir $dh;
    closedir $dh;
    return scalar @hit;
}

sub verify {
    my ($self, $name) = @_;
    if (!defined $name || $name eq '') {
        my $latest = $self->latest_entry;
        return $self->_verify_fail('no backups to verify') unless $latest;
        $name = $latest->{name};
    }

    my $entry = $self->find($name);
    if (!$entry) { return $self->_verify_fail("no backup named $name"); }

    my @problems = $self->_chain_problems($name);
    push @problems, $self->_checksum_problems($name) unless @problems;
    if (!@problems) {
        my $chain = $self->chain_for($name);
        $self->log->info("$name and its chain look consistent (" . scalar(@$chain) . ' backups)');
        my $base_meta = $chain->[0]{meta} || {};
        $self->log->info('prepared: ' . ($base_meta->{prepared} ? 'yes' : 'no'));
        return 0;
    }

    $self->log->error("$name has " . scalar(@problems) . ' problem(s):');
    $self->log->error("  - $_") for @problems;
    return 1;
}

# What stops the chain that ends at $name from being trusted. It reads the
# recorded checkpoints and the metadata only, so it costs nothing and is safe to
# run before every increment.
sub _chain_problems {
    my ($self, $name) = @_;
    # chain_for dies when there is no finished full to start from; that is a
    # problem to report, not a crash of the caller.
    my $chain = eval { $self->chain_for($name) };
    if (!$chain) {
        my $why = $@ || "no finished full backup before $name\n";
        $why =~ s/\s+\z//;
        return ($why);
    }
    return ("no full backup before $name") unless @$chain;

    my @problems;
    my $base = $chain->[0];
    # A prepared base has already absorbed its increments, so its to_lsn moved
    # past the from_lsn they recorded. Comparing the two would call a chain that
    # restores fine broken, so a prepared base is checked against the newest
    # backup instead.
    my $prepared = $self->_is_prepared($base);
    my $last = $base->{checkpoints}{to_lsn};

    for my $item (@$chain) {
        my $cp = $item->{checkpoints};
        if (!%$cp) {
            push @problems, "$item->{name}: xtrabackup_checkpoints is missing";
            next;
        }
        for my $key (qw(backup_type from_lsn to_lsn)) {
            push @problems, "$item->{name}: checkpoints have no $key"
                unless defined $cp->{$key} && length $cp->{$key};
        }
        if (!$prepared && $item->{type} eq 'inc' && defined $last && defined $cp->{from_lsn}
            && $cp->{from_lsn} ne $last) {
            push @problems, "$item->{name}: from_lsn $cp->{from_lsn} does not continue the previous to_lsn $last";
        }
        $last = $cp->{to_lsn} if defined $cp->{to_lsn};

        my $meta = $item->{meta};
        if (!$meta) {
            push @problems, "$item->{name}: manager.json is missing";
        } elsif (defined $meta->{status} && $meta->{status} ne 'ok') {
            push @problems, "$item->{name}: recorded status is '$meta->{status}'";
        }
        if ($item->{type} eq 'full' && !$self->has_system_tablespace($item->{dir})) {
            push @problems, "$item->{name}: ibdata1 is missing (incomplete full backup)";
        }
    }

    # The other half of the check: when the base is prepared, its to_lsn must be
    # the end of the chain, or an increment was prepared somewhere else.
    if ($prepared && @$chain > 1) {
        my $newest = $chain->[-1];
        my ($got, $want) = ($base->{checkpoints}{to_lsn}, $newest->{checkpoints}{to_lsn});
        push @problems, "$base->{name} is prepared to $got but $newest->{name} ends at $want"
            . ': an increment was not applied'
            if defined $got && length $got && defined $want && length $want && $got ne $want;
    }

    return @problems;
}

# A backup that a prepare already touched, by its marker or its checkpoints.
sub _is_prepared {
    my ($self, $entry) = @_;
    my $meta = $entry->{meta} || {};
    return 1 if $meta->{prepared};
    return ($entry->{checkpoints}{backup_type} || '') =~ /prepared/ ? 1 : 0;
}

sub _verify_fail {
    my ($self, $message) = @_;
    $self->log->error($message);
    return 1;
}

# Check the SHA-256 manifest of each backup in the chain against the files on
# disk. A backup taken before manifests existed has none and is not failed for
# that; a prepared base had its data rewritten on purpose and is skipped.
sub _checksum_problems {
    my ($self, $name) = @_;
    my $chain = eval { $self->chain_for($name) };
    return () unless $chain && @$chain;

    my @problems;
    for my $item (@$chain) {
        my $meta = $item->{meta} || {};
        my $manifest = $meta->{manifest};
        next unless ref $manifest eq 'HASH';
        next unless ($manifest->{digest} || '') =~ /\A[0-9a-f]{64}\z/;
        next if $self->_is_prepared($item);

        my $now = $self->dir_manifest($item->{dir});
        if (!$now) {
            push @problems, "$item->{name}: cannot read the backup files to check the checksum";
            next;
        }
        if ($now->{digest} ne $manifest->{digest}
            || (defined $manifest->{files} && $now->{files} != $manifest->{files})) {
            push @problems, "$item->{name}: checksum mismatch (the backup is corrupt or was changed)";
        }
    }
    return @problems;
}

sub prune {
    my ($self, %opt) = @_;
    return $self->with_lock('prune', sub { $self->_prune(%opt) });
}

sub _prune {
    my ($self, %opt) = @_;
    my $entries = $self->entries;
    if (!@$entries) {
        $self->log->info('no backups to prune');
        return 0;
    }

    my @chains = @{ $self->_prune_chains($entries) };

    my $keep = defined $opt{keep} ? $opt{keep} : $self->config->keep_full;
    my $apply = $self->{yes} && !$self->run->dry_run ? 1 : 0;
    my $max_age = $self->config->max_age_days;
    my $cutoff  = defined $max_age ? time - ($max_age * 86400) : undef;

    my @doomed;
    my $total = scalar @chains;
    for my $i (0 .. $#chains) {
        my $chain  = $chains[$i];
        my $newest = $chain->[-1];
        my $from_newest = $total - 1 - $i;

        if ($chain->[0]{type} ne 'full') {
            $self->log->warn("$newest->{name}: incremental without a full backup, left alone");
            next;
        }

        # The newest chain is always kept: it is the only one guaranteed restorable.
        next if $from_newest < 1;

        my $too_old = 0;
        if (defined $cutoff) {
            my $mtime = (stat $newest->{dir})[9] || 0;
            $too_old = 1 if $mtime && $mtime < $cutoff;
        }

        next unless $from_newest >= $keep || $too_old;
        push @doomed, $chain;
    }

    if (!@doomed) {
        $self->log->info("nothing to prune (keeping $keep chain(s))");
        return 0;
    }

    for my $chain (@doomed) {
        for my $entry (@$chain) {
            if ($apply) {
                remove_tree($entry->{dir}, { error => \my $err });
                if ($err && @$err) {
                    for my $diag (@$err) {
                        my ($file, $msg) = %$diag;
                        $self->log->error("could not remove $file: $msg");
                    }
                    return 1;
                }
                $self->log->info("removed $entry->{name}");
            } else {
                $self->log->info("would remove $entry->{name}");
            }
        }
    }

    $self->log->info('pass --yes to delete these backups') unless $apply;
    return 0;
}

# Group the entries into retention chains. Each increment joins the chain of the
# full backup it recorded in basedir, as chain_for follows it: the order of the
# names is not enough, because a full taken in the same second sorts in front of
# an increment that belongs to an older chain. An increment with no finished full
# of its own is a chain of one, and prune leaves it alone.
sub _prune_chains {
    my ($self, $entries) = @_;

    my (%attached, %in_chain);
    for my $entry (@$entries) {
        next if $entry->{type} eq 'full';
        my $chain = eval { $self->chain_for($entry->{name}) };
        next if !$chain || !@$chain;
        push @{ $attached{ $chain->[0]{name} } }, $entry;
        $in_chain{ $entry->{name} } = 1;
    }

    my @chains;
    for my $entry (@$entries) {
        if ($entry->{type} eq 'full') {
            push @chains, [$entry, @{ $attached{ $entry->{name} } || [] }];
        } elsif (!$in_chain{ $entry->{name} }) {
            push @chains, [$entry];
        }
    }
    return \@chains;
}

# Delete one backup directory. A backup that a later incremental was taken
# from is refused: removing it would leave those increments with no base, so
# they are deleted first and the message says which ones.
sub delete_backup {
    my ($self, $name) = @_;
    return $self->with_lock('delete', sub { $self->_delete_backup($name) });
}

sub _delete_backup {
    my ($self, $name) = @_;
    if (!defined $name || ref $name || $name !~ /\A[A-Za-z0-9._-]+\z/) {
        $self->log->error('delete needs one backup name');
        return 1;
    }

    my $entry = $self->find($name);
    if (!$entry) {
        $self->log->error("no backup named $name");
        return 1;
    }

    my $entries = $self->entries;
    my @dependent = $self->_dependents($name, $entries);
    if (@dependent) {
        $self->log->error("$name is the base of " . join(', ', @dependent)
            . '; delete those backups first, or the chain has no base');
        return 1;
    }

    remove_tree($entry->{dir}, { error => \my $errors });
    if ($errors && @$errors) {
        for my $diag (@$errors) {
            my ($file, $message) = %$diag;
            $self->log->error("could not remove $file: $message");
        }
        return 1;
    }

    $self->log->info("deleted $name");
    return 0;
}

# The backups that cannot open without $name: the ones whose chain link leads
# back to it. The link is basedir in the entry metadata; an increment from before
# that field was recorded is tied to the full in front of it, which is what the
# name order says.
#
# A failed full backup has no links, so it is not the base of anything and can be
# deleted even when increments taken later sit in the list.
sub _dependents {
    my ($self, $name, $entries) = @_;

    my %children;
    my $current_full = '';
    for my $entry (@$entries) {
        my $base = $entry->{meta}{basedir};
        $base = undef if defined $base && !length $base;
        $base = $current_full
            if !defined $base && $entry->{type} eq 'inc';
        push @{ $children{$base} }, $entry->{name}
            if defined $base && length $base;
        $current_full = $entry->{name} if $entry->{type} eq 'full';
    }

    my @out;
    my %seen = ($name => 1);
    my @queue = ($name);
    while (@queue) {
        my $current = shift @queue;
        for my $child (@{ $children{$current} || [] }) {
            next if $seen{$child};
            $seen{$child} = 1;
            push @out, $child;
            push @queue, $child;
        }
    }
    return sort @out;
}

# ------------------------------------------------------- staging & restore --

sub stage_root {
    my $self = shift;
    my $dir = $self->config->stage_root;
    unless (-d $dir) {
        make_path($dir);
        eval { chmod 0700, $dir };
    }
    return $dir;
}

sub free_bytes {
    my ($self, $path) = @_;
    my $dir = $path;
    my $parent = File::Basename::dirname($dir);
    $dir = $parent while !-d $dir && length $dir && $parent ne $dir && ($parent = File::Basename::dirname($dir));

    my ($out, $rc) = $self->run->capture('df', '-Pk', $dir);
    return undef if $rc != 0 || !$out || !@$out;
    my @lines = @$out;
    shift @lines;
    my $line = $lines[0];
    return undef unless defined $line;
    my @fields = split ' ', $line;
    return undef unless @fields >= 4;
    return $fields[3] * 1024;
}

# A full or incremental backup writes a whole second copy of the data. Refuse
# to start when the target filesystem has less room than the source needs,
# instead of failing half way with a full disk and a partial backup.
sub check_free_space {
    my ($self, $dest, $source, $what) = @_;
    return 1 if $self->run->dry_run;
    return 1 unless defined $dest && length $dest && -d $dest;
    return 1 unless defined $source && length $source && -d $source;
    my $needed = $self->dir_size($source);
    return 1 unless $needed > 0;
    my $free = $self->free_bytes($dest);
    return 1 unless defined $free;
    if ($free < $needed) {
        die sprintf("not enough space for the %s: %s holds %s, only %s is free in %s\n",
            $what, $source, human_size($needed), human_size($free), $dest);
    }
    return 1;
}

sub copy_tree {
    my ($self, $from, $to) = @_;
    return 1 if $self->run->dry_run;

    # cp creates $to itself. Creating it first would make cp copy the source
    # *inside* the destination, one level too deep.
    die "copy target already exists: $to\n" if -e $to;
    my $parent = File::Basename::dirname($to);
    make_path($parent) unless -d $parent;

    my $rc = $self->run->run('cp', '-a', $from, $to);
    die "could not copy $from to $to (cp exited $rc)\n" if $rc != 0;
    return 1;
}

# Copy the whole chain somewhere scratch so prepare can run without touching
# the live backup. Returns { root => ..., chain => [...] } with rewritten dirs.
sub stage_chain {
    my ($self, $name) = @_;
    my $chain = $self->chain_for($name);

    my $needed = 0;
    for my $entry (@$chain) {
        my $bytes = $entry->{meta}{bytes};
        $needed += defined $bytes ? $bytes : $self->dir_size($entry->{dir});
    }

    my $stage_root = $self->stage_root;
    my $free = $self->free_bytes($stage_root);
    if (defined $free && $needed > $free) {
        die sprintf("not enough space to stage %s: need %s, %s free in %s\n",
            $name, human_size($needed), human_size($free), $stage_root);
    }

    my $stamp = strftime('%Y%m%d-%H%M%S', localtime);
    my $root  = File::Spec->catdir($stage_root, "$name-$stamp");
    make_path($root) unless -d $root;

    my @staged;
    for my $entry (@$chain) {
        my $target = File::Spec->catdir($root, $entry->{name});
        $self->log->info("staging $entry->{name} (" . human_size($entry->{meta}{bytes} || 0) . ')');
        $self->copy_tree($entry->{dir}, $target);
        push @staged, { %$entry, dir => $target };
    }
    $self->log->info("staged copy ready in $root");
    return { root => $root, chain => \@staged, bytes => $needed };
}

# Prepare a staged copy and prove it applies cleanly. This is the "is this
# backup actually restorable?" check.
sub validate {
    my ($self, $name) = @_;
    return $self->with_lock('validate', sub { $self->_validate($name) });
}

sub _validate {
    my ($self, $name) = @_;
    if (!defined $name || $name eq '') {
        my $latest = $self->latest_entry;
        die "no backups to validate\n" unless $latest;
        $name = $latest->{name};
    }

    $self->log->info("validating $name");
    return 1 if $self->verify($name) != 0;

    my $staged = $self->stage_chain($name);
    my $rc = $self->prepare_dirs($staged->{chain}[0], $staged->{chain});
    if ($rc != 0) {
        $self->log->error('validation FAILED: the chain did not prepare');
        $self->log->error("staged copy kept for inspection: $staged->{root}");
        return 1;
    }

    my $base = $staged->{chain}[0];
    my $cp = $self->read_checkpoints($base->{dir});
    unless (($cp->{backup_type} || '') =~ /prepared/) {
        $self->log->error('validation FAILED: after prepare the base is not marked prepared');
        $self->log->error("staged copy kept for inspection: $staged->{root}");
        return 1;
    }

    $self->log->info(sprintf 'validation PASSED: %d backup(s) prepared cleanly, to_lsn %s',
        scalar @{ $staged->{chain} }, $cp->{to_lsn} // '?');
    $self->log->info('this chain is restorable');
    # A chain that prepares but leaves the live datadir unmovable is only half
    # restorable, and finding that out during the restore is too late.
    $self->check_datadir_swap;

    if ($self->{keep_stage} || $self->run->dry_run) {
        $self->log->info("staged copy kept in $staged->{root}");
    } else {
        remove_tree($staged->{root});
        $self->log->info('staged copy removed');
    }
    return 0;
}

sub restore {
    my ($self, %opt) = @_;
    return $self->with_lock('restore', sub { $self->_restore(%opt) });
}

sub _restore {
    my ($self, %opt) = @_;
    $self->apply_password_env;

    my $name = $opt{backup};

    # Restore point in time: pick the closest backup, ties go to the earlier one.
    if (defined $opt{at} && length $opt{at}) {
        my ($chosen, $delta) = $self->nearest_to($opt{at});
        die 'no backups to choose from\n' unless $chosen;
        $self->log->info(sprintf 'restore point %s -> nearest backup is %s (%s)',
            strftime('%Y-%m-%d %H:%M:%S', localtime($opt{at})),
            $chosen->{name}, $self->describe_delta($delta));
        $name = $chosen->{name};
    }

    if (!defined $name || $name eq '') {
        my $latest = $self->latest_entry;
        die "no backups to restore\n" unless $latest;
        $name = $latest->{name};
    }

    my $entry = $self->find($name) or die "no backup named $name\n";
    die "$name did not finish (status $entry->{meta}{status}), so it cannot be restored\n"
        unless $self->restorable($entry);

    my $chain = $self->chain_for($name);
    my $base  = $chain->[0];

    $self->log->info('restore chain: ' . join(' -> ', map { $_->{name} } @$chain));
    my $want_lsn = $chain->[-1]{checkpoints}{to_lsn};
    $self->log->info('chain start ' . ($base->{checkpoints}{from_lsn} // '?')
        . ' -> target LSN ' . ($want_lsn // '?'));

    my $datadir = $opt{datadir};
    $datadir = $self->config->datadir unless defined $datadir && length $datadir;
    die "a target datadir is required (--datadir or datadir in the config)\n"
        unless defined $datadir && length $datadir;

    $self->check_restore_target($datadir);

    if (!$self->{force} && !$self->run->dry_run && $self->dir_not_empty($datadir)) {
        die "restore would overwrite existing files in $datadir; pass --force to continue\n";
    }

    if ($opt{verify}) {
        return 1 if $self->verify($name) != 0;
    }

    # The files on disk must match the SHA-256 manifest the backup recorded
    # before any of them is used.
    my @bad = $self->_checksum_problems($name);
    if (@bad) {
        $self->log->error("  - $_") for @bad;
        $self->log->error('the backup is damaged or was changed; nothing was restored');
        return 1;
    }

    my $cp = $self->read_checkpoints($base->{dir});
    my $already_prepared = ($cp->{backup_type} || '') =~ /prepared/;

    my $source;
    my $staged;

    if ($already_prepared) {
        $source = $base->{dir};
        $self->log->info("$base->{name} is already prepared; restoring from the live copy");
    } else {
        $staged = $self->stage_chain($name);
        my $rc = $self->prepare_dirs($staged->{chain}[0], $staged->{chain});
        if ($rc != 0) {
            $self->log->error('could not prepare the staged chain; nothing was restored');
            $self->log->error("staged copy kept for inspection: $staged->{root}");
            return 1;
        }
        $source = $staged->{chain}[0]{dir};
    }

    # Prove the prepared base really ends where the requested backup ends,
    # so an out-of-order or unapplied increment cannot be restored silently.
    my $got_lsn = $self->read_checkpoints($source)->{to_lsn};
    if (defined $want_lsn && defined $got_lsn && $want_lsn ne $got_lsn) {
        $self->log->error("LSN check failed: the prepared base ends at $got_lsn "
            . "but $name should end at $want_lsn");
        $self->log->error("nothing was restored") ;
        $self->log->error("staged copy kept for inspection: $staged->{root}") if $staged;
        return 1;
    }
    $self->log->info('LSN check passed: prepared data ends at ' . ($got_lsn // '?'))
        if defined $want_lsn && defined $got_lsn;

    my $preserve = exists $opt{preserve} ? $opt{preserve} : $self->config->restore_backup;
    my $kept;
    if ($preserve && !$self->run->dry_run) {
        $kept = $self->preserve_datadir($datadir);
    }

    $self->log->warn("restoring $base->{name} into $datadir");
    make_path($datadir) unless $self->run->dry_run || -d $datadir;
    my $rc = $self->run->run(
        $self->config->xtrabackup_bin,
        '--copy-back',
        '--target-dir=' . $source,
        '--datadir=' . $datadir,
    );

    if ($rc == 0 && !$self->run->dry_run) {
        # The copy is only trusted when every file of the prepared backup is in
        # the datadir with the same SHA-256. A short or partial copy is a failed
        # restore, not a success.
        my ($bad, $checked) = $self->verify_copy($source, $datadir);
        if (!$bad) {
            $self->log->error('could not read the restored files to verify the copy');
            $rc = 1;
        } elsif (@$bad) {
            $self->log->error('the copied datadir does not match the prepared backup');
            $self->log->error(sprintf 'SHA-256 does not match for %d of %d file(s): %s',
                scalar(@$bad), $checked, join(', ', @$bad[0 .. ($#$bad > 4 ? 4 : $#$bad)]));
            $rc = 1;
        } else {
            $self->log->info(sprintf 'copy verified: %d file(s) match the prepared backup (SHA-256)',
                $checked);
        }
    }

    if ($rc != 0) {
        $self->log->error("copy-back failed (exit $rc)");
        $self->log->error("staged copy kept: $staged->{root}") if $staged;
        if ($kept) {
            $self->rollback_restore($datadir, $kept);
        }
        return 1;
    }

    $self->log->info("files copied to $datadir");
    $self->log->info('previous datadir kept as ' . $kept) if $kept;

    # The restored data replaces everything the chain was built from, so the
    # increments can never be applied again: the next backup must be a full one.
    unless ($self->run->dry_run) {
        $self->chain_state->require_full(
            sprintf 'restored %s at %s', $name, strftime('%Y-%m-%d %H:%M:%S', localtime));
        $self->log->warn('the chain starts over after a restore: the next backup will be a full one');
    }

    my $owner = $self->config->datadir_owner;
    if (length $owner && !$self->run->dry_run) {
        my $chown = $self->run->run('chown', '-R', $owner, $datadir);
        # The files are the service account's now. Handing them to another user
        # needs root, and the datadir is not always /var/lib/mysql, so the same
        # packaged helper does this change too: it checks the path and the owner,
        # and the sudoers rule names only the helper, never one fixed datadir.
        if ($chown != 0 && $> != 0) {
            my @argv = $self->datadir_chown_command($datadir, $owner);
            if (@argv) {
                $self->log->info('the restored files belong to this account; handing them to '
                    . "$owner with " . Xtrachain::Run::display(@argv));
                $chown = $self->run->run(@argv);
            }
        }
        if ($chown != 0) {
            $self->log->error("could not give $datadir to $owner (chown exited $chown);"
                . ' fix it before MySQL starts');
            $self->log->error('allow it with a sudoers rule, e.g. /etc/sudoers.d/xtrachain:');
            $self->log->error('  xtrachain ALL=(root) NOPASSWD: '
                . $self->datadir_helper . ' *');
        }
    }

    # The data is back, so a staging copy that will not go away is a warning and
    # never a failed restore. remove_tree() returns to the directory it started
    # in, which dies when that directory is one the service user cannot enter
    # (a root shell's /root, or a directory that was deleted meanwhile).
    if ($staged && !$self->{keep_stage} && !$self->run->dry_run) {
        my $old = Cwd::getcwd();
        if (Cwd::chdir($self->config->state_dir) || Cwd::chdir('/')) {
            my $ok  = eval { remove_tree($staged->{root}); 1 };
            my $why = $@;
            Cwd::chdir($old) if defined $old && -d $old;
            if ($ok) {
                $self->log->info('staged copy removed');
            } else {
                $self->log->warn("the staged copy at $staged->{root} could not be removed: $why");
            }
        } else {
            $self->log->warn('the staged copy at ' . $staged->{root}
                . ' could not be removed: no working directory available');
        }
    }

    # Starting the database again is the last step of a restore: the datadir it
    # serves has just been replaced under it. That needs privilege the tool
    # itself does not have, so the command is configuration, not a guess.
    my @restart = $self->config->mysql_restart_command;
    my $restart = defined $opt{restart} ? ($opt{restart} ? 1 : 0) : (@restart ? 1 : 0);

    if (!$restart) {
        $self->log->info('MySQL was not restarted (restart turned off for this restore)');
        $self->log->info('start it before writing new data');
    } elsif (!@restart) {
        $self->log->warn('MySQL was not restarted: no mysql_restart_command configured');
        $self->log->warn('set one in Config (e.g. /usr/bin/systemctl, restart, mysqld) and start it by hand now');
    } else {
        $self->log->info('restarting MySQL: ' . Xtrachain::Run::display(@restart));
        my $restart_rc = $self->run->run(@restart);
        if ($restart_rc != 0) {
            $self->log->error("the data was restored, but MySQL could not be restarted (exit $restart_rc)");
            $self->log->error('the account running xtrachain is not allowed to run: '
                . Xtrachain::Run::display(@restart));
            $self->log->error('grant it with a sudoers rule, e.g. /etc/sudoers.d/xtrachain:');
            $self->log->error('  xtrachain ALL=(root) NOPASSWD: ' . Xtrachain::Run::display(@restart));
            $self->log->error('then start MySQL by hand: '
                . Xtrachain::Run::display(grep { !/\A-n\z/ } @restart));
            return 1;
        }
        $self->log->info('MySQL restarted');
    }

    return 0;
}

# ---------------------------------------------------------------- helpers --

# A restore writes a whole datadir. It may write the configured datadir, or
# somewhere under restore_roots; nowhere else, so a mistyped target (or a stray
# API call) cannot copy a backup over /etc.
sub check_restore_target {
    my ($self, $dir) = @_;

    my $clean = File::Spec->canonpath($dir);
    die "a restore target must be an absolute path, not '$dir'\n"
        unless length $clean && File::Spec->file_name_is_absolute($clean);
    die "a restore target must not contain '..': $dir\n"
        if $clean =~ m{(?:\A|/)\.\.(?:/|\z)};

    my $datadir = $self->config->datadir;
    if (length $datadir && File::Spec->canonpath($datadir) eq $clean) {
        return 1;
    }

    my @roots = $self->config->restore_roots;
    for my $root (@roots) {
        my $base = File::Spec->canonpath($root);
        $base =~ s{/+\z}{} unless $base eq '/';
        next unless length $base;
        return 1 if $clean eq $base || index($clean, "$base/") == 0;
    }

    die "restoring into $dir is refused: it is not the configured datadir"
        . (@roots ? ' and not under ' . join(', ', @roots) : '')
        . "; add it to restore_roots in the config if this is intended\n";
}

# xtrabackup reads MYSQL_PWD; hand it the decrypted password.
sub apply_password_env {
    my $self = shift;
    my $password = $self->config->password;
    if (defined $password && length $password) {
        $ENV{MYSQL_PWD} = $password;
    }
    return 1;
}

# xtrabackup requires --defaults-file to be the FIRST option on the command
# line, and the MySQL password must never appear in argv (ps would show it). So
# a short-lived 0600 option file is written: it includes the configured my.cnf
# and adds the password, and cleanup_defaults() removes it straight afterwards.
sub defaults_args {
    my $self = shift;
    return @{ $self->{defaults_argv} } if $self->{defaults_argv};

    my $cfg  = $self->config;
    my $real = $cfg->defaults_file;
    my $password = $cfg->password;

    my @args;
    if (length $real && -f $real && !(defined $password && length $password)) {
        # The host's own option file already has what xtrabackup needs.
        push @args, '--defaults-file=' . $real;
    } else {
        # A password has to travel in the file, not in argv -- and a config may
        # point at a my.cnf that this host does not have. Either way we write our
        # own option file: it includes the real one when it exists, and always
        # states datadir/socket so a missing my.cnf is not a fatal error.
        push @args, '--defaults-file=' . $self->_write_defaults(
            (length $real && -f $real) ? $real : undef, $password);
    }

    push @args, '--socket=' . $cfg->socket if length $cfg->socket;
    push @args, '--user=' . $cfg->user if length $cfg->user;
    $self->{defaults_argv} = \@args;
    return @args;
}

sub _write_defaults {
    my ($self, $include, $password) = @_;
    my $cfg = $self->config;

    require File::Temp;
    my ($fh, $path) = File::Temp::tempfile('xtrachain-XXXXXX', TMPDIR => 1, SUFFIX => '.cnf');
    print {$fh} "!include $include\n\n" if defined $include;

    print {$fh} "[mysqld]\n";
    print {$fh} 'datadir=' . $cfg->datadir . "\n" if length $cfg->datadir;
    print {$fh} 'socket=' . $cfg->socket . "\n" if length $cfg->socket;

    if (defined $password && length $password) {
        print {$fh} "\n[client]\n";
        print {$fh} 'user=' . $cfg->user . "\n" if length $cfg->user;
        my $value = $password;
        $value = '"' . $value . '"' if $value =~ /[\s"'\\#;]/;
        print {$fh} "password=$value\n";
    }

    close $fh;
    chmod 0600, $path;
    $self->{temp_defaults} = $path;
    return $path;
}

sub cleanup_defaults {
    my $self = shift;
    delete $self->{defaults_argv};
    my $path = delete $self->{temp_defaults};
    unlink $path if defined $path && -f $path;
    return 1;
}

# When a backup was taken: recorded epoch, else parsed from its name.
sub entry_time {
    my ($self, $entry) = @_;
    my $meta = $entry->{meta} || {};
    return $meta->{finished_at} if defined $meta->{finished_at};
    return $meta->{started_at}  if defined $meta->{started_at};

    my ($year, $month, $day, $hour, $minute, $second)
        = $entry->{name} =~ /\A(\d{4})(\d{2})(\d{2})-(\d{2})(\d{2})(\d{2})-/;
    return undef unless defined $second;

    my $epoch = mktime($second, $minute, $hour, $day, $month - 1, $year - 1900);
    return defined $epoch ? $epoch : undef;
}

# The backup closest to $target. A tie goes to the EARLIER backup: never hand
# back a state from after the moment the user asked for if both are equally far.
sub nearest_to {
    my ($self, $target) = @_;
    return (undef, undef) unless defined $target;

    my @candidates;
    for my $entry (@{ $self->entries }) {
        next unless $self->restorable($entry);    # a failed run is not a restore point
        my $time = $self->entry_time($entry);
        next unless defined $time;
        push @candidates, [$time, $entry];
    }
    return (undef, undef) unless @candidates;

    my @before = sort { $b->[0] <=> $a->[0] } grep { $_->[0] <= $target } @candidates;
    my @after  = sort { $a->[0] <=> $b->[0] } grep { $_->[0] >  $target } @candidates;

    my $earlier = $before[0];
    my $later   = $after[0];
    return ($later->[1], $later->[0] - $target) unless $earlier;
    return ($earlier->[1], $earlier->[0] - $target) unless $later;

    my $gap_before = $target - $earlier->[0];
    my $gap_after  = $later->[0] - $target;
    return ($later->[1], $later->[0] - $target) if $gap_after < $gap_before;
    return ($earlier->[1], $earlier->[0] - $target);
}

sub describe_delta {
    my ($self, $delta) = @_;
    return 'at the same time' unless defined $delta;
    return 'exactly at that time' if $delta == 0;
    my $abs = abs($delta);
    my $when = $delta < 0 ? 'earlier' : 'later';
    my $text = $abs >= 3600 ? sprintf('%.1f h', $abs / 3600)
             : $abs >= 60   ? sprintf('%d min', int($abs / 60))
             :              sprintf('%d s', $abs);
    return "$text $when";
}

# The package ships this helper for the one step a restore cannot do itself, and
# the test suite points the variable at a double.
sub datadir_helper {
    my $self = shift;
    my $path = $ENV{XTRACHAIN_DATADIR_HELPER};
    return $path if defined $path && length $path;
    return '/usr/libexec/xtrachain-datadir';
}

# sudo is prefix, and empty under test, so nothing here needs root in a test.
sub _sudo_prefix {
    my $self = shift;
    my $sudo = $ENV{XTRACHAIN_SUDO};
    $sudo = '/usr/bin/sudo' unless defined $sudo;
    return () unless length $sudo;
    return grep { length } split /\s+/, $sudo;
}

sub datadir_swap_command {
    my ($self, $dir) = @_;
    my $helper = $self->datadir_helper;
    return () unless -x $helper;
    my @argv = ($helper, 'move-aside', $dir);
    my @sudo = $self->_sudo_prefix;
    return @sudo ? (@sudo, '-n', @argv) : @argv;
}

# The ownership change after a restore, through the same helper: the datadir and
# the owner both come from the config, so neither is baked into sudoers.
sub datadir_chown_command {
    my ($self, $dir, $owner) = @_;
    my $helper = $self->datadir_helper;
    return () unless -x $helper;
    my @argv = ($helper, 'chown', $dir, $owner);
    my @sudo = $self->_sudo_prefix;
    return @sudo ? (@sudo, '-n', @argv) : @argv;
}

# Whether a restore could actually replace $dir here: either this account owns
# the directory above it, or it may run the helper that does the swap.
sub check_datadir_swap {
    my ($self, $datadir) = @_;
    $datadir = $self->config->datadir unless defined $datadir && length $datadir;
    return 1 unless defined $datadir && length $datadir;

    # Two privileged steps: the swap, and the ownership change afterwards. Both
    # are checked, because a restore that fails at the second one has already
    # replaced the datadir.
    my $ok = $self->_check_datadir_owner($datadir);

    my $parent = File::Basename::dirname($datadir);
    if (-w $parent || $> == 0) {
        $self->log->info("restore check: $datadir can be replaced by this account");
        return $ok;
    }

    my $helper = $self->datadir_helper;
    unless (-x $helper) {
        $self->log->warn("restore check: $datadir cannot be moved aside later: $helper is missing");
        $self->log->warn('reinstall the package, or set XTRACHAIN_DATADIR_HELPER to a helper that can do it');
        return 0;
    }

    my @sudo = $self->_sudo_prefix;
    if (!@sudo) {
        $self->log->info("restore check: $helper will move $datadir aside");
        return $ok;
    }

    my ($lines, $rc) = $self->run->capture(@sudo, '-n', '-l', $helper, 'move-aside', $datadir);
    if ($rc == 0) {
        $self->log->info("restore check: $helper is allowed to move $datadir aside");
        return $ok;
    }

    $self->log->warn('restore check: this account may not run '
        . Xtrachain::Run::display($helper, 'move-aside', $datadir)
        . ", so a restore would fail at the swap (exit $rc)");
    $self->log->warn('allow it in /etc/sudoers.d/xtrachain, e.g.');
    $self->log->warn('  xtrachain ALL=(root) NOPASSWD: ' . $helper . ' *');
    return 0;
}

# The ownership change a restore ends with, when the config names an owner. The
# datadir and the owner are arguments, so nothing here depends on the datadir
# being /var/lib/mysql.
sub _check_datadir_owner {
    my ($self, $datadir) = @_;
    my $owner = $self->config->datadir_owner;
    return 1 unless defined $owner && length $owner;
    return 1 if $> == 0;

    my $helper = $self->datadir_helper;
    unless (-x $helper) {
        $self->log->warn("restore check: $datadir could not be given to $owner later: $helper is missing");
        return 0;
    }

    my @sudo = $self->_sudo_prefix;
    if (!@sudo) {
        $self->log->info("restore check: $helper will give $datadir to $owner");
        return 1;
    }

    my ($lines, $rc) = $self->run->capture(@sudo, '-n', '-l', $helper, 'chown', $datadir, $owner);
    if ($rc == 0) {
        $self->log->info("restore check: $helper is allowed to give $datadir to $owner");
        return 1;
    }

    $self->log->warn('restore check: this account may not run '
        . Xtrachain::Run::display($helper, 'chown', $datadir, $owner)
        . ", so the restored files would stay owned by this account (exit $rc)");
    $self->log->warn('allow it in /etc/sudoers.d/xtrachain, e.g.');
    $self->log->warn('  xtrachain ALL=(root) NOPASSWD: ' . $helper . ' *');
    return 0;
}

# Put the datadir a failed restore replaced back where it was. The preserved
# copy is renamed back, so the host returns to the state it had before the
# restore started.
sub rollback_restore {
    my ($self, $datadir, $kept) = @_;
    return 0 if $self->run->dry_run;
    $self->log->warn("rolling back: putting back $datadir from $kept");
    remove_tree($datadir, { error => \my $err });
    if ($err && @$err) {
        for my $diag (@$err) {
            my ($file, $message) = %$diag;
            $self->log->error("could not remove $file: $message");
        }
        $self->log->error("rollback failed: the original datadir is still at $kept");
        return 0;
    }
    if (rename $kept, $datadir) {
        $self->log->info("rollback done: the original datadir is back in place");
        return 1;
    }
    $self->log->error("rollback failed: move '$kept' back to '$datadir' by hand");
    return 0;
}

# Move the datadir a restore is about to overwrite out of the way.
sub preserve_datadir {
    my ($self, $datadir) = @_;
    return undef unless $self->dir_not_empty($datadir);

    my $stamp = strftime('%Y%m%d-%H%M%S', localtime);
    my $target = "$datadir.pre-restore-$stamp";
    my $n = 1;
    while (-e $target) {
        $target = "$datadir.pre-restore-$stamp-" . $n++;
    }

    my $moved;
    if (rename $datadir, $target) {
        $moved = $target;
    } else {
        # The directory above the datadir belongs to root, so this account cannot
        # rename it. The packaged helper does exactly that one step.
        my $why  = $!;
        my @argv = $self->datadir_swap_command($datadir);
        if (@argv && !$self->run->dry_run) {
            $self->log->info('the datadir is not ours to move; running '
                . Xtrachain::Run::display(@argv));
            my ($lines, $rc) = $self->run->capture(@argv);
            if ($rc == 0 && $lines) {
                my ($last) = reverse grep { defined && length } @$lines;
                $moved = $last if defined $last && -d $last;
            }
            if (!$moved) {
                $self->log->error(Xtrachain::Run::display(@argv) . " exited $rc");
            }
        }
        unless ($moved) {
            die "could not move $datadir aside to $target: $why\n"
                . 'the account running xtrachain cannot rename it, and '
                . $self->datadir_helper
                . " is missing or not allowed (see /etc/sudoers.d/xtrachain).\n"
                . "move it yourself (mv '$datadir' '$target') and restore again\n";
        }
    }

    $self->log->info("keeping the current datadir as $moved");
    make_path($datadir) unless -d $datadir;
    return $moved;
}

sub dir_not_empty {
    my ($self, $dir) = @_;
    return 0 unless -d $dir;
    opendir my $dh, $dir or return 0;
    my @items = grep { $_ ne '.' && $_ ne '..' } readdir $dh;
    closedir $dh;
    return scalar @items;
}

# xtrabackup runs as this account. A datadir it cannot search makes InnoDB
# fail on the first tablespace with an error that does not name the cause, so
# check the tree before the backup starts.
sub _check_datadir_read {
    my ($self) = @_;
    my $root = $self->config->datadir;
    return 1 unless defined $root && length $root && -d $root;
    return 1 if $> == 0;
    my $bad = _unreadable_path($root);
    return 1 unless defined $bad;
    my $who = getpwuid($<) || 'xtrachain';
    die "the account $who cannot read $bad: the backup runs as $who; "
      . "add it to the mysql group and remove any ACL that blocks search, then retry\n";
}

sub _unreadable_path {
    my ($path) = @_;
    return $path unless -e $path;
    if (-d $path) {
        return $path unless -r $path && -x $path;
        opendir(my $dh, $path) or return $path;
        my @entries = grep { $_ ne '.' && $_ ne '..' } readdir $dh;
        closedir $dh;
        for my $entry (@entries) {
            my $bad = _unreadable_path(File::Spec->catfile($path, $entry));
            return $bad if defined $bad;
        }
        return undef;
    }
    return -r $path ? undef : $path;
}

sub tuning_args {
    my $self = shift;
    $self->_check_datadir_read;
    my $cfg  = $self->config;
    my @args = $cfg->extra_args;
    push @args, '--parallel=' . $cfg->parallel if $cfg->parallel;
    if (length $cfg->compress && $cfg->compress ne 'none') {
        push @args, '--compress=' . $cfg->compress;
        push @args, '--compress-threads=' . $cfg->parallel if $cfg->parallel;
    }
    if ($cfg->encrypt ne 'none') {
        # store_encrypt_key() creates and checks the key file, then keeps a copy
        # under its id, so a later rotation cannot make this backup unreadable.
        $self->{encrypt_key_id} = $cfg->store_encrypt_key;
        push @args, '--encrypt=' . $cfg->encrypt;
        push @args, '--encrypt-key-file=' . $cfg->encrypt_key_file;
    }
    return @args;
}

# What an entry was written with. An entry from before this version has no
# fields, and those backups are unencrypted, so only compress falls back to the
# config (that is how 0.2.3 unpacked them).
sub entry_encrypt {
    my ($self, $entry) = @_;
    my $alg = ($entry->{meta} || {})->{encrypt};
    return (defined $alg && length $alg) ? $alg : 'none';
}

sub entry_encrypt_key_file {
    my ($self, $entry) = @_;
    my $meta = $entry->{meta} || {};
    my $id = $meta->{encrypt_key_id};
    if (defined $id && length $id) {
        my $stored = $self->config->stored_encrypt_key($id);
        return $stored if defined $stored && length $stored;
    }
    my $file = $meta->{encrypt_key_file};
    return $file if defined $file && length $file;
    return $self->config->encrypt_key_file;
}

sub entry_compress {
    my ($self, $entry) = @_;
    my $value = ($entry->{meta} || {})->{compress};
    return $value if defined $value && length $value;
    return $self->config->compress;
}

# Undo the backup-level encryption of one directory, with the key it was made
# with. --remove-original leaves the plain files behind, which is what the
# prepare step expects.
sub decrypt_entry {
    my ($self, $entry) = @_;
    my $alg = $self->entry_encrypt($entry);
    return 0 if $alg eq 'none';

    my $key_file = $self->entry_encrypt_key_file($entry);
    unless (-f $key_file && -r $key_file) {
        die "$entry->{name} is encrypted ($alg), but its key file $key_file "
            . "is not readable by this account\n";
    }

    $self->log->info("decrypting $entry->{name} ($alg)");
    return $self->run->run(
        $self->config->xtrabackup_bin, $self->defaults_args,
        '--decrypt=' . $alg,
        '--encrypt-key-file=' . $key_file,
        '--remove-original',
        '--target-dir=' . $entry->{dir},
    );
}

sub decompress_entry {
    my ($self, $entry) = @_;
    my $compress = $self->entry_compress($entry);
    return 0 unless defined $compress && length $compress && $compress ne 'none';

    $self->log->info("decompressing $entry->{name} ($compress)");
    return $self->run->run(
        $self->config->xtrabackup_bin, $self->defaults_args,
        '--decompress', '--remove-original',
        '--target-dir=' . $entry->{dir},
    );
}

# xtrabackup reads the datadir as this account. The service account gets in
# through the mysql group, and a staging host usually has one of the two halves
# missing: a datadir only its owner can enter, or an account added to the group
# but never restarted. Both are named here instead of surfacing as a raw
# "Permission denied" from xtrabackup halfway through a backup.
sub datadir_access_advice {
    my ($self, $datadir) = @_;
    $datadir = $self->config->datadir unless defined $datadir && length $datadir;
    $datadir = '/var/lib/mysql' unless defined $datadir && length $datadir;
    return "the datadir $datadir is not readable by this account, so a backup cannot run;\n"
        . "the service account must be in the datadir's group, and the group must be able\n"
        . "to enter the directory:\n"
        . "  usermod -aG mysql xtrachain\n"
        . "  chown -R mysql:mysql '$datadir'\n"
        . "  chmod 750 '$datadir'\n"
        . "  systemctl restart xtrachain     # a new group is only seen by a new process\n";
}

sub check_datadir_access {
    my $self = shift;
    return 1 if $self->run->dry_run;

    my $datadir = $self->config->datadir;
    return 1 unless defined $datadir && length $datadir;

    die "the configured datadir $datadir does not exist; point datadir at the "
        . "MySQL data directory\n"
        unless -d $datadir;

    return 1 if -r $datadir && -x $datadir;
    die $self->datadir_access_advice($datadir);
}

1;
