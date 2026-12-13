package Xtrachain::Config;

# Loads and validates the manager's JSON configuration.
use strict;
use warnings;
use File::Basename ();
use File::Path ();
use File::Spec ();
use Digest::SHA qw(sha256_hex);
use JSON::PP ();

my @DEFAULT_PATHS = ('xtrabackup.json', '/etc/xtrachain/xtrachain.json');

sub load {
    my ($class, $path) = @_;
    if (!defined $path || $path eq '') {
        $path = $ENV{XTRACHAIN_CONFIG};
    }
    if (!defined $path || $path eq '') {
        # The package puts the config in /etc, so a shell that passes neither -c
        # nor XTRACHAIN_CONFIG still finds it; a file in the working directory wins,
        # which is what an unpacked copy of the program expects.
        my ($found) = grep { -f $_ } @DEFAULT_PATHS;
        $path = defined $found ? $found : $DEFAULT_PATHS[0];
    }
    die "config file not found: $path\n" unless -f $path;

    open my $fh, '<', $path or die "cannot read $path: $!\n";
    my $raw = do { local $/; <$fh> };
    close $fh;

    my $data = eval { JSON::PP->new->utf8->decode($raw) };
    die "$path is not valid JSON: $@" if $@;
    die "$path must contain a JSON object\n" unless ref $data eq 'HASH';

    my $migrated = _migrate_ui_auth_token($data);
    my $cfg = $class->new($data, $path);
    # A read-only config may refuse the write; the hash is already in memory,
    # so this run no longer compares the plaintext token.
    eval { $cfg->save } if $migrated;
    return $cfg;
}

# A shared-secret ui.auth_token is kept as a SHA-256 digest only. The helper
# is safe to call more than once.
sub _migrate_ui_auth_token {
    my $data = shift;
    my $ui = ref $data eq 'HASH' ? $data->{ui} : undef;
    return 0 unless ref $ui eq 'HASH';
    my $token = $ui->{auth_token};
    return 0 unless defined $token && !ref $token && length $token;

    my $hash = $ui->{auth_token_hash};
    undef $hash if defined $hash && (ref $hash || !length $hash);
    if (!defined $hash) {
        (my $digest = $token) =~ s/\Asha256://;
        $hash = $digest =~ /\A[0-9a-fA-F]{64}\z/ ? lc $digest : sha256_hex($token);
    }
    $hash =~ s/\Asha256://;
    $ui->{auth_token_hash} = lc $hash;
    delete $ui->{auth_token};
    return 1;
}

