package XBM::Run;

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

sub run {
    my ($self, @argv) = @_;
    $self->log->info('$ ' . display(@argv));
    return 0 if $self->dry_run;

    system(@argv);
    my $status = $?;
    if ($status == -1) {
        $self->log->error("could not execute $argv[0]: $!");
        return 255;
    }

    my $exit   = $status >> 8;
    my $signal = $status & 127;
    if ($signal) {
        $self->log->error(sprintf '%s was killed by signal %d', $argv[0], $signal);
        return 128 + $signal;
    }
    return $exit;
}

sub capture {
    my ($self, @argv) = @_;
    $self->log->debug('$ ' . display(@argv));
    return ([], 0) if $self->dry_run;

    open my $fh, '-|', @argv or do {
        $self->log->error("could not execute $argv[0]: $!");
        return (undef, 255);
    };
    my @lines = <$fh>;
    close $fh;

    chomp @lines;
    return (\@lines, $? >> 8);
}

1;
