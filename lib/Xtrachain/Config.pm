package Xtrachain::Config;

# Loads and validates the manager's JSON configuration.
use strict;
use warnings;
use File::Basename ();
use File::Path ();
use File::Spec ();
use JSON::PP ();

my @DEFAULT_PATHS = ('xtrabackup.json', '/etc/xtrachain/xtrachain.json');

sub load {
    my ($class, $path) = @_;
    if (!defined $path || $path eq '') {
        $path = $ENV{XTRACHAIN_CONFIG};
        # XBM_CONFIG is the name earlier releases documented. A unit file or a
        # shell that still exports it keeps working.
        $path = $ENV{XBM_CONFIG} if !defined $path || $path eq '';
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

    return $class->new($data, $path);
}

sub new {
    my ($class, $data, $path) = @_;

    die "backup_root is required in the config\n"
        unless defined $data->{backup_root} && length $data->{backup_root};

    $data->{xtrabackup_bin} = 'xtrabackup'
        unless defined $data->{xtrabackup_bin} && length $data->{xtrabackup_bin};
    for my $key (qw(datadir defaults_file user log_file compress encrypt encrypt_key_file)) {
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
        for my $key (qw(user auth_token)) {
            die "ui.$key must be a string\n"
                if defined $ui->{$key} && ref $ui->{$key};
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

    for my $key (qw(stage_root state_dir socket password_enc password_key_file datadir_owner)) {
        die "$key must be a string\n" if defined $data->{$key} && ref $data->{$key};
    }

    if (defined $data->{restore_backup} && ref $data->{restore_backup}) {
        die "restore_backup must be true or false\n";
    }

    $data->{_path} = $path;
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

sub keep_full {
    my $self = shift;
    my $keep = $self->retention->{full_backups};
    return defined $keep ? $keep : 3;
}

sub max_age_days { $_[0]->retention->{max_age_days} }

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
        auth_token => (defined $ui->{auth_token} && length $ui->{auth_token})
            ? $ui->{auth_token} : undef,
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

sub state_dir {
    my $self = shift;
    my $dir = $self->{state_dir};
    return $dir if defined $dir && length $dir;

    my $root = $self->backup_root;
    my $new  = File::Spec->catdir($root, '.xtrachain');
    return $new if -d $new;
    # A host upgraded from the release that kept its schedule, job history and
    # UI password in .xbm must not quietly start over with a fresh, empty one.
    my $old = File::Spec->catdir($root, '.xbm');
    return $old if -d $old;
    return $new;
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
sub _write_encrypt_key {
    my ($self, $file, $want) = @_;

    open my $rand, '<', '/dev/urandom'
        or die "cannot read /dev/urandom to create the backup key: $!\n";
    binmode $rand;
    my $raw = '';
    my $got = read($rand, $raw, 128);
    close $rand;
    die "cannot read /dev/urandom to create the backup key\n"
        unless defined $got && $got >= $want;

    # The key becomes one line of printable text, one character per byte of
    # entropy, so a key file can be copied by hand and cannot be mangled by a
    # shell or an editor that dislikes raw bytes.
    my $alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
    my $key = join '', map { substr $alphabet, ord($_) % length($alphabet), 1 }
        split //, substr($raw, 0, $want);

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

# Persist the current configuration, atomically.
sub save {
    my ($self, $path) = @_;
    $path ||= $self->{_path};
    die "no config path to save to\n" unless defined $path && length $path;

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