sub new {
    my ($class, $data, $path) = @_;

    die "backup_root is required in the config\n"
        unless defined $data->{backup_root} && length $data->{backup_root};

    # A path typed with a trailing slash or a doubled one is the same directory,
    # so store it once, cleaned: otherwise /root/bk/ makes backup_root and the
    # directories derived from it disagree ("$root//.stage"), and a value that
    # only differs by a slash stops matching the default it equals.
    for my $key (qw(backup_root datadir defaults_file log_file socket
                    encrypt_key_file password_key_file stage_root state_dir age_identity)) {
        next unless defined $data->{$key} && !ref $data->{$key} && length $data->{$key};
        $data->{$key} = clean_path($data->{$key});
    }
    if (ref $data->{restore_roots} eq 'ARRAY') {
        for my $root (@{ $data->{restore_roots} }) {
            $root = clean_path($root) if defined $root && !ref $root && length $root;
        }
    }

    $data->{xtrabackup_bin} = 'xtrabackup'
        unless defined $data->{xtrabackup_bin} && length $data->{xtrabackup_bin};
    for my $key (qw(datadir defaults_file user log_file compress encrypt encrypt_key_file age_recipient age_identity)) {
        $data->{$key} = '' unless defined $data->{$key};
    }

    if (defined $data->{parallel} && $data->{parallel} !~ /\A\d+\z/) {
        die "parallel must be a whole number\n";
    }

    # The two settings below end up on xtrabackup's command line, so an allowed
    # value is checked here: a typo has to stop the save, not a backup hours
    # later when nobody is looking. An empty value means the feature is off.
    my %COMPRESS = map { $_ => 1 } qw(none zstd lz4);
    my $compress = lc $data->{compress};
    $compress = 'none' unless length $compress;
    # XtraBackup 8.0 removed quicklz (--compress=quicklz is an error there), and
    # the old README offered it. A config that still carries it moves to zstd
    # instead of refusing to start; no 8.0 backup can be quicklz, so nothing on
    # disk is affected.
    $compress = 'zstd' if $compress eq 'quicklz';
    die "compress must be one of none, zstd or lz4\n"
        unless $COMPRESS{$compress};
    $data->{compress} = $compress;

    my %ENCRYPT = map { $_ => 1 } qw(none AES128 AES192 AES256);
    my $encrypt = lc $data->{encrypt};
    $encrypt = 'none' unless length $encrypt;
    $encrypt = uc $encrypt unless $encrypt eq 'none';
    die "encrypt must be one of none, AES128, AES192 or AES256\n"
        unless $ENCRYPT{$encrypt};
    $data->{encrypt} = $encrypt;

    my $extra = $data->{extra_args};
    if (defined $extra) {
        die "extra_args must be a list of strings\n" unless ref $extra eq 'ARRAY';
        for my $arg (@$extra) {
            die "extra_args must be a list of strings\n" if ref $arg;
        }
    } else {
        $data->{extra_args} = [];
    }

    # When this host copies from another MySQL server, xtrabackup must be told
    # --slave-info, or the backup cannot be pointed at a new primary. "auto"
    # looks on this host; "on" and "off" decide for it.
    my $replica = defined $data->{replica} ? lc $data->{replica} : '';
    die "replica must be one of auto, on or off\n" if ref $replica;
    $replica = 'auto' if $replica eq '';
    die "replica must be one of auto, on or off\n"
        unless $replica eq 'auto' || $replica eq 'on' || $replica eq 'off';
    $data->{replica} = $replica;

    my $restart = $data->{mysql_restart_command};
    if (defined $restart) {
        die "mysql_restart_command must be a list of strings\n"
            unless ref $restart eq 'ARRAY';
        for my $arg (@$restart) {
            die "mysql_restart_command must be a list of strings\n" if ref $arg;
        }
    } else {
        $data->{mysql_restart_command} = [];
    }

    # Where a restore may write. A restore copies a whole datadir, so an
    # unbounded target is one typo away from overwriting the system.
    my $roots = $data->{restore_roots};
    if (defined $roots) {
        die "restore_roots must be a list of absolute paths\n" unless ref $roots eq 'ARRAY';
        for my $root (@$roots) {
            die "restore_roots must be a list of absolute paths\n"
                if ref $root || !defined $root || !length $root;
            die "restore_roots must be a list of absolute paths\n"
                unless File::Spec->file_name_is_absolute($root);
        }
    }

    my $retention = $data->{retention};
    if (defined $retention) {
        die "retention must be an object\n" unless ref $retention eq 'HASH';
        for my $key (sort keys %$retention) {
            die "retention.$key must be a whole number\n"
                unless defined $retention->{$key} && !ref $retention->{$key}
                    && $retention->{$key} =~ /\A\d+\z/;
            # 0 is not a policy: it would mean "keep nothing" by count and
            # "everything is too old" by age, which would delete the chain that
            # was just made. Both settings start at one.
            die "retention.$key must be at least 1\n" if $retention->{$key} < 1;
        }
    } else {
        $data->{retention} = {};
    }

    my $schedule = $data->{schedule};
    if (defined $schedule) {
        die "schedule must be an object\n" unless ref $schedule eq 'HASH';
        for my $key (qw(inc_every_minutes full_every_days)) {
            next unless defined $schedule->{$key};
            die "schedule.$key must be a whole number\n"
                unless !ref $schedule->{$key} && $schedule->{$key} =~ /\A\d+\z/;
        }
    }

    my $ui = $data->{ui};
    if (defined $ui) {
        die "ui must be an object\n" unless ref $ui eq 'HASH';
        if (defined $ui->{bind} && ref $ui->{bind}) {
            die "ui.bind must be a string\n";
        }
        if (defined $ui->{port}) {
            die "ui.port must be a number between 1 and 65535\n"
                unless !ref $ui->{port} && $ui->{port} =~ /\A\d+\z/
                    && $ui->{port} >= 1 && $ui->{port} <= 65535;
        }
        for my $key (qw(user auth_token auth_token_hash)) {
            die "ui.$key must be a string\n"
                if defined $ui->{$key} && ref $ui->{$key};
        }
        if (defined $ui->{auth_token_hash} && length $ui->{auth_token_hash}
            && $ui->{auth_token_hash} !~ /\A(?:sha256:)?[0-9a-fA-F]{64}\z/) {
            die "ui.auth_token_hash must be a SHA-256 hex digest\n";
        }
        my $hosts = $ui->{hosts};
        if (defined $hosts) {
            die "ui.hosts must be a list of names\n" unless ref $hosts eq 'ARRAY';
            for my $host (@$hosts) {
                die "ui.hosts must be a list of names\n"
                    if ref $host || !defined $host || !length $host;
            }
        }
        die "ui.auth must be true or false\n"
            if defined $ui->{auth} && ref $ui->{auth};    # JSON true/false is 1/0
    }

    for my $key (qw(stage_root state_dir socket password_enc password_key_file datadir_owner age_recipient age_identity)) {
        die "$key must be a string\n" if defined $data->{$key} && ref $data->{$key};
    }

    if (defined $data->{restore_backup} && ref $data->{restore_backup}) {
        die "restore_backup must be true or false\n";
    }

    # A value that is just the default is not a choice. Storing it would stop
    # the stage and state directories following backup_root when that is
    # changed, which is how a changed root used to leave the UI password behind.
    if (defined $data->{backup_root} && length $data->{backup_root}) {
        for my $key (qw(stage_root state_dir)) {
            next unless defined $data->{$key} && length $data->{$key};
            my $default = File::Spec->catdir($data->{backup_root},
                $key eq 'stage_root' ? '.stage' : '.xtrachain');
            delete $data->{$key} if $data->{$key} eq $default;
        }
    }

    $data->{_path} = $path;
    _migrate_ui_auth_token($data);
    return bless $data, $class;
}

