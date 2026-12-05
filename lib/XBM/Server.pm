package XBM::Server;

# A small HTTP server on core Perl only (IO::Socket::INET, IO::Select) that
# serves one HTML page and a JSON API, and ticks the backup scheduler once a
# second. Every long operation runs as a forked job, so requests stay fast.
use strict;
use warnings;
use IO::Select ();
use IO::Socket::INET ();
use JSON::PP ();
use File::Path ();
use File::Spec ();
use POSIX qw(strftime);

use XBM::Backup;
use XBM::Config;
use XBM::Jobs;
use XBM::Log;
use XBM::Run;
use XBM::Schedule;

sub new {
    my ($class, %args) = @_;
    my $config = $args{config};
    my $state  = $config->state_dir;
    File::Path::make_path($state) unless -d $state;

    my $self = {
        config             => $config,
        log                => $args{log},
        assets             => $args{assets},
        version            => $args{version} || '1.0.0',
        bind               => $args{bind},
        port               => $args{port},
        schedule_enabled   => defined $args{schedule} ? ($args{schedule} ? 1 : 0) : 1,
        xtrabackup_version => undef,
        last_tick          => 0,
    };
    $self->{jobs} = XBM::Jobs->new(dir => $state, log => $self->{log});
    $self->{schedule} = XBM::Schedule->new(
        file => File::Spec->catfile($state, 'schedule.json'),
    );
    return bless $self, $class;
}

sub config   { $_[0]{config} }
sub jobs     { $_[0]{jobs} }
sub schedule { $_[0]{schedule} }
sub log      { $_[0]{log} }

# --------------------------------------------------------------------- http --

sub run {
    my $self = shift;
    my $ui   = $self->config->ui;
    my $addr = (defined $self->{bind} && length $self->{bind}) ? $self->{bind} : $ui->{bind};
    my $port = $self->{port} || $ui->{port};

    my $sock = IO::Socket::INET->new(
        LocalAddr => $addr,
        LocalPort => $port,
        Proto     => 'tcp',
        Listen    => 24,
        ReuseAddr => 1,
    ) or die "cannot listen on $addr:$port: $!\n";

    $self->{jobs}{extra_close} = [$sock];

    $self->log->info("xtrabackup UI: http://$addr:$port  (config " . $self->config->path . ')');
    if ($addr ne '127.0.0.1' && $addr ne 'localhost' && $addr ne '::1') {
        $self->log->warn("this UI has no login; $addr is reachable from the network, "
            . 'so anyone who can open it can restore over your data');
    }

    my $select = IO::Select->new($sock);
    while (1) {
        if ($select->can_read(1)) {
            my $client = $sock->accept;
            if ($client) {
                $self->handle($client);
            }
        }
        $self->tick;
    }
}

sub handle {
    my ($self, $client) = @_;
    $client->autoflush(1);
    my $ok = eval { $self->_handle($client); 1 };
    if (!$ok) {
        my $err = $@ || 'unknown error';
        chomp $err;
        $self->log->error("request failed: $err");
        eval { $self->respond($client, 500, 'text/plain; charset=utf-8', "xbm: $err\n") };
    }
    eval { close $client };
    return 1;
}

