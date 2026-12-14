use strict;
use warnings;
use FindBin ();
use File::Spec ();
use IO::Socket::INET;
use JSON::PP ();
use MIME::Base64 ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace write_config new_backup slurp tick);

# The UI talks to this API and nothing else, so start the real server and use it.
my $ws  = workspace();
my $cli = File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xtrachain');

# One backup, so the point-in-time endpoint has something to answer with.
my $backup = new_backup($ws);
is($backup->take_full, 0, 'a full backup exists for the API to report');
my $name = $backup->entries->[0]{name};

# A known login, written after the backup above (which rewrites the config).
my $token = 'test-token-0123456789abcdef';
my $conf  = write_config($ws,
    ui => { bind => '127.0.0.1', port => 8765, auth_token => $token });
my $auth = 'Basic ' . MIME::Base64::encode_base64("admin:$token", '');

my $probe = IO::Socket::INET->new(
    LocalAddr => '127.0.0.1', LocalPort => 0, Proto => 'tcp',
    Listen => 1, ReuseAddr => 1,
);
plan skip_all => 'cannot bind a loopback port to test the API' unless $probe;
my $port = $probe->sockport;
close $probe;

my $pid = fork();
plan skip_all => "cannot fork: $!" unless defined $pid;

if (!$pid) {
    open STDOUT, '>', File::Spec->catfile($ws, 'gui.out');
    open STDERR, '>&', STDOUT;
    exec($^X, $cli, 'gui', '-c', $conf, '-p', $port, '--no-schedule');
    exit 127;
}

my $stopped = 0;
sub stop_server {
    return if $stopped || !$pid;
    $stopped = 1;
    kill 'TERM', $pid;
    my $deadline = time + 10;
    while (time < $deadline) {
        last if waitpid($pid, 1) != 0;
        select(undef, undef, undef, 0.05);
    }
    kill 'KILL', $pid;
    waitpid($pid, 1);
}
END { stop_server(); }

sub request {
    my ($method, $path, $body, $with_header, $auth_header) = @_;
    my $sock = IO::Socket::INET->new(
        PeerAddr => '127.0.0.1', PeerPort => $port, Proto => 'tcp', Timeout => 10);
    return (0, '') unless $sock;

    my $request = "$method $path HTTP/1.1\r\nHost: 127.0.0.1:$port\r\nConnection: close\r\n";
    my $use_auth = defined $auth_header ? $auth_header : $auth;
    $request .= "Authorization: $use_auth\r\n" if length $use_auth;
    $request .= "X-Requested-With: xtrachain\r\n" if $with_header;
    if (defined $body) {
        $request .= "Content-Type: application/json\r\n";
        $request .= 'Content-Length: ' . length($body) . "\r\n";
    }
    $request .= "\r\n";
    $request .= $body if defined $body;
    print {$sock} $request;

    my $raw = do { local $/; <$sock> };
    close $sock;
    $raw = '' unless defined $raw;

    my ($status) = $raw =~ m{\AHTTP/1\.1 (\d{3})};
    my ($head)    = $raw =~ /\A(.*?)\r\n\r\n/s;
    my (undef, $payload) = split /\r\n\r\n/, $raw, 2;
    return ($status || 0, defined $payload ? $payload : '', $head || '');
}

# Wait for the server to answer, giving it up to ten seconds.
my $up = 0;
for (1 .. 100) {
    my ($status) = request('GET', '/api/state');
    if ($status) { $up = 1; last }
    select(undef, undef, undef, 0.1);
}
if (!$up) {
    diag 'server log: ' . slurp(File::Spec->catfile($ws, 'gui.out'));
    stop_server();
    plan skip_all => 'the UI server did not start';
}

# The shared secret is hashed when the config loads, so the file holds no
# plaintext token even though the fixture writes one.
my $stored = slurp($conf);
unlike($stored, qr/"auth_token"\s*:/, 'the shared secret is not stored in clear text');
like($stored, qr/"auth_token_hash"\s*:/, 'it is stored as a SHA-256 hash');