sub path               { $_[0]{_path} }
sub xtrabackup_bin     { $_[0]{xtrabackup_bin} }
sub backup_root        { $_[0]{backup_root} }
sub datadir            { $_[0]{datadir} }
sub defaults_file      { $_[0]{defaults_file} }
sub user               { $_[0]{user} }

# Ownership handed to the restored datadir, e.g. "mysql:mysql".
sub datadir_owner      { $_[0]{datadir_owner} }

# How the manager is allowed to restart the database after a restore: an argv
# list, never a shell string, so nothing in the config can be interpreted.
sub mysql_restart_command { @{ $_[0]{mysql_restart_command} || [] } }

# Restore may write the configured datadir and anything under these roots.
# Unset, the parent of the datadir is the only root, so a restore stays where
# the operator already pointed the tool instead of anywhere on the disk.
sub restore_roots {
    my $self = shift;
    my $roots = $self->{restore_roots};
    return @$roots if ref $roots eq 'ARRAY';

    my $datadir = $self->datadir;
    return () unless length $datadir;
    my $parent = File::Basename::dirname($datadir);
    return () unless length $parent && $parent ne $datadir && $parent ne '/';
    return ($parent);
}
sub log_file           { $_[0]{log_file} }
sub parallel           { $_[0]{parallel} }
sub compress           { $_[0]{compress} }

# When to pass --slave-info: "auto" (the default) looks for a replica channel
# on this host, "on" always passes it and "off" never does.
sub replica_mode       { $_[0]{replica} || 'auto' }
sub encrypt            { $_[0]{encrypt} }
sub extra_args         { @{ $_[0]{extra_args} } }
sub retention          { $_[0]{retention} || {} }