sub _handle {
    my ($self, $client) = @_;

    my $request = <$client>;
    return 1 unless defined $request;
    $request =~ s/\r?\n\z//;
    my ($method, $target) = $request =~ /\A([A-Za-z]+)\s+(\S+)/
        or return $self->respond($client, 400, 'text/plain', "bad request\n");

    my %headers;
    while (my $line = <$client>) {
        $line =~ s/\r?\n\z//;
        last unless length $line;
        my ($key, $value) = $line =~ /\A([^:]+):\s*(.*)\z/ or next;
        $headers{ lc $key } = $value;
    }

    my $body = '';
    if (defined $headers{'content-length'}) {
        my $length = $headers{'content-length'};
        return $self->respond($client, 400, 'text/plain', "bad content length\n")
            unless $length =~ /\A\d+\z/ && $length <= 5_000_000;
        my $read = 0;
        while ($read < $length) {
            my $got = read($client, my $chunk, $length - $read);
            last unless $got;
            $body .= $chunk;
            $read += $got;
        }
    }

    my ($path, $query) = split /\?/, $target, 2;
    my %params;
    if (defined $query) {
        for my $pair (split /&/, $query) {
            my ($key, $value) = split /=/, $pair, 2;
            next unless defined $key && length $key;
            $params{ _decode($key) } = defined $value ? _decode($value) : '';
        }
    }

    $method = uc $method;
    unless ($method eq 'GET' || $method eq 'POST') {
        return $self->respond($client, 405, 'text/plain', "method not allowed\n");
    }

    if ($method eq 'GET') {
        return $self->serve_index($client) if $path eq '/' || $path eq '/index.html';
        return $self->respond($client, 204, 'text/plain', '') if $path eq '/favicon.ico';
        return $self->respond_json($client, 200, $self->state) if $path eq '/api/state';
        return $self->serve_log($client, $params{id}) if $path eq '/api/log';
        return $self->respond($client, 404, 'text/plain', "not found\n");
    }

    # Every state-changing call needs the custom header: a page on another
    # origin cannot send it without a preflight we never approve.
    unless (($headers{'x-requested-with'} || '') eq 'xbm') {
        return $self->respond($client, 403, 'text/plain', "missing X-Requested-With: xbm\n");
    }

    my $json = {};
    if (length $body) {
        $json = eval { JSON::PP->new->utf8->decode($body) };
        return $self->respond($client, 400, 'text/plain', "invalid JSON body\n")
            unless ref $json eq 'HASH';
    }

    return $self->api_nearest($client, $json)  if $path eq '/api/nearest';
    return $self->api_pitr($client, $json)     if $path eq '/api/pitr';
    return $self->api_backup($client, $json)   if $path eq '/api/backup';
    return $self->api_validate($client, $json) if $path eq '/api/validate';
    return $self->api_restore($client, $json)  if $path eq '/api/restore';
    return $self->api_prune($client, $json)    if $path eq '/api/prune';
    return $self->api_cancel($client, $json)   if $path eq '/api/cancel';
    return $self->api_config($client, $json)   if $path eq '/api/config';

    return $self->respond($client, 404, 'text/plain', "not found\n");
}

sub _decode {
    my $text = shift;
    $text =~ tr/+/ /;
    $text =~ s/%([0-9A-Fa-f]{2})/chr hex $1/ge;
    return $text;
}

sub respond {
    my ($self, $client, $status, $type, $body) = @_;
    my %reason = (
        200 => 'OK', 204 => 'No Content', 400 => 'Bad Request', 403 => 'Forbidden',
        404 => 'Not Found', 405 => 'Method Not Allowed', 409 => 'Conflict',
        422 => 'Unprocessable Entity', 500 => 'Internal Server Error',
    );
    $body = '' unless defined $body;
    print {$client} "HTTP/1.1 $status " . ($reason{$status} || 'OK') . "\r\n";
    print {$client} "Content-Type: $type\r\n";
    print {$client} 'Content-Length: ' . length($body) . "\r\n";
    print {$client} "Cache-Control: no-store\r\n";
    print {$client} "Connection: close\r\n\r\n";
    print {$client} $body;
    return 1;
}

sub respond_json {
    my ($self, $client, $status, $data) = @_;
    my $body = JSON::PP->new->utf8->canonical->encode($data);
    return $self->respond($client, $status, 'application/json; charset=utf-8', $body);
}

sub serve_index {
    my ($self, $client) = @_;
    my $file = File::Spec->catfile($self->{assets}, 'index.html');
    return $self->respond($client, 500, 'text/plain', "missing $file\n") unless -f $file;
    open my $fh, '<', $file or return $self->respond($client, 500, 'text/plain', "cannot read $file\n");
    my $html = do { local $/; <$fh> };
    close $fh;
    return $self->respond($client, 200, 'text/html; charset=utf-8', $html);
}

