package Xtrachain::Jobs;

# One background job at a time. A job is a forked child running a coderef,
# with its output captured to a log file, so the web UI stays responsive and
# an hour-long restore cannot block it.
use strict;
use warnings;
use Fcntl qw(O_WRONLY O_CREAT O_TRUNC);
use File::Basename ();
use File::Path qw(make_path);
use File::Spec ();
use JSON::PP ();
use POSIX qw(strftime);

sub new {
    my ($class, %args) = @_;
    my $self = {
        dir         => $args{dir},
        log         => $args{log},
        extra_close => $args{extra_close} || [],
        history     => [],
        current     => undef,
        pid         => undef,
    };
    my $logs = File::Spec->catdir($self->{dir}, 'logs');
    make_path($logs);
    # Job logs carry paths, LSNs and xtrabackup output: the service user's alone.
    eval { chmod 0700, $self->{dir}; chmod 0700, $logs };
    bless $self, $class;
    $self->_load;
    return $self;
}

sub dir { $_[0]{dir} }

sub _file {
    my ($self, $name) = @_;
    return File::Spec->catfile($self->{dir}, $name);
}

sub _decode {
    my ($self, $path) = @_;
    return undef unless -f $path;
    open my $fh, '<', $path or return undef;
    my $raw = do { local $/; <$fh> };
    close $fh;
    my $data = eval { JSON::PP->new->utf8->decode($raw) };
    return $data;
}

# Write to a temporary file and rename it over the old one, so a crash or a
# full disk never leaves a half-written job list behind.
sub _encode {
    my ($self, $path, $data) = @_;
    my $tmp = "$path.tmp.$$";
    sysopen my $fh, $tmp, O_WRONLY | O_CREAT | O_TRUNC, 0600
        or die "cannot write $tmp: $!\n";
    print {$fh} JSON::PP->new->utf8->canonical->pretty->encode($data);
    close $fh;
    chmod 0600, $tmp;
    rename $tmp, $path or do { unlink $tmp; die "cannot write $path: $!\n" };
    return 1;
}

sub _load {
    my $self = shift;
    my $history = $self->_decode($self->_file('jobs.json'));
    $self->{history} = ref $history eq 'ARRAY' ? $history : [];
    my $current = $self->_decode($self->_file('current.json'));
    $self->{current} = ref $current eq 'HASH' ? $current : undef;
    return 1;
}

sub _save_history {
    my $self = shift;
    $self->_encode($self->_file('jobs.json'), $self->{history});
}

sub _save_current {
    my $self = shift;
    my $path = $self->_file('current.json');
    if ($self->{current}) {
        $self->_encode($path, $self->{current});
    } elsif (-f $path) {
        unlink $path;
    }
    return 1;
}

sub history { $_[0]{history} }
sub current { $_[0]{current} }

sub alive {
    my ($self, $pid) = @_;
    return 0 unless $pid;
    return kill(0, $pid) ? 1 : 0;
}

