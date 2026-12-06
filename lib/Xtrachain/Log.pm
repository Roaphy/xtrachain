package Xtrachain::Log;

# Leveled logging to the console and to an optional log file.
use strict;
use warnings;
use POSIX qw(strftime);
use File::Basename ();
use File::Path ();

my %RANK = (debug => 0, info => 1, warn => 2, error => 3);

sub new {
    my ($class, %args) = @_;
    my $self = {
        level => $args{level} || 'info',
        file  => $args{file},
        fh    => undef,
    };
    $self->{level} = 'debug' if $args{verbose};
    return bless $self, $class;
}

sub _fh {
    my $self = shift;
    return $self->{fh} if $self->{fh};

    my $file = $self->{file};
    return undef unless defined $file && length $file;

    my $dir = File::Basename::dirname($file);
    File::Path::make_path($dir) unless -d $dir;
    open my $fh, '>>', $file or die "cannot write log file $file: $!\n";
    eval { chmod 0640, $file };    # best effort: it may live somewhere we do not own
    $fh->autoflush(1);
    return $self->{fh} = $fh;
}

sub log {
    my ($self, $level, $message) = @_;
    return 0 if $RANK{$level} < $RANK{ $self->{level} };
    chomp $message;

    my $line = sprintf "%s [%-5s] %s\n",
        strftime('%Y-%m-%d %H:%M:%S', localtime), $level, $message;

    my $fh = $self->_fh;
    print {$fh} $line if $fh;

    my $handle = ($level eq 'info' || $level eq 'debug') ? \*STDOUT : \*STDERR;
    print {$handle} $line;
    return 1;
}

sub debug { $_[0]->log('debug', $_[1]) }
sub info  { $_[0]->log('info',  $_[1]) }
sub warn  { $_[0]->log('warn',  $_[1]) }
sub error { $_[0]->log('error', $_[1]) }

1;