sub serve_log {
    my ($self, $client, $id) = @_;
    if (!defined $id || $id eq '') {
        my $current = $self->jobs->current;
        if ($current) {
            $id = $current->{id};
        } else {
            my $history = $self->jobs->history;
            $id = $history->[-1]{id} if @$history;
        }
    }
    my $text = defined $id ? $self->jobs->log_tail($id) : '';
    return $self->respond($client, 200, 'text/plain; charset=utf-8', $text);
}

# --------------------------------------------------------------------- api ---

sub _no_job_error {
    my ($self, $client, $error) = @_;
    return $self->respond_json($client, 409, { error => $error });
}

sub _job {
    my ($self, $client, $kind, $label, $work, %flags) = @_;
    my $config = $self->config;
    my $client_ref = $client;

    my ($id, $error) = $self->jobs->start(
        kind   => $kind,
        label  => $label,
        close  => [$client_ref],
        code   => sub {
            my $log = XBM::Log->new(file => $config->log_file);
            my $run = XBM::Run->new(log => $log);
            my $backup = XBM::Backup->new(
                config => $config,
                log    => $log,
                run    => $run,
                force  => $flags{force} ? 1 : 0,
                yes    => $flags{yes} ? 1 : 0,
            );
            return $work->($backup, $log);
        },
    );

    if (!$id) {
        return $self->_no_job_error($client, $error);
    }
    return $self->respond_json($client, 200, { id => $id, kind => $kind, label => $label });
}

sub api_backup {
    my ($self, $client, $json) = @_;
    my $kind = $json->{type} || '';
    unless ($kind eq 'full' || $kind eq 'inc') {
        return $self->respond_json($client, 400, { error => q{type must be "full" or "inc"} });
    }
    return $self->_job(
        $client, $kind, $kind eq 'full' ? 'full backup' : 'incremental backup',
        sub {
            my ($backup) = @_;
            return $kind eq 'full' ? $backup->take_full : $backup->take_incremental;
        },
    );
}

sub api_validate {
    my ($self, $client, $json) = @_;
    my $name = $json->{backup};
    return $self->_job(
        $client, 'validate', 'validate ' . (defined $name && length $name ? $name : 'newest'),
        sub {
            my ($backup) = @_;
            return $backup->validate($name);
        },
    );
}

sub api_restore {
    my ($self, $client, $json) = @_;
    my $name    = $json->{backup};
    my $datadir = $json->{datadir};
    my $force   = $json->{force} ? 1 : 0;
    my $verify  = $json->{verify} ? 1 : 0;
    my $at      = $json->{at};

    if (!defined $datadir || $datadir !~ m{\A/|\A[A-Za-z]:[\\/]}) {
        return $self->respond_json($client, 400, { error => 'an absolute datadir is required' });
    }

    if (defined $at && length $at) {
        return $self->respond_json($client, 400, { error => 'at must be a unix timestamp' })
            unless $at =~ /\A\d+\z/;
        $at = int $at;
    } else {
        $at = undef;
    }

    my $preserve = exists $json->{preserve} ? ($json->{preserve} ? 1 : 0) : undef;
    my $restart  = exists $json->{restart} ? ($json->{restart} ? 1 : 0) : undef;
    my $label = defined $at
        ? 'restore to ' . strftime('%Y-%m-%d %H:%M', localtime($at))
        : 'restore into ' . $datadir;

    return $self->_job(
        $client, 'restore', $label,
        sub {
            my ($backup) = @_;
            my %args = (backup => $name, datadir => $datadir, verify => $verify);
            $args{at} = $at if defined $at;
            $args{preserve} = $preserve if defined $preserve;
            $args{restart} = $restart if defined $restart;
            return $backup->restore(%args);
        },
        force => $force,
    );
}