# start(kind => 'full', label => '...', code => sub { ... })
# The coderef runs in the child and should return 0 for success, non-zero for
# failure. Returns ($id) on success or (undef, $error).
sub start {
    my ($self, %job) = @_;

    # A job recorded as current may have died with a server restart: reap it
    # before refusing, so a stale record cannot block every job for good.
    if ($self->current) {
        $self->poll;
    }
    if (my $cur = $self->current) {
        return (undef, "a job is already running: $cur->{kind} ($cur->{id})");
    }
    my $code = $job{code};
    return (undef, 'no job code given') unless ref $code eq 'CODE';

    my $kind = $job{kind} || 'job';
    my $id   = strftime('%Y%m%d-%H%M%S', localtime) . "-$kind";
    my $log_path = File::Spec->catfile($self->{dir}, 'logs', "$id.log");

    my $pid = fork();
    if (!defined $pid) {
        return (undef, "could not fork: $!");
    }

    if ($pid == 0) {
        # Child: detach from the server, capture all output. The request's
        # deadline must not follow us here -- a backup runs far longer.
        alarm 0;
        $SIG{ALRM} = 'DEFAULT';
        for my $fh (@{ $self->{extra_close} }, @{ $job{close} || [] }) {
            eval { close $fh };
        }
        sysopen my $log_fh, $log_path, O_WRONLY | O_CREAT | O_TRUNC, 0600 or exit 1;
        open STDOUT, '>&', $log_fh or exit 1;
        close $log_fh;
        chmod 0600, $log_path;
        open STDERR, '>&', \*STDOUT or exit 1;
        $| = 1;
        # A backup names its directory after this id, so one backup has exactly
        # one job log and the UI can pair the row with it.
        $ENV{XTRACHAIN_JOB_ID} = $id;
        my $rc  = eval { $code->() };
        my $err = $@;
        if ($err) {
            print "FATAL: $err";
            exit 1;
        }
        exit($rc ? 1 : 0);
    }

    $self->{pid} = $pid;
    $self->{current} = {
        id      => $id,
        kind    => $kind,
        label   => $job{label} || $kind,
        pid     => $pid,
        started => time,
        log     => $log_path,
    };
    $self->_save_current;
    $self->{log}->info("started job $id (pid $pid)");
    return ($id, undef);
}

# Reaps a finished child and moves it to the history. Returns the running job
# while it is still alive, undef when nothing is running.
sub poll {
    my $self = shift;
    my $cur = $self->{current} or return undef;
    my $pid = $cur->{pid};

    my $finished = 0;
    my $status = 0;

    if (defined $self->{pid} && $self->{pid} == $pid) {
        my $reaped = waitpid($pid, 1);    # WNOHANG
        if ($reaped == $pid) {
            $finished = 1;
            $status = $?;
            $self->{pid} = undef;
        } elsif ($reaped == -1) {
            $finished = 1;
            $status = 0;
            $self->{pid} = undef;
        }
    } elsif (!$self->alive($pid)) {
        $finished = 1;
        $status = 0;
    }

    return $cur unless $finished;

    my $exit = $status >> 8;
    my $entry = {
        %$cur,
        finished => time,
        seconds  => time - $cur->{started},
        exit     => $exit,
        status   => $exit ? 'failed' : 'ok',
    };
    push @{ $self->{history} }, $entry;
    shift @{ $self->{history} }
        while @{ $self->{history} } > 40;

    $self->{current} = undef;
    $self->_save_current;
    $self->_save_history;
    $self->{log}->info("job $entry->{id} finished with exit $exit");
    return undef;
}

sub cancel {
    my $self = shift;
    my $cur = $self->{current} or return (0, 'nothing to cancel');
    my $pid = $cur->{pid};
    kill 'TERM', $pid or return (0, "could not signal pid $pid");
    $self->{log}->warn("sent TERM to job $cur->{id}");
    return (1, undef);
}

sub log_path {
    my ($self, $id) = @_;
    return undef unless defined $id && $id =~ /\A[A-Za-z0-9._-]+\z/;
    return File::Spec->catfile($self->{dir}, 'logs', "$id.log");
}

# Last $max bytes of a job log, for the UI panel.
sub log_tail {
    my ($self, $id, $max) = @_;
    $max ||= 20000;
    my $path = $self->log_path($id);
    return '' unless defined $path && -f $path;

    my $size = -s $path;
    open my $fh, '<', $path or return '';
    if ($size > $max) {
        seek $fh, $size - $max, 0;
        my $skipped = <$fh>;    # drop the partial first line
    }
    my $text = do { local $/; <$fh> };
    close $fh;
    return defined $text ? $text : '';
}

# The whole job log, for the UI's Download button. undef when there is no such
# log, so the caller can answer 404 instead of an empty file.
sub log_text {
    my ($self, $id) = @_;
    my $path = $self->log_path($id);
    return undef unless defined $path && -f $path;

    open my $fh, '<', $path or return undef;
    my $text = do { local $/; <$fh> };
    close $fh;
    return defined $text ? $text : '';
}

1;
