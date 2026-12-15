package Xtrachain::Schedule;

# Remembers when the last full and incremental backups ran, and decides what
# the scheduler should start next. State survives restarts.
use strict;
use warnings;
use Fcntl qw(O_WRONLY O_CREAT O_TRUNC);
use JSON::PP ();
use File::Basename ();
use File::Path ();
use File::Spec ();

sub new {
    my ($class, %args) = @_;
    my $self = { file => $args{file}, data => {} };
    bless $self, $class;
    $self->_load;
    return $self;
}

sub file { $_[0]{file} }
sub data { $_[0]{data} }

# A restore into the live datadir ends the chain: everything the increments were
# built on is gone, so the next backup must be a full one. The marker sits
# beside schedule.json, so the scheduler, the CLI and the UI all see it.
sub marker_file {
    my $self = shift;
    my $file = $self->{file};
    return undef unless defined $file && length $file;
    return File::Spec->catfile(File::Basename::dirname($file), 'full-required');
}

sub require_full {
    my ($self, $reason) = @_;
    my $path = $self->marker_file or return 0;
    my $dir = File::Basename::dirname($path);
    File::Path::make_path($dir) unless -d $dir;
    eval { chmod 0700, $dir };
    my $tmp = "$path.tmp.$$";
    sysopen my $fh, $tmp, O_WRONLY | O_CREAT | O_TRUNC, 0600
        or die "cannot write $tmp: $!\n";
    print {$fh} ($reason || 'chain reset') . "\n";
    close $fh;
    chmod 0600, $tmp;
    rename $tmp, $path or do { unlink $tmp; die "cannot write $path: $!\n" };
    return 1;
}

sub full_required {
    my $self = shift;
    my $path = $self->marker_file or return undef;
    return undef unless -f $path;
    open my $fh, '<', $path or return 'chain reset';
    my $why = <$fh>;
    close $fh;
    $why = 'chain reset' unless defined $why && length $why;
    $why =~ s/\s+\z//;
    return $why;
}

sub clear_full_required {
    my $self = shift;
    my $path = $self->marker_file or return 0;
    unlink $path if defined $path && -f $path;
    return 1;
}

sub _load {
    my $self = shift;
    my $path = $self->{file};
    return 1 unless defined $path && -f $path;
    open my $fh, '<', $path or return 1;
    my $raw = do { local $/; <$fh> };
    close $fh;
    my $data = eval { JSON::PP->new->utf8->decode($raw) };
    $self->{data} = $data if ref $data eq 'HASH';
    return 1;
}

sub save {
    my $self = shift;
    my $path = $self->{file};
    return 0 unless defined $path && length $path;
    my $dir = File::Basename::dirname($path);
    File::Path::make_path($dir) unless -d $dir;
    eval { chmod 0700, $dir };
    # A temporary file and a rename: an interrupted save keeps the old state
    # instead of leaving half a JSON file that reads as no state at all.
    my $tmp = "$path.tmp.$$";
    sysopen my $fh, $tmp, O_WRONLY | O_CREAT | O_TRUNC, 0600
        or die "cannot write $tmp: $!\n";
    print {$fh} JSON::PP->new->utf8->canonical->pretty->encode($self->{data});
    close $fh;
    chmod 0600, $tmp;
    rename $tmp, $path or do { unlink $tmp; die "cannot write $path: $!\n" };
    return 1;
}

sub mark {
    my ($self, $kind, $when) = @_;
    $when ||= time;
    $self->{data}{ "last_$kind" } = $when;
    $self->{data}{last_kind} = $kind;
    delete $self->{data}{failed_at};
    $self->save;
    $self->clear_full_required if $kind eq 'full';
    return 1;
}

sub mark_failed {
    my ($self, $when) = @_;
    $self->{data}{failed_at} = $when || time;
    $self->save;
    return 1;
}

# A failed backup backs off for five minutes instead of retrying every tick.
sub retry_blocked {
    my ($self, $now) = @_;
    my $failed = $self->{data}{failed_at} or return 0;
    return $now < $failed + 300 ? 1 : 0;
}

# 'full', 'inc' or undef, given the config's schedule block.
sub due {
    my ($self, $settings, $now) = @_;
    $now ||= time;
    return undef unless ref $settings eq 'HASH' && $settings->{enabled};
    return undef if $self->retry_blocked($now);

    # A restore reset the chain: a full backup comes first, whatever the
    # intervals say.
    return 'full' if $self->full_required;

    my $last_full = $self->{data}{last_full} || 0;
    my $last_inc  = $self->{data}{last_inc}  || $last_full;

    my $full_days = $settings->{full_every_days};
    if (defined $full_days && $full_days > 0
        && $now >= $last_full + $full_days * 86400) {
        return 'full';
    }

    my $inc_minutes = $settings->{inc_every_minutes};
    if (defined $inc_minutes && $inc_minutes > 0
        && $now >= $last_inc + $inc_minutes * 60) {
        return 'inc';
    }

    return undef;
}

# When the next incremental is expected, for the UI.
sub next_inc_at {
    my ($self, $settings) = @_;
    return undef unless ref $settings eq 'HASH';
    my $minutes = $settings->{inc_every_minutes};
    return undef unless defined $minutes && $minutes > 0;
    my $last = $self->{data}{last_inc} || $self->{data}{last_full} || 0;
    return $last ? $last + $minutes * 60 : undef;
}

sub next_full_at {
    my ($self, $settings) = @_;
    return undef unless ref $settings eq 'HASH';
    my $days = $settings->{full_every_days};
    return undef unless defined $days && $days > 0;
    my $last = $self->{data}{last_full} || 0;
    return $last ? $last + $days * 86400 : undef;
}

1;