# A process monitor names a script 'perl'; the listener should carry the command.
SKIP: {
    skip 'no /proc on this host', 1 unless -r "/proc/$pid/comm";
    open my $comm, '<', "/proc/$pid/comm" or skip 'cannot read the comm', 1;
    my $name = <$comm>;
    close $comm;
    $name = '' unless defined $name;
    chomp $name;
    is($name, 'xtrachain', 'the listener is named xtrachain, not perl');
}

# Raw request with a chosen Host, so the Host check is exercised over the wire.
sub request_host {
    my ($host, $path) = @_;
    my $sock = IO::Socket::INET->new(
        PeerAddr => '127.0.0.1', PeerPort => $port, Proto => 'tcp', Timeout => 10);
    return 0 unless $sock;
    print {$sock} "GET $path HTTP/1.1\r\nHost: $host\r\nAuthorization: $auth\r\n"
        . "Connection: close\r\n\r\n";
    my $raw = do { local $/; <$sock> };
    close $sock;
    my ($status) = ($raw || '') =~ m{\AHTTP/1\.1 (\d{3})};
    return $status || 0;
}

is(request_host("192.168.1.30:$port", '/'), 400,
    'a LAN Host is refused while the UI is bound to loopback');
is(request_host("evil.example:$port", '/'), 400,
    'a foreign Host name is refused');

# ------------------------------------------------------------ login ------

my ($status, $body) = request('GET', '/api/state', undef, 0, '');
is($status, 401, 'the API refuses a request without a login');
like($body, qr/login required/, 'and says what is missing');

($status) = request('GET', '/', undef, 0, '');
is($status, 401, 'the page itself needs the login too');

($status) = request('POST', '/api/cancel', '{}', 1, '');
is($status, 401, 'a state-changing call without a login is refused first');

my $wrong = 'Basic ' . MIME::Base64::encode_base64("admin:not-the-token", '');
($status) = request('GET', '/api/state', undef, 0, $wrong);
is($status, 401, 'a wrong password is refused');

($status) = request('GET', '/api/state', undef, 0,
    'Basic ' . MIME::Base64::encode_base64('nobody:' . $token, ''));
is($status, 401, 'a wrong user is refused');

# ------------------------------------------------------------- GET -------

($status, $body) = request('GET', '/api/state');
is($status, 200, 'GET /api/state answers 200');

