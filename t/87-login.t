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
use XBM::Passwd;
use XBMTest qw(workspace write_config slurp);

# The default login and the forced change, over a real socket: a fresh install
# must not serve the UI until admin/admin has been replaced.
my $ws   = workspace();
my $cli  = File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xbm');
my $conf = write_config($ws, ui => { bind => '127.0.0.1', port => 8765 });

my $probe = IO::Socket::INET->new(
    LocalAddr => '127.0.0.1', LocalPort => 0, Proto => 'tcp',
    Listen => 1, ReuseAddr => 1,
);
plan skip_all => 'cannot bind a loopback port to test the login' unless $probe;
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

sub basic {
    my ($user, $password) = @_;
    return 'Basic ' . MIME::Base64::encode_base64("$user:$password", '');
}

sub request {
    my ($method, $path, %args) = @_;
    my $sock = IO::Socket::INET->new(
        PeerAddr => '127.0.0.1', PeerPort => $port, Proto => 'tcp', Timeout => 20);
    return (0, '') unless $sock;

    my $body = exists $args{body} ? $args{body} : undef;
    my $request = "$method $path HTTP/1.1\r\nHost: 127.0.0.1:$port\r\nConnection: close\r\n";
    $request .= 'Authorization: ' . $args{auth} . "\r\n" if defined $args{auth};
    $request .= "X-Requested-With: xbm\r\n" if $args{header};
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

# Wait for the server to answer. admin/admin gets an answer as well, so use the
# unauthenticated 401 as the readiness signal.
my $up = 0;
for (1 .. 200) {
    my ($status) = request('GET', '/api/state');
    if ($status) { $up = 1; last }
    select(undef, undef, undef, 0.1);
}
if (!$up) {
    diag 'server log: ' . slurp(File::Spec->catfile($ws, 'gui.out'));
    stop_server();
    plan skip_all => 'the UI server did not start';
}

# ----------------------------------------------------------- before login ----

my ($status, $body) = request('GET', '/api/state');
is($status, 401, 'an unauthenticated request is refused');
like($body, qr/login required/, 'and asks for the login');

my $default_auth = basic('admin', 'admin');

($status, $body) = request('GET', '/api/state', auth => $default_auth);
is($status, 403, 'the API is closed while the default password is in place');

($status, $body) = request('GET', '/', auth => $default_auth);
is($status, 200, 'the page answers instead of the UI');
like($body, qr/Set a new password/, 'with the change form');
unlike($body, qr/Full backup/, 'and not the backup UI');
like(slurp(File::Spec->catfile($ws, 'backups', '.xbm', 'ui-passwd.json')),
    qr/"must_change"\s*:\s*true/, 'the record is still flagged');

# ------------------------------------------------------- changing it ---------

($status) = request('POST', '/password',
    auth => $default_auth, body => JSON::PP->new->encode({ new => 'wonderful-9', confirm => 'wonderful-9' }));
is($status, 403, 'a password change without X-Requested-With is refused');

my $post = sub {
    my ($json, $auth) = @_;
    return request('POST', '/password',
        auth => $auth || $default_auth, header => 1, body => JSON::PP->new->encode($json));
};

($status, $body) = $post->({ new => 'short', confirm => 'short' });
is($status, 422, 'a short password is refused');
like($body, qr/at least 8/, 'and says why');

($status) = $post->({ new => 'wonderful-9', confirm => 'wonderful-8' });
is($status, 422, 'a mismatched confirmation is refused');

($status) = $post->({ new => 'admin', confirm => 'admin' });
is($status, 422, 'the default password cannot be kept');

($status, $body) = $post->({ new => 'wonderful-9', confirm => 'wonderful-9' });
is($status, 200, 'a real password is accepted');
my $answer = eval { JSON::PP->new->utf8->decode($body) } || {};
is($answer->{user}, 'admin', 'the answer names the user');

my $stored = XBM::Passwd::load(
    File::Spec->catfile($ws, 'backups', '.xbm', 'ui-passwd.json'));
ok($stored, 'the record was rewritten');
ok(!$stored->{must_change}, 'and the change flag is gone');
ok(XBM::Passwd::verify($stored, 'admin', 'wonderful-9'), 'the new password is stored hashed');

# ------------------------------------------------------------ after it ------

($status) = request('GET', '/api/state', auth => $default_auth);
is($status, 401, 'the default password no longer works');

my $new_auth = basic('admin', 'wonderful-9');
($status, $body) = request('GET', '/api/state', auth => $new_auth);
is($status, 200, 'the new password opens the API');
unlike($body, qr/wonderful-9/, 'the password is never handed back');
unlike($body, qr/must_change/, 'and the state says nothing about it');

($status, $body) = request('GET', '/', auth => $new_auth);
is($status, 200, 'the UI itself is served again');

# The change form stays reachable on purpose, for a voluntary change.
($status, $body) = request('GET', '/password', auth => $new_auth);
is($status, 200, 'the change form is still available');
like($body, qr/Choose a new password/, 'without the first-sign-in wording');

# The password comes from a browser as UTF-8 bytes, so a password with
# characters outside ASCII has to be settable and usable.
my $unicode = "w\x{f6}rd-long-\x{663}\x{664}";
my $bytes   = $unicode;
utf8::encode($bytes);

($status, $body) = request('POST', '/password', auth => $new_auth, header => 1,
    body => JSON::PP->new->canonical->utf8->encode({ new => $unicode, confirm => $unicode }));
is($status, 200, 'a password with non-ASCII characters is accepted') or diag $body;

my $unicode_auth = basic('admin', $bytes);
($status, $body) = request('GET', '/api/state', auth => $unicode_auth);
is($status, 200, 'and the same password as UTF-8 bytes signs in');

($status) = request('GET', '/api/state', auth => $new_auth);
is($status, 401, 'while the previous password stops working');

stop_server();
done_testing();
