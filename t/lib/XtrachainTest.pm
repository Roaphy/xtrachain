package XtrachainTest;

# Shared helpers for the test suite: a throw-away workspace, a config that
# points at the mock xtrabackup, and a quiet wrapper so the tool's own log lines
# do not litter TAP output.
use strict;
use warnings;
use Exporter 'import';
use File::Basename ();
use File::Path qw(make_path);
use File::Spec ();
use File::Temp ();
use JSON::PP ();

our @EXPORT_OK = qw(
    workspace mock_path write_config new_config new_backup quiet
    slurp read_json write_json stage_dirs mock_calls tick
);

my @WORKSPACES;

# Backup names are second-resolution, so two runs inside the same second would
# collide. Wait for the clock to tick instead of sleeping a fixed time.
sub tick {
    my $start = time;
    select(undef, undef, undef, 0.05) while time == $start;
    return 1;
}

# A fresh directory per test file: backups, datadir, tmp and the mock's state.
# TMPDIR is redirected too, so a test can prove the short-lived option file that
# carries the MySQL password is really removed.
sub workspace {
    my $dir = File::Temp->newdir('xtrachain-test-XXXXXX', TMPDIR => 1);
    push @WORKSPACES, $dir;    # keep the object alive for the whole file
    my $path = "$dir";

    make_path(map { File::Spec->catdir($path, $_) } qw(backups datadir tmp mock-state bin));
    $ENV{XTRACHAIN_MOCK_STATE} = File::Spec->catdir($path, 'mock-state');
    $ENV{TMPDIR}         = File::Spec->catdir($path, 'tmp');
    $ENV{TEMP}           = $ENV{TMPDIR};
    $ENV{TMP}            = $ENV{TMPDIR};

    return $path;
}

# The mock is copied into the workspace and made executable, so the suite works
# even from a checkout where the file mode was not preserved.
sub mock_path {
    my $dir = shift;
    my $src = File::Spec->catfile(
        File::Basename::dirname(__FILE__), File::Spec->updir(), 'mock', 'xtrabackup');
    my $dst = File::Spec->catfile($dir, 'bin', 'xtrabackup');

    open my $in, '<', $src or die "cannot read $src: $!\n";
    my $body = do { local $/; <$in> };
    close $in;

    open my $out, '>', $dst or die "cannot write $dst: $!\n";
    print {$out} $body;
    close $out;
    chmod 0755, $dst;

    return $dst;
}

# Write a config file; %over overrides top-level keys (nested blocks whole).
sub write_config {
    my ($dir, %over) = @_;

    my %config = (
        xtrabackup_bin => mock_path($dir),
        backup_root    => File::Spec->catdir($dir, 'backups'),
        datadir        => File::Spec->catdir($dir, 'datadir'),
        log_file       => File::Spec->catfile($dir, 'xtrachain.log'),
        parallel       => 1,
        compress       => 'none',
        encrypt        => 'none',
        extra_args     => [],
        schedule       => { enabled => 1, inc_every_minutes => 15, full_every_days => 1 },
        retention      => { full_backups => 3 },
        restore_backup => 1,
        ui             => { bind => '127.0.0.1', port => 8765 },
    );
    $config{$_} = $over{$_} for keys %over;

    my $path = File::Spec->catfile($dir, 'xtrachain.json');
    write_json($path, \%config);
    return $path;
}

sub new_config {
    my ($class, %over) = @_;
    require Xtrachain::Config;
    return Xtrachain::Config->load(write_config($class, %over));
}

sub new_backup {
    my ($class, %over) = @_;
    my %flags = (
        force => delete $over{force},
        yes   => delete $over{yes},
    );
    return quiet(sub {
        require Xtrachain::Backup;
        require Xtrachain::Log;
        require Xtrachain::Run;
        my $config = new_config($class, %over);
        my $log = Xtrachain::Log->new(file => $config->log_file, level => 'error');
        return Xtrachain::Backup->new(
            config => $config,
            log    => $log,
            run    => Xtrachain::Run->new(log => $log),
            %flags,
        );
    });
}

# Run $code with stdout and stderr discarded: the tool logs to the console.
sub quiet {
    my $code = shift;
    my $null = File::Spec->devnull;

    open my $save_out, '>&', \*STDOUT or die "cannot dup STDOUT: $!\n";
    open my $save_err, '>&', \*STDERR or die "cannot dup STDERR: $!\n";
    open STDOUT, '>', $null or die "cannot open $null: $!\n";
    open STDERR, '>', $null or die "cannot open $null: $!\n";

    my $result = eval { $code->() };
    my $error  = $@;

    open STDOUT, '>&', $save_out;
    open STDERR, '>&', $save_err;

    die $error if $error;
    return $result;
}

sub slurp {
    my $path = shift;
    open my $fh, '<', $path or die "cannot read $path: $!\n";
    my $body = do { local $/; <$fh> };
    close $fh;
    return $body;
}

sub read_json {
    my $path = shift;
    return JSON::PP->new->utf8->decode(slurp($path));
}

sub write_json {
    my ($path, $data) = @_;
    my $dir = File::Basename::dirname($path);
    make_path($dir) unless -d $dir;
    open my $fh, '>', $path or die "cannot write $path: $!\n";
    print {$fh} JSON::PP->new->utf8->canonical->pretty->encode($data);
    close $fh;
    return $path;
}

# The directories under backup_root, newest last, ignoring .stage and .xtrachain.
sub stage_dirs {
    my $paths = shift;
    opendir my $dh, $paths or return ();
    my @names = grep { /\A\d{8}-\d{6}-(?:full|inc)\z/ } readdir $dh;
    closedir $dh;
    return sort @names;
}

# What the mock was asked to run, one line per invocation.
sub mock_calls {
    my $path = $ENV{XTRACHAIN_MOCK_STATE} && File::Spec->catfile($ENV{XTRACHAIN_MOCK_STATE}, 'calls.log');
    return () unless defined $path && -f $path;
    return split /\n/, slurp($path);
}

1;
