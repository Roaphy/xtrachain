use strict;
use warnings;
use FindBin ();
use File::Spec ();
use IO::Socket::INET;
use JSON::PP ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace write_config new_backup slurp);

# The UI talks to this API and nothing else, so start the real server and use it.
my $ws   = workspace();
my $conf = write_config($ws);
my $cli  = File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xtrachain');

# One backup, so the point-in-time endpoint has something to answer with.
my $backup = new_backup($ws);
is($backup->take_full, 0, 'a full backup exists for the API to report');
my $name = $backup->entries->[0]{name};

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
    my ($method, $path, $body, $with_header) = @_;
    my $sock = IO::Socket::INET->new(
        PeerAddr => '127.0.0.1', PeerPort => $port, Proto => 'tcp', Timeout => 10);
    return (0, '') unless $sock;

    my $request = "$method $path HTTP/1.1\r\nHost: 127.0.0.1:$port\r\nConnection: close\r\n";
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
    my (undef, $payload) = split /\r\n\r\n/, $raw, 2;
    return ($status || 0, defined $payload ? $payload : '');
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

# ------------------------------------------------------------- GET -------

my ($status, $body) = request('GET', '/api/state');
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
ok(exists $state->{schedule}{next_inc_at}, 'and the schedule countdown');
ok(!$state->{password_set}, 'no password is stored');

($status, $body) = request('GET', '/');
is($status, 200, 'GET / serves the UI');
like($body, qr/xtrachain/, 'and the page mentions the tool');

($status) = request('GET', '/nope');
is($status, 404, 'an unknown path is a 404');

# ------------------------------------------------- POST and its guard ----

($status) = request('POST', '/api/pitr', JSON::PP->new->encode({ at => time }), 0);
is($status, 403, 'a POST without X-Requested-With is refused');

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

($status) = request('POST', '/api/config', JSON::PP->new->encode({ parallel => 'x' }), 1);
is($status, 422, 'an invalid config change is rejected without saving');

($status) = request('POST', '/api/config', '{}', 1);
is($status, 200, 'an empty config change is accepted');

stop_server();
done_testing();
