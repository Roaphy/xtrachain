package Xtrachain::Activity;

# A short log of the actions taken in the web UI: who deleted, restored,
# validated or changed what, and how it ended. It lives in the state directory
# as one JSON file, and every call reads or writes that file, so the log is the
# same whether it is read from the UI or from a command.

use strict;
use warnings;
use File::Path ();
use File::Spec ();
use JSON::PP ();

our $VERSION = '0.4.0';

# How many entries are kept; the oldest fall off the front.
our $KEEP = 500;

sub new {
    my ($class, %args) = @_;
    my $dir = defined $args{dir} ? $args{dir} : '';
    return bless { dir => $dir }, $class;
}

sub file {
    my $self = shift;
    return '' unless defined $self->{dir} && length $self->{dir};
    return File::Spec->catfile($self->{dir}, 'activity.json');
}

sub _load {
    my $self = shift;
    my $path = $self->file;
    return [] unless length $path && -f $path;

    open my $fh, '<', $path or return [];
    local $/;
    my $raw = <$fh>;
    close $fh;
    return [] unless defined $raw && length $raw;

    my $list = eval { JSON::PP->new->utf8->decode($raw) };
    return ref $list eq 'ARRAY' ? $list : [];
}

sub _save {
    my ($self, $list) = @_;
    my $path = $self->file;
    return unless length $path;

    my $dir = $self->{dir};
    File::Path::make_path($dir) unless -d $dir;

    my $body = eval { JSON::PP->new->utf8->canonical->pretty->encode($list) };
    return unless defined $body;

    my $tmp = "$path.tmp";
    open my $fh, '>', $tmp or return;
    print {$fh} $body;
    close $fh;
    chmod 0600, $tmp;
    rename $tmp, $path;
    return;
}

# Add one action. The time and a "started" status are filled in when unset.
sub add {
    my ($self, %entry) = @_;
    $entry{time}   = time unless defined $entry{time};
    $entry{status} = 'started' unless defined $entry{status} && length $entry{status};

    my $list = $self->_load;
    my $row = {
        time   => 0 + $entry{time},
        user   => defined $entry{user}   ? "$entry{user}"   : '',
        action => defined $entry{action} ? "$entry{action}" : 'action',
        detail => defined $entry{detail} ? "$entry{detail}" : '',
        status => $entry{status},
    };
    $row->{job} = "$entry{job}" if defined $entry{job} && length $entry{job};

    push @$list, $row;
    shift @$list while @$list > $KEEP;
    $self->_save($list);
    return;
}

# Record the outcome of a job's action, if one is still "started".
sub finish {
    my ($self, $job, $status) = @_;
    return unless defined $job && length $job;

    my $list    = $self->_load;
    my $changed = 0;
    for (my $i = $#$list; $i >= 0; $i--) {
        my $row = $list->[$i];
        next unless ref $row eq 'HASH';
        next unless defined $row->{job} && $row->{job} eq $job;
        next unless defined $row->{status} && $row->{status} eq 'started';
        $row->{status} = (defined $status && length $status) ? $status : 'ok';
        $changed = 1;
        last;
    }
    $self->_save($list) if $changed;
    return;
}

# The entries, newest first, up to limit.
sub list {
    my ($self, $limit) = @_;
    my $entries = $self->_load;
    if (defined $limit && $limit > 0 && @$entries > $limit) {
        $entries = [ @$entries[ -$limit .. -1 ] ];
    }
    return [ reverse @$entries ];
}

# Remove the whole log.
sub clear {
    my $self = shift;
    my $path = $self->file;
    return 1 unless length $path;
    return 1 unless -e $path;
    return unlink($path) ? 1 : 0;
}

1;