# Every backup with its distance from a moment, plus which one a restore would use.
sub api_pitr {
    my ($self, $client, $json) = @_;
    my $at = $json->{at};
    return $self->respond_json($client, 400, { error => 'at must be a unix timestamp' })
        unless defined $at && $at =~ /\A\d+\z/;
    $at = int $at;

    my $backup = XBM::Backup->new(
        config => $self->config,
        log    => $self->log,
        run    => XBM::Run->new(log => $self->log),
    );

    my @rows;
    for my $entry (@{ $backup->entries }) {
        my $time = $backup->entry_time($entry);
        next unless defined $time;
        my $delta = $time - $at;
        push @rows, {
            name        => $entry->{name},
            type        => $entry->{type},
            time        => $time,
            to_lsn      => $entry->{checkpoints}{to_lsn},
            delta       => $delta,
            delta_human => $backup->describe_delta($delta),
        };
    }

    return $self->respond_json($client, 404, { error => 'no backups to choose from' })
        unless @rows;

    @rows = sort { $a->{time} <=> $b->{time} } @rows;

    my ($chosen, $delta) = $backup->nearest_to($at);

    return $self->respond_json($client, 200, {
        at                 => $at,
        nearest            => $chosen ? $chosen->{name} : undef,
        nearest_delta      => $delta,
        nearest_delta_human => $backup->describe_delta($delta),
        backups            => \@rows,
    });
}

# Which backup would a restore at this moment pick?
sub api_nearest {
    my ($self, $client, $json) = @_;
    my $at = $json->{at};
    return $self->respond_json($client, 400, { error => 'at must be a unix timestamp' })
        unless defined $at && $at =~ /\A\d+\z/;

    my $backup = XBM::Backup->new(
        config => $self->config,
        log    => $self->log,
        run    => XBM::Run->new(log => $self->log),
    );
    my ($chosen, $delta) = $backup->nearest_to($at);
    return $self->respond_json($client, 404, { error => 'no backups to choose from' })
        unless $chosen;

    return $self->respond_json($client, 200, {
        backup      => $chosen->{name},
        type        => $chosen->{type},
        time        => $backup->entry_time($chosen),
        to_lsn      => $chosen->{checkpoints}{to_lsn},
        delta       => $delta,
        delta_human => $backup->describe_delta($delta),
    });
}

sub api_prune {
    my ($self, $client, $json) = @_;
    my $apply = $json->{apply} ? 1 : 0;
    my $keep  = $json->{keep};
    if (defined $keep && $keep !~ /\A\d+\z/) {
        return $self->respond_json($client, 400, { error => 'keep must be a whole number' });
    }
    return $self->_job(
        $client, 'prune', $apply ? 'prune backups' : 'check retention',
        sub {
            my ($backup) = @_;
            return $backup->prune(keep => $keep);
        },
        yes => $apply,
    );
}

sub api_cancel {
    my ($self, $client, $json) = @_;
    my ($ok, $error) = $self->jobs->cancel;
    return $self->respond_json($client, $ok ? 200 : 409, $ok ? { ok => 1 } : { error => $error });
}