# The MySQL unix socket xtrabackup connects to. The configured value wins;
# otherwise the socket the host's my.cnf names is used, then the one inside the
# datadir, then the usual places -- xtrabackup's own default
# (/var/lib/mysql/mysql.sock) is wrong on a host whose datadir is elsewhere, and
# the only thing it then prints is that the file is missing.
sub socket {
    my $self = shift;
    my $socket = $self->{socket};
    return $socket if defined $socket && length $socket;

    my $configured = $self->_socket_from_defaults;
    return $configured if length $configured;

    my @candidates;
    push @candidates, File::Spec->catfile($self->datadir, 'mysql.sock')
        if length $self->datadir;
    push @candidates, qw(/var/run/mysqld/mysqld.sock /var/lib/mysql/mysql.sock /tmp/mysql.sock);
    for my $guess (@candidates) {
        return $guess if -S $guess;
    }
    return '';
}

# True only when the operator typed a socket. Empty means the socket is found --
# the option file, the datadir, the usual places -- so the form leaves the field
# empty and shows what that resolves to as a hint instead of pinning it.
sub socket_set { (defined $_[0]{socket} && length $_[0]{socket}) ? 1 : 0 }

# The socket named in the option file xtrabackup is already told to read, so a
# my.cnf with socket=/data/mysql/mysql.sock is honoured without repeating it in
# xtrachain's own config. [mysqld] wins over [client], matching how the server
# itself reads the file.
sub _socket_from_defaults {
    my $self = shift;
    my $file = $self->defaults_file;
    return '' unless length $file && -f $file && -r _;

    open my $fh, '<', $file or return '';
    my ($section, %socket) = ('');
    while (my $line = <$fh>) {
        $line =~ s/[#;].*//;
        next unless $line =~ /\S/;
        if ($line =~ /\A\s*\[\s*([^\]]+?)\s*\]/) {
            $section = lc $1;
            next;
        }
        next unless $line =~ /\A\s*socket\s*=\s*(.+?)\s*\z/;
        my $value = $1;
        $value =~ s/\A["']//;
        $value =~ s/["']\z//;
        next unless length $value && $value =~ m{\A/};
        $socket{$section} = $value unless exists $socket{$section};
    }
    close $fh;

    for my $name (qw(mysqld client xtrabackup sclient)) {
        return $socket{$name} if defined $socket{$name} && length $socket{$name};
    }
    return '';
}

# The default retention: the seven newest full chains, and nothing older than a
# month. The two rules are independent -- a chain goes when either one says so --
# so one is a count and the other a limit on age, not a restatement of it.
sub keep_full {
    my $self = shift;
    my $keep = $self->retention->{full_backups};
    return defined $keep ? $keep : 7;
}

sub max_age_days {
    my $self = shift;
    my $days = $self->retention->{max_age_days};
    return defined $days ? $days : 30;
}

sub schedule {
    my $self = shift;
    my $s = $self->{schedule} || {};
    return {
        enabled           => $s->{enabled} ? 1 : 0,
        inc_every_minutes => defined $s->{inc_every_minutes} ? $s->{inc_every_minutes} : 15,
        full_every_days   => defined $s->{full_every_days} ? $s->{full_every_days} : 7,
    };
}

sub ui {
    my $self = shift;
    my $ui = $self->{ui} || {};
    return {
        bind => (defined $ui->{bind} && length $ui->{bind}) ? $ui->{bind} : '127.0.0.1',
        port => ($ui->{port} ? $ui->{port} : 8765),
        # On by default: the UI can restore over a live datadir, so it is not a
        # page that may be left open to whoever can reach the port.
        auth => (exists $ui->{auth} && !$ui->{auth}) ? 0 : 1,
        user => (defined $ui->{user} && length $ui->{user}) ? $ui->{user} : 'admin',
        auth_token_hash => (defined $ui->{auth_token_hash} && length $ui->{auth_token_hash})
            ? do { (my $hash = $ui->{auth_token_hash}) =~ s/\Asha256://; lc $hash } : undef,
        # The names the UI is served under, besides loopback and the bind
        # address. Empty unless the operator publishes it under a DNS name.
        hosts => ref $ui->{hosts} eq 'ARRAY' ? [ @{ $ui->{hosts} } ] : [],
    };
}

sub stage_root {
    my $self = shift;
    my $root = $self->{stage_root};
    return (defined $root && length $root) ? $root
        : File::Spec->catdir($self->backup_root, '.stage');
}

# True only when the operator chose a staging directory; the UI leaves the
# field empty otherwise, so the default keeps following backup_root.
sub stage_root_set {
    my $self = shift;
    return (defined $self->{stage_root} && length $self->{stage_root}) ? 1 : 0;
}

sub state_dir {
    my $self = shift;
    my $dir = $self->{state_dir};
    return $dir if defined $dir && length $dir;

    my $root = $self->backup_root;
    return File::Spec->catdir($root, '.xtrachain');
}

# Where the backup encryption key lives: beside the config by default, mode
# 0600. A full backup and every increment of it are read with this one file.
sub encrypt_key_file {
    my $self = shift;
    my $file = $self->{encrypt_key_file};
    return $file if defined $file && length $file;
    return File::Spec->catfile(File::Basename::dirname($self->path),
        'xtrachain-backup.key');
}

# The key has to be exactly as long as the algorithm's block, and a trailing
# newline makes it the wrong size, so the file is written without one and read
# back the same way. A missing file is created once, there and then: an operator
# who turned encryption on must not lose the key to a forgotten setup step.
sub encrypt_key {
    my $self = shift;
    return $self->{_encrypt_key} if exists $self->{_encrypt_key};

    my $algorithm = $self->encrypt;
    die "encryption is off, so there is no backup key\n"
        unless defined $algorithm && $algorithm ne 'none';

    my $want = $self->encrypt_key_length;
    my $file = $self->encrypt_key_file;
    $self->_write_encrypt_key($file, $want) unless -e $file;

    die "the backup encryption key file $file does not exist; create it with\n"
        . "  openssl rand -hex $want > '$file'   # then chmod 600 '$file'\n"
        unless -f $file;

    open my $fh, '<', $file
        or die "cannot read the backup encryption key file $file: $!\n";
    binmode $fh;
    my $key = do { local $/; <$fh> };
    close $fh;
    $key = '' unless defined $key;
    $key =~ s/[\r\n]+\z//;

    if (length $key != $want) {
        die sprintf "the backup encryption key file %s holds %d characters, "
            . "but %s needs exactly %d;\nuse another file (encrypt_key_file) "
            . "or restore this one -- changing it makes the encrypted backups "
            . "unreadable\n",
            $file, length $key, $algorithm, $want;
    }

    return $self->{_encrypt_key} = $key;
}

# The public age recipient each per-backup key is wrapped for. The host needs
# only this public key; the private identity stays off the host.
sub age_recipient {
    my $self = shift;
    my $value = $self->{age_recipient};
    return '' unless defined $value;
    $value =~ s/\A\s+|\s+\z//g;
    return $value;
}

# The private age key used to unwrap a backup key. A backup runs without it.
# XTRACHAIN_AGE_IDENTITY wins, so the path need not be saved in the config.
sub age_identity {
    my $self = shift;
    my $env = $ENV{XTRACHAIN_AGE_IDENTITY};
    $env =~ s/\A\s+|\s+\z//g if defined $env;
    return $env if defined $env && length $env;
    my $value = $self->{age_identity};
    return '' unless defined $value;
    $value =~ s/\A\s+|\s+\z//g;
    return $value;
}

sub age_mode {
    my $self = shift;
    my $algorithm = $self->encrypt;
    return (defined $algorithm && $algorithm ne 'none' && length $self->age_recipient) ? 1 : 0;
}

sub encrypt_key_length {
    my $self = shift;
    my $algorithm = $self->encrypt;
    my %length = (AES128 => 16, AES192 => 24, AES256 => 32);
    return $length{$algorithm}
        if defined $algorithm && defined $length{$algorithm};
    die "cannot use encrypt=" . (defined $algorithm && length $algorithm ? $algorithm : '?')
        . ": no key length is known for it\n";
}

# A fresh key, printed in the file with no trailing newline.
# A fresh key: one line of printable text, one character per byte of entropy,
# so a key file can be copied by hand.
sub _new_encrypt_key {
    my ($self, $want) = @_;

    open my $rand, '<', '/dev/urandom'
        or die "cannot read /dev/urandom to create the backup key: $!\n";
    binmode $rand;
    my $raw = '';
    my $got = read($rand, $raw, 128);
    close $rand;
    die "cannot read /dev/urandom to create the backup key\n"
        unless defined $got && $got >= $want;

    my $alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
    return join '', map { substr $alphabet, ord($_) % length($alphabet), 1 }
        split //, substr($raw, 0, $want);
}

sub _write_encrypt_key {
    my ($self, $file, $want) = @_;
    my $key = $self->_new_encrypt_key($want);

    my $dir = File::Basename::dirname($file);
    File::Path::make_path($dir) unless -d $dir;
    my $tmp = "$file.tmp";
    open my $fh, '>', $tmp or die "cannot write $tmp: $!\n";
    binmode $fh;
    print {$fh} $key;
    close $fh;
    chmod 0600, $tmp;
    rename $tmp, $file or die "cannot replace $file: $!\n";
    return 1;
}

# Where the keys older backups were written with are kept, named by the
# SHA-256 id of the key. It sits beside the key file and only the service
# account can read it.
sub encrypt_key_store_dir {
    my $self = shift;
    return $self->encrypt_key_file . '.d';
}

# Copy the current key into the store and return its id. The raw file is copied
# byte for byte, so a key with a trailing newline keeps the same bytes.
sub store_encrypt_key {
    my $self = shift;
    $self->encrypt_key;    # create it on first use and check its length
    my $file = $self->encrypt_key_file;
    open my $fh, '<', $file
        or die "cannot read the backup encryption key file $file: $!\n";
    binmode $fh;
    my $raw = do { local $/; <$fh> };
    close $fh;
    $raw = '' unless defined $raw;

    my $id  = sha256_hex($raw);
    my $dir = $self->encrypt_key_store_dir;
    File::Path::make_path($dir) unless -d $dir;
    chmod 0700, $dir or die "cannot set the backup key store $dir to 0700: $!\n";

    my $target = File::Spec->catfile($dir, $id);
    return $id if -f $target;
    my $tmp = "$target.tmp";
    open my $out, '>', $tmp or die "cannot write $tmp: $!\n";
    binmode $out;
    print {$out} $raw;
    close $out;
    chmod 0600, $tmp;
    rename $tmp, $target or die "cannot replace $target: $!\n";
    return $id;
}

# The id of the key now in the key file.
sub encrypt_key_id {
    my $self = shift;
    $self->encrypt_key;
    my $file = $self->encrypt_key_file;
    open my $fh, '<', $file
        or die "cannot read the backup encryption key file $file: $!\n";
    binmode $fh;
    my $raw = do { local $/; <$fh> };
    close $fh;
    $raw = '' unless defined $raw;
    return sha256_hex($raw);
}

# The stored key for an id, or undef.
sub stored_encrypt_key {
    my ($self, $id) = @_;
    return undef unless defined $id && $id =~ /\A[0-9a-fA-F]{64}\z/;
    my $file = File::Spec->catfile($self->encrypt_key_store_dir, lc $id);
    return -f $file ? $file : undef;
}

# Keep the old key, then write a new key of the same length. Old backups name
# the old id, so they still open; new backups name the new id.
sub rotate_encrypt_key {
    my $self = shift;
    my $algorithm = $self->encrypt;
    die "encryption is off, so there is no backup key to rotate\n"
        unless defined $algorithm && $algorithm ne 'none';

    my $want = $self->encrypt_key_length;
    my $old  = $self->store_encrypt_key;
    $self->_write_encrypt_key($self->encrypt_key_file, $want);
    delete $self->{_encrypt_key};
    my $new = $self->store_encrypt_key;
    return ($old, $new);
}

sub password_key_file {
    my $self = shift;
    my $file = $self->{password_key_file};
    return (defined $file && length $file) ? $file
        : File::Spec->catfile(File::Basename::dirname($self->path), 'xtrachain.key');
}

sub password_set { (defined $_[0]{password_enc} && length $_[0]{password_enc}) ? 1 : 0 }

# The stored password, decrypted on demand. Never written in clear anywhere.
sub password {
    my $self = shift;
    return $self->{_password} if exists $self->{_password};

    return $self->{_password} = undef unless $self->password_set;

    require Xtrachain::Crypto;
    my $plain = eval { Xtrachain::Crypto::decrypt($self->{password_enc}, $self->password_key_file) };
    if ($@) {
        my $error = $@;
        $error =~ s/\s+\z//;
        warn "could not decrypt the stored MySQL password: $error\n";
        return $self->{_password} = undef;
    }
    return $self->{_password} = $plain;
}

# Encrypt and remember a new password (does not save the file by itself).
sub set_password {
    my ($self, $plain, $keyfile) = @_;
    require Xtrachain::Crypto;
    my $key = (defined $keyfile && length $keyfile) ? $keyfile : $self->password_key_file;
    $self->{password_enc} = Xtrachain::Crypto::encrypt($plain, $key);
    $self->{password_key_file} = $key;
    $self->{_password} = $plain;
    return 1;
}

sub clear_password {
    my $self = shift;
    delete $self->{password_enc};
    delete $self->{_password};
    return 1;
}

# Keep a copy of the datadir being overwritten by a restore.
sub restore_backup {
    my $self = shift;
    return 1 unless exists $self->{restore_backup};
    return 1 if $self->{restore_backup};
    return 0;
}

# An upgrade keeps /etc/xtrachain/xtrachain.json, so a config written by an
# older version still names its log through the old name. The service would keep
# writing there for ever and the old directory would never go away: move the log
# to the current path and rewrite the config once.
sub migrate_legacy {
    my $self = shift;
    my $file = $self->log_file;
    return 0 unless defined $file && length $file;
    return 0 unless $file =~ m{(?:\A|/)xbm/xbm\.log\z};

    # Keep the parent of the old directory, so a log below /var/log/xbm lands
    # in /var/log/xtrachain rather than gaining another /var/log on the front.
    my $dir = File::Basename::dirname($file);
    $dir = File::Basename::dirname($dir) if $dir =~ m{(?:\A|/)xbm\z};
    $dir = '/var/log' if $dir eq '.' || $dir eq '' || $dir eq '/';
    my $new = File::Spec->catfile($dir, 'xtrachain', 'xtrachain.log');

    my $new_dir = File::Basename::dirname($new);
    File::Path::make_path($new_dir) unless -d $new_dir;
    if (-f $file && !-e $new) {
        require File::Copy;
        File::Copy::move($file, $new) or File::Copy::copy($file, $new);
        eval { chmod 0640, $new };
    }

    $self->{log_file} = $new;
    # The directory the log lived in only held that log; remove it when the
    # move left it empty, so nothing with the old name stays on the disk.
    my $old_dir = File::Basename::dirname($file);
    eval { rmdir $old_dir };

    my $saved = eval { $self->save; 1 };
    warn "xtrachain: the log file moved from $file to $new"
        . ($saved ? "\n" : " (the config could not be rewritten)\n");
    return 1;
}

# A path with its separators tidied: no doubled separator and no trailing one,
# while "/" stays "/". These settings name directories and files, so the tidied
# path is the same one, just spelled one way.
sub clean_path {
    my $path = shift;
    return $path unless defined $path && length $path;

    my $clean = File::Spec->canonpath($path);
    $clean =~ s{[\\/]+\z}{} if length $clean > 1 && $clean !~ m{\A[\\/]\z};
    return $clean;
}

# The state directory holds the job history and the UI password. A config that
# changes backup_root moves it, so the files go with it instead of the service
# starting again with an empty directory and a default admin/admin login.
#
# The move is two steps on purpose: the copy leaves the old directory in place,
# so a config that then fails to save can be put back exactly as it was. Moving
# and deleting in one go used to leave the old config pointing at a directory
# that no longer existed, and the next request answered "password change
# required" with a brand-new admin/admin login.
sub copy_state {
    my ($from, $to) = @_;
    return 0 unless defined $from && defined $to && length $from && length $to;
    return 0 if File::Spec->rel2abs($from) eq File::Spec->rel2abs($to);
    return 0 unless -d $from;

    die "the state directory $to already exists; move $from there yourself\n"
        if -e $to;

    my $ok = eval {
        File::Path::make_path($to);
        opendir my $dh, $from or die "cannot read $from: $!\n";
        my @names = sort grep { $_ ne '.' && $_ ne '..' } readdir $dh;
        closedir $dh;

        for my $name (@names) {
            _copy_any(File::Spec->catfile($from, $name),
                      File::Spec->catfile($to,   $name));
        }
        1;
    };
    if (!$ok) {
        my $error = $@ || "could not copy $from to $to\n";
        eval { File::Path::remove_tree($to) };    # a half copy is no state at all
        die $error;
    }
    return 1;
}

sub remove_state {
    my $dir = shift;
    return 0 unless defined $dir && length $dir;
    return 0 unless -e $dir;

    File::Path::remove_tree($dir, { error => \my $errors });
    if ($errors && @$errors) {
        my ($first) = %{ $errors->[0] };
        die "$first could not be removed\n";
    }
    return 1;
}

# Copy and then delete, for callers that have nothing else to undo.
sub migrate_state {
    my ($from, $to) = @_;
    my $copied = copy_state($from, $to);
    return 0 unless $copied;
    remove_state($from);
    return 1;
}

sub _copy_any {
    my ($source, $target) = @_;
    if (-d $source) {
        File::Path::make_path($target);
        opendir my $dh, $source or die "cannot read $source: $!\n";
        my @names = sort grep { $_ ne '.' && $_ ne '..' } readdir $dh;
        closedir $dh;
        for my $name (@names) {
            _copy_any(File::Spec->catfile($source, $name),
                      File::Spec->catfile($target, $name));
        }
        return 1;
    }

    require File::Copy;
    File::Copy::copy($source, $target)
        or die "cannot copy $source to $target: $!\n";
    chmod((stat $source)[2] & 07777, $target);
    return 1;
}

# Persist the current configuration, atomically.
sub save {
    my ($self, $path) = @_;
    $path ||= $self->{_path};
    die "no config path to save to\n" unless defined $path && length $path;

    _migrate_ui_auth_token($self);
    my %copy = %$self;
    delete $copy{_path};
    delete $copy{_password};

    my $dir = File::Basename::dirname($path);
    File::Path::make_path($dir) unless -d $dir;

    my $tmp = "$path.tmp";
    open my $fh, '>', $tmp or die "cannot write $tmp: $!\n";
    print {$fh} JSON::PP->new->utf8->canonical->pretty->encode(\%copy);
    close $fh;
    chmod 0600, $tmp;    # the file carries the password ciphertext and the key path
    rename $tmp, $path or die "cannot replace $path: $!\n";
    return 1;
}

# Connection arguments shared by every xtrabackup invocation.
#
# The password never travels in argv: Backup.pm writes a short-lived 0600 option
# file that carries it. This helper only names the server to talk to.
sub connection_args {
    my $self = shift;
    my @args;
    push @args, '--defaults-file=' . $self->defaults_file if length $self->defaults_file;
    push @args, '--socket=' . $self->socket if length $self->socket;
    push @args, '--user=' . $self->user if length $self->user;
    return @args;
}

1;