my $state = JSON::PP->new->utf8->decode($body);
ok(ref $state eq 'HASH', 'it returns a JSON object');
like($state->{xtrabackup}, qr/8\.0\.35/, 'the version is read from stderr as well as stdout')
    or diag "xtrabackup = " . ($state->{xtrabackup} // 'undef');
unlike($state->{xtrabackup}, qr/not (found|runnable)/, 'the binary is not reported as missing');

ok(exists $state->{config}{socket}, 'the state exposes the socket setting');
is($state->{config}{backup_root}, File::Spec->catdir($ws, 'backups'), 'and the backup root');
is(scalar @{ $state->{backups} }, 1, 'it lists the one backup');
is($state->{backups}[0]{name}, $name, 'with its name');
is($state->{backups}[0]{status}, 'ok', 'and its status');
is($state->{backups}[0]{compress}, 'none', 'the row says the backup is not compressed');
is($state->{backups}[0]{encrypt}, 'none', 'and not encrypted');
unlike($body, qr/\Q$token\E/, 'the state never hands back the login token');
ok(exists $state->{schedule}{next_inc_at}, 'and the schedule countdown');
ok(!$state->{password_set}, 'no password is stored');
ok(!exists $state->{config_path}, 'the state does not name the config file');
unlike($state->{password_key_file} || '', qr{[/\\]},
    'and gives the key file as a name, not a path');
ok($state->{needs_mysql_password}, 'so the API asks for the MySQL password first');

($status, $body) = request('GET', '/');
is($status, 200, 'GET / serves the UI');
like($body, qr/xtrachain/, 'and the page mentions the tool');
my ($script_status, $script) = request('GET', '/assets/index.js');
is($script_status, 200, 'the page script is served');
like($script, qr/'Name', 'Type', 'Stored'/, 'the backups table has a column for how a backup was written');
like($script, qr/className = 'tag zip'/, 'and a tag for a compressed row');
like($script, qr/className = 'tag enc'/, 'and one for an encrypted row');
like($script, qr/server not reachable/, 'the poller retries a bad answer instead of dying on it');
like($script, qr/window.location = '\/login'/, 'and returns to the login when the session ends');

($status) = request('GET', '/nope');
is($status, 404, 'an unknown path is a 404');

# ------------------------------------------------- POST and its guard ----

($status) = request('POST', '/api/pitr', JSON::PP->new->encode({ at => time }), 0);
is($status, 403, 'a POST without X-Requested-With is refused');

($status, $body) = request('POST', '/api/validate',
    JSON::PP->new->encode({ backup => '../../../etc/passwd' }), 1);
is($status, 400, 'a backup name with a path is refused');
like($body, qr/backup must name one backup/, 'and says what is wrong');

my ($pitr_status, $pitr_body) =
    request('POST', '/api/pitr', JSON::PP->new->encode({ at => time }), 1);
is($pitr_status, 200, 'a POST with the header goes through');

my $pitr = JSON::PP->new->utf8->decode($pitr_body);
is($pitr->{nearest}, $name, 'the point-in-time answer names the only backup');
ok(defined $pitr->{nearest_delta_human}, 'and its distance');
is(scalar @{ $pitr->{backups} }, 1, 'the payload carries the candidate list');

($status) = request('POST', '/api/pitr', JSON::PP->new->encode({ at => 'yesterday' }), 1);
is($status, 400, 'a non-numeric moment is rejected');

($status) = request('POST', '/api/backup', JSON::PP->new->encode({ type => 'sideways' }), 1);
is($status, 400, 'an unknown backup type is rejected');

# A first use has no MySQL password, and a job would only fail a second later
# with a connection error that says nothing about the cause.
($status, $body) = request('POST', '/api/backup',
    JSON::PP->new->encode({ type => 'full' }), 1);
is($status, 409, 'a backup is refused until the MySQL password is stored');
like($body, qr/MySQL password/, 'and the error names the setting to fill in');

($status) = request('POST', '/api/config', JSON::PP->new->encode({ parallel => 'x' }), 1);
is($status, 422, 'an invalid config change is rejected without saving');

($status) = request('POST', '/api/config', '{}', 1);
is($status, 200, 'an empty config change is accepted');

# The UI's compression and encryption settings travel through the same
# endpoint, and a value xtrabackup does not know is refused there too.
my $chain_key = File::Spec->catfile($ws, 'chain.key');
($status) = request('POST', '/api/config',
    JSON::PP->new->encode({ encrypt => 'AES256', compress => 'zstd',
        encrypt_key_file => $chain_key }), 1);
is($status, 200, 'encryption and compression are saved from the UI');

my (undef, $saved_body) = request('GET', '/api/state');
my $saved = JSON::PP->new->utf8->decode($saved_body)->{config};
is($saved->{encrypt}, 'AES256', 'the state reports the encryption algorithm');
is($saved->{compress}, 'zstd', 'and the compressor');
is($saved->{encrypt_key_file}, $chain_key, 'and the key file path');

($status) = request('POST', '/api/config', JSON::PP->new->encode({ encrypt => 'AES9' }), 1);
is($status, 422, 'an unknown encryption algorithm is refused');

($status) = request('POST', '/api/config',
    JSON::PP->new->encode({ encrypt => 'none', compress => 'none' }), 1);
is($status, 200, 'encryption is turned off again');

# ----------------------------------------------------- activity log ------

(undef, $body) = request('GET', '/api/state');
my $act_state = JSON::PP->new->utf8->decode($body);
ok(ref $act_state->{activity} eq 'ARRAY', 'the state carries an activity log');
my ($cfg_entry) = grep { ($_->{action} // '') eq 'config' } @{ $act_state->{activity} };
ok($cfg_entry, 'saving the configuration is recorded in the activity log');
is($cfg_entry->{user}, 'admin', 'with the user who did it') if $cfg_entry;

($status) = request('POST', '/api/activity/clear', '{}', 1);
is($status, 200, 'the activity log can be cleared');
(undef, $body) = request('GET', '/api/state');
is(scalar @{ JSON::PP->new->utf8->decode($body)->{activity} }, 0,
    'and nothing is left after the clear');

# ------------------------------------------------ job log download -------

# Storing the password is what unblocks the job buttons.
($status) = request('POST', '/api/config',
    JSON::PP->new->encode({ password => 'backup-pass-9' }), 1);
is($status, 200, 'the MySQL password is stored from the UI');

(undef, $saved_body) = request('GET', '/api/state');
my $unblocked = JSON::PP->new->utf8->decode($saved_body);
ok($unblocked->{password_set}, 'the state reports the stored password');
ok(!$unblocked->{needs_mysql_password}, 'and stops asking for it');

# Backup names are second-resolution: wait for the clock so the job cannot
# collide with the backup taken above.
tick();
($status, $body) = request('POST', '/api/backup', JSON::PP->new->encode({ type => 'full' }), 1);
is($status, 200, 'a full backup job starts from the API');

# Wait for the job to finish, so its log is complete.
my $job_done = 0;
for (1 .. 100) {
    my (undef, $state_body) = request('GET', '/api/state');
    my $now = eval { JSON::PP->new->utf8->decode($state_body) } || {};
    if (!$now->{job}) { $job_done = 1; last }
    select(undef, undef, undef, 0.1);
}
ok($job_done, 'the job finishes');

my ($dstatus, $dbody, $dhead) = request('GET', '/api/log/download');
is($dstatus, 200, 'GET /api/log/download returns the whole log');
like($dhead, qr/Content-Disposition: attachment; filename="[A-Za-z0-9._-]+\.log"/,
    'as an attachment named after the job');
like($dbody, qr/xtrabackup/, 'and the body is the job output');

($dstatus) = request('GET', '/api/log/download?id=no-such-job');
is($dstatus, 404, 'an unknown job id has no log to download');

# One job, one log: the backup is named after the job that made it, so a row in
# the table and the log in the panel carry the same name.
my $started = eval { JSON::PP->new->utf8->decode($body) } || {};
my (undef, $list_body) = request('GET', '/api/state');
my $listed = eval { JSON::PP->new->utf8->decode($list_body) } || {};
my ($made) = grep { $_->{name} eq ($started->{id} // '') } @{ $listed->{backups} || [] };
ok($made, 'the backup is named after the job that made it');
ok($made && $made->{log}, 'and the state marks its log as present');

my ($own_status, $own_body) = request('GET', '/api/log?id=' . ($started->{id} // ''));
is($own_status, 200, 'that job log is served by its id');
is($own_body, $dbody, 'and it is that job\'s log, not another one');
($own_status) = request('GET', '/api/log/download?id=' . ($started->{id} // ''));
is($own_status, 200, 'and it downloads as its own file');

# ------------------------------------------------------------- delete ----

($status) = request('POST', '/api/delete',
    JSON::PP->new->encode({ backup => '../etc' }), 1);
is($status, 400, 'a delete that is a path instead of a name is refused');

($status) = request('POST', '/api/delete',
    JSON::PP->new->encode({ backup => '20990101-000000-full' }), 1);
is($status, 404, 'deleting a backup that does not exist is a 404');

($status) = request('POST', '/api/delete',
    JSON::PP->new->encode({ backup => $name }), 1);
is($status, 200, 'deleting one backup starts a job');

my $removed = 0;
for (1 .. 100) {
    my (undef, $list_body) = request('GET', '/api/state');
    my $now = eval { JSON::PP->new->utf8->decode($list_body) } || {};
    my @still = grep { $_->{name} eq $name } @{ $now->{backups} || [] };
    if (!@still && !$now->{job}) { $removed = 1; last }
    select(undef, undef, undef, 0.1);
}
ok($removed, 'and the deleted backup leaves the list');

# ------------------------------------------- restore target is bounded ----

($status, $body) = request('POST', '/api/restore',
    JSON::PP->new->encode({ datadir => File::Spec->rootdir() . 'xtrachain-not-allowed' }), 1);
is($status, 400, 'a restore outside the allowed roots is refused');
like($body, qr/restore_roots/, 'and the error names the setting to change');

stop_server();
done_testing();