sub api_config {
    my ($self, $client, $json) = @_;
    my $current = $self->config;
    my %raw = %$current;
    delete $raw{_path};
    delete $raw{password_env};   # obsolete: the password itself is stored encrypted

    for my $key (qw(backup_root datadir defaults_file user log_file
                    xtrabackup_bin compress stage_root state_dir datadir_owner)) {
        next unless exists $json->{$key};
        $raw{$key} = $json->{$key};
    }

    $raw{parallel} = $json->{parallel} if exists $json->{parallel};

    if (exists $json->{extra_args}) {
        my $value = $json->{extra_args};
        $raw{extra_args} = ref $value eq 'ARRAY'
            ? [ grep { defined && length } @$value ]
            : [ grep { length } split /\s*,\s*/, ($value // '') ];
    }

    if (exists $json->{mysql_restart_command}) {
        my $value = $json->{mysql_restart_command};
        $raw{mysql_restart_command} = ref $value eq 'ARRAY'
            ? [ grep { defined && length } @$value ]
            : [ grep { length } split /\s*,\s*/, ($value // '') ];
    }

    if (exists $json->{retention} && ref $json->{retention} eq 'HASH') {
        $raw{retention} = { %{ $raw{retention} || {} }, %{ $json->{retention} } };
    }

    if (defined $json->{password} && length $json->{password}) {
        require XBM::Crypto;
        my $key = (defined $json->{password_key_file} && length $json->{password_key_file})
            ? $json->{password_key_file}
            : $current->password_key_file;
        my $encrypted = eval { XBM::Crypto::encrypt($json->{password}, $key) };
        if (!defined $encrypted || !length $encrypted) {
            my $error = $@ || 'could not encrypt the password';
            $error =~ s/\s+\z//;
            return $self->respond_json($client, 422, { error => $error });
        }
        $raw{password_enc} = $encrypted;
        $raw{password_key_file} = $key;
    }

    delete $raw{password_enc} if $json->{clear_password};

    if (exists $json->{restore_backup}) {
        $raw{restore_backup} = $json->{restore_backup} ? 1 : 0;
    }

    if (exists $json->{schedule} && ref $json->{schedule} eq 'HASH') {
        my $incoming = $json->{schedule};
        my %schedule = (enabled => $incoming->{enabled} ? 1 : 0);
        for my $key (qw(inc_every_minutes full_every_days)) {
            next unless defined $incoming->{$key} && length $incoming->{$key};
            $schedule{$key} = $incoming->{$key};
        }
        $raw{schedule} = \%schedule;
    }

    my $new = eval { XBM::Config->new(\%raw, $current->path) };
    if (!$new) {
        my $error = $@ || 'invalid configuration';
        $error =~ s/\s+\z//;
        return $self->respond_json($client, 422, { error => $error });
    }

    my $saved = eval { $new->save; 1 };
    if (!$saved) {
        my $error = $@ || 'could not save the configuration';
        $error =~ s/\s+\z//;
        return $self->respond_json($client, 500, { error => $error });
    }

    $self->{config} = $new;
    $self->{xtrabackup_version} = undef;    # the binary or its path may have changed
    $self->{log}->info('configuration saved from the UI');
    return $self->respond_json($client, 200, { ok => 1, config => $self->state->{config} });
}

# ------------------------------------------------------------------- state ---

sub state {
    my $self   = shift;
    my $config = $self->config;
    my $logger = $self->log;

    my $backup = XBM::Backup->new(
        config => $config,
        log    => $logger,
        run    => XBM::Run->new(log => $logger),
    );

    my $entries = eval { $backup->entries } || [];
    my @backups;
    for my $entry (@$entries) {
        my $meta = $entry->{meta} || {};
        push @backups, {
            name       => $entry->{name},
            type       => $entry->{type},
            size       => $meta->{bytes} || 0,
            size_human => XBM::Backup::human_size($meta->{bytes} || 0),
            status     => $meta->{status} || 'unknown',
            to_lsn     => $entry->{checkpoints}{to_lsn},
            from_lsn   => $entry->{checkpoints}{from_lsn},
            prepared   => $meta->{prepared} ? 1 : 0,
            started    => $meta->{started},
            seconds    => $meta->{seconds},
            basedir    => $meta->{basedir},
            time       => $backup->entry_time($entry),
        };
    }

    my $settings = $config->schedule;
    my $sched    = $self->schedule;
    my $now      = time;

    my @history = @{ $self->jobs->history };
    @history = @history[ -8 .. -1 ] if @history > 8;

    return {
        version     => $self->{version},
        config_path => $config->path,
        now         => $now,
        password_set      => $config->password_set ? 1 : 0,
        password_key_file => $config->password_key_file,
        password_source   => $config->password_set ? 'stored'
            : ($ENV{MYSQL_PWD} ? 'env' : 'none'),
        xtrabackup  => $self->xtrabackup_version,
        config      => {
            backup_root    => $config->backup_root,
            datadir        => $config->datadir,
            defaults_file  => $config->defaults_file,
            socket         => $config->socket,
            user           => $config->user,
            log_file       => $config->log_file,
            xtrabackup_bin => $config->xtrabackup_bin,
            parallel       => $config->parallel,
            compress       => $config->compress,
            extra_args     => [ $config->extra_args ],
            retention      => {
                full_backups => $config->retention->{full_backups},
                max_age_days => $config->retention->{max_age_days},
            },
            schedule       => $settings,
            stage_root     => $config->stage_root,
            state_dir      => $config->state_dir,
            restore_backup => $config->restore_backup,
            datadir_owner  => $config->datadir_owner,
            mysql_restart_command => [ $config->mysql_restart_command ],
            ui             => $config->ui,
        },
        backups => \@backups,
        job     => $self->jobs->current,
        history => \@history,
        schedule => {
            %$settings,
            last_full    => $sched->data->{last_full},
            last_inc     => $sched->data->{last_inc},
            failed_at    => $sched->data->{failed_at},
            full_required => $sched->full_required,
            next_inc_at  => $sched->next_inc_at($settings),
            next_full_at => $sched->next_full_at($settings),
        },
    };
}

sub xtrabackup_version {
    my $self = shift;
    return $self->{xtrabackup_version} if defined $self->{xtrabackup_version};

    my $bin = $self->config->xtrabackup_bin;
    my $run = XBM::Run->new(log => $self->log);
    my ($out, $rc) = $run->capture($bin, '--version');

    my $text = join ' ', grep { defined } @{ $out || [] };
    $text =~ s/\s+/ /g;
    $text =~ s/\A\s+//;
    $text =~ s/\s+\z//;

    # xtrabackup prints a note line and then "xtrabackup version 8.0.35-31 based
    # on MySQL server 8.0.35 ..." -- that line is the version, not the whole output.
    my $version;
    if ($text =~ /(xtrabackup version \S+(?: based on MySQL server \S+)?)/) {
        $version = $1;
    } elsif ($rc == 0 && length $text) {
        $version = substr($text, 0, 120);
    } else {
        $version = "$bin: not runnable";
    }
    return $self->{xtrabackup_version} = $version;
}

# --------------------------------------------------------------- scheduler ---

sub tick {
    my $self = shift;
    my $now  = time;
    return 1 if $now - $self->{last_tick} < 1;
    $self->{last_tick} = $now;

    my $jobs   = $self->jobs;
    my $before = $jobs->current;

    if ($before) {
        my $still = $jobs->poll;
        return 1 if $still;
        my $history = $jobs->history;
        my $finished = $history->[-1];
        if ($finished && $finished->{kind} =~ /\A(full|inc)\z/) {
            if ($finished->{status} eq 'ok') {
                $self->schedule->mark($finished->{kind});
            } else {
                $self->schedule->mark_failed;
                $self->log->warn("scheduled backup failed; will retry in 5 minutes");
            }
        }
        return 1;
    }

    return 1 unless $self->{schedule_enabled};
    $jobs->poll;

    my $settings = $self->config->schedule;
    my $due = $self->schedule->due($settings);
    return 1 unless $due;

    $self->log->info("scheduler starting $due backup");
    my $config = $self->config;
    my ($id, $error) = $jobs->start(
        kind  => $due,
        label => "scheduled $due backup",
        code  => sub {
            my $log = XBM::Log->new(file => $config->log_file);
            my $run = XBM::Run->new(log => $log);
            my $backup = XBM::Backup->new(config => $config, log => $log, run => $run);
            return $due eq 'full' ? $backup->take_full : $backup->take_incremental;
        },
    );
    $self->log->error("scheduler could not start $due: $error") unless $id;
    $self->schedule->mark($due) if $id;
    return 1;
}

1;
