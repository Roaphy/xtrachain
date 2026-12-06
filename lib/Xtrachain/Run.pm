package Xtrachain::Run;

# Runs external commands without a shell, logging what was executed.
# In dry-run mode nothing is executed, the command is only logged.
use strict;
use warnings;

sub new {
    my ($class, %args) = @_;
    return bless {
        dry_run => $args{dry_run} ? 1 : 0,
        log     => $args{log},
    }, $class;
}

sub dry_run { $_[0]{dry_run} }
sub log     { $_[0]{log} }

sub quote_arg {
    my $arg = shift;
    return "''" if !defined $arg || $arg eq '';
    return $arg if $arg =~ /\A[A-Za-z0-9_@%+=:,.\/\\-]+\z/;
    $arg =~ s/'/'\\''/g;
    return "'$arg'";
}

sub display { join ' ', map { quote_arg($_) } @_ }

# xtrabackup writes two note lines for every file it copies: "Copying ..." and
# the matching "Done: Copying ...". A 64-backup validate is 15k of those, half
# of them the echo, so the pump below keeps the first line of each pair and
# drops the echo: every file still appears in the job log, once.
my $COPY_ECHO = qr/\[Xtrabackup\] Done: Copying /;

sub run {
    my ($self, @argv) = @_;
    $self->log->info('$ ' . display(@argv));
    return 0 if $self->dry_run;

    # Both streams come back through one pipe, so they keep their order and
    # every line goes through the filter. Left as system(), xtrabackup's notes
    # (most of its output goes to stderr) would bypass it and land twice again.
    my $pid = open my $fh, '-|';
    if (!defined $pid) {
        $self->log->error("could not run $argv[0]: $!");
        return 255;
    }
    if (!$pid) {
        open STDERR, '>&', \*STDOUT or exit 255;
        no warnings 'exec';    # exec only comes back when it failed
        exec { $argv[0] } @argv;
        print STDERR "could not execute $argv[0]: $!\n";
        exit 255;
    }

    $self->_pass_through($fh);
    close $fh;
    my $status = $?;

    my $exit   = $status >> 8;
    my $signal = $status & 127;
    if ($signal) {
        $self->log->error(sprintf '%s was killed by signal %d', $argv[0], $signal);
        return 128 + $signal;
    }
    return $exit;
}

# Copy a child's output to our stdout -- the job log while a job runs -- one
# line per file, skipping the duplicate progress echo.
sub _pass_through {
    my ($self, $fh) = @_;
    local $| = 1;    # the UI tails this log while the job runs
    while (my $line = <$fh>) {
        next if $line =~ $COPY_ECHO;
        print $line;
    }
    return 1;
}

# Captures stdout AND stderr. xtrabackup writes --version (and most of its
# progress output) to stderr, so a stdout-only pipe made a working binary look
# missing to the UI.
sub capture {
    my ($self, @argv) = @_;
    $self->log->debug('$ ' . display(@argv));
    return ([], 0) if $self->dry_run;

    my $pid = open my $fh, '-|';
    if (!defined $pid) {
        $self->log->error("could not fork for $argv[0]: $!");
        return (undef, 255);
    }

    if (!$pid) {
        open STDERR, '>&', \*STDOUT or exit 255;
        no warnings 'exec';    # exec does not return; the lines below are for failure
        exec { $argv[0] } @argv;
        print STDERR "could not execute $argv[0]: $!\n";
        exit 255;
    }

    my @lines = <$fh>;
    close $fh;
    my $rc = $? >> 8;

    chomp @lines;
    return (\@lines, $rc);
}

1;
