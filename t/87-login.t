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
use Xtrachain::Passwd;
use XtrachainTest qw(workspace write_config slurp read_json);

# The whole sign-in flow over a real socket: the form, the session cookie it
# sets, the forced password change, and the session surviving that change.
my $ws   = workspace();
my $cli  = File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xtrachain');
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

# Returns (status, body, headers hash, raw header block).
sub request {
    my ($method, $path, %args) = @_;
    my $sock = IO::Socket::INET->new(
        PeerAddr => '127.0.0.1', PeerPort => $port, Proto => 'tcp', Timeout => 20);
    return (0, '', {}, '') unless $sock;

    my $body = exists $args{body} ? $args{body} : undef;
    my $request = "$method $path HTTP/1.1\r\nHost: 127.0.0.1:$port\r\nConnection: close\r\n";
    $request .= 'Accept: ' . $args{accept} . "\r\n" if defined $args{accept};
    $request .= 'Authorization: ' . $args{auth} . "\r\n" if defined $args{auth};
    $request .= 'Cookie: ' . $args{cookie} . "\r\n" if defined $args{cookie};
    $request .= "X-Requested-With: xtrachain\r\n" if $args{header};
    for my $name (sort keys %{ $args{headers} || {} }) {
        $request .= "$name: $args{headers}{$name}\r\n";
    }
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
    my ($head, $payload) = split /\r\n\r\n/, $raw, 2;
    $head    = '' unless defined $head;
    $payload = '' unless defined $payload;

    my %headers;
    for my $line (split /\r\n/, $head) {
        my ($name, $value) = $line =~ /\A([^:]+):\s*(.*)\z/ or next;
        $headers{ lc $name } = $value;
    }
    return ($status || 0, $payload, \%headers, $head);
}

# Wait for the server to answer, giving it up to twenty seconds.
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

my $html = 'text/html,application/xhtml+xml';

# ------------------------------------------------------- without a session ---

my ($status, $body) = request('GET', '/api/state');
is($status, 401, 'the API refuses a request without a session');
like($body, qr/login required/, 'and says what is missing');

my (undef, undef, $headers) = request('GET', '/api/state');
ok(!exists $headers->{'www-authenticate'},
    'no WWW-Authenticate, so the browser shows no dialog over the UI');

($status, undef, $headers) = request('GET', '/', accept => $html);
is($status, 302, 'a page without a session redirects');
is($headers->{location}, '/login', 'to the login form');

($status) = request('GET', '/assets/index.js');
is($status, 401, 'the panel script needs a session');
($status) = request('GET', '/assets/login.js');
is($status, 200, 'the sign-in script does not');

($status, $body, $headers) = request('GET', '/login');
is($status, 200, 'the form itself is served');
like($body, qr/\QSign in\E/, 'and it is the sign-in page');
like($headers->{'content-security-policy'}, qr{script-src 'self'},
    'the CSP allows only same-origin scripts');
like($headers->{'permissions-policy'}, qr/camera=\(\)/,
    'and a Permissions-Policy header');
unlike($headers->{'content-security-policy'}, qr/unsafe-inline/,
    'and no inline code');

# The page fetches its CSS and JS from /assets, before any sign-in.
($status, $body, $headers) = request('GET', '/assets/login.css');
is($status, 200, 'the login stylesheet is served without a session');
like($headers->{'content-type'}, qr{text/css}, 'as CSS');
($status) = request('GET', '/assets/nope.js');
is($status, 401, 'an unknown asset is refused without a session');

# --------------------------------------------------------------- the form ---

my $post = sub {
    my ($path, $json, %args) = @_;
    return request('POST', $path, %args,
        body => JSON::PP->new->utf8->encode($json));
};

($status) = request('POST', '/login',
    body => JSON::PP->new->encode({ user => 'admin', password => 'admin' }));
is($status, 403, 'a login post without X-Requested-With is refused');

($status, $body) = $post->('/login', { user => 'admin', password => 'nope' }, header => 1);
is($status, 401, 'a wrong password is refused');
like($body, qr/wrong user or password/, 'with a message the form can show');

($status) = $post->('/login', { user => 'nobody', password => 'admin' }, header => 1);
is($status, 401, 'a wrong user is refused');

($status, $body, $headers) = $post->('/login',
    { user => 'admin', password => 'admin' }, header => 1);
is($status, 200, 'the default login works');
my $answer = eval { JSON::PP->new->utf8->decode($body) } || {};
is($answer->{redirect}, '/password', 'and leads to the change form first');
my ($cookie) = ($headers->{'set-cookie'} || '') =~ /\A(xtrachain_session=[^;]+)/;
ok($cookie, 'the answer sets a session cookie');
like($headers->{'set-cookie'}, qr/HttpOnly/, 'which the page script cannot read');

# --------------------------------------------------- the forced change ------

($status) = request('GET', '/api/state', cookie => $cookie);
is($status, 403, 'the API is closed while the default password stands');

($status, undef, $headers) = request('GET', '/', cookie => $cookie, accept => $html);
is($status, 302, 'the UI redirects');
is($headers->{location}, '/password', 'to the change form');

($status, $body) = request('GET', '/password', cookie => $cookie);
is($status, 200, 'the change form is served');
like($body, qr/\QSet a new password\E/, 'with its heading');
like($body, qr/data-mode="first"/, 'and the first-sign-in mode');

($status, $body) = $post->('/password', { new => 'short', confirm => 'short' },
    cookie => $cookie, header => 1);
is($status, 422, 'a short password is refused');
like($body, qr/at least 12/, 'and says why');

($status) = $post->('/password', { new => 'Wonderful-9x', confirm => 'wonderful-8' },
    cookie => $cookie, header => 1);
is($status, 422, 'a mismatched confirmation is refused');

($status) = $post->('/password', { new => 'admin', confirm => 'admin' },
    cookie => $cookie, header => 1);
is($status, 422, 'the default password cannot be kept');

($status, $body) = $post->('/password',
    { new => 'Wonderful-9x', confirm => 'Wonderful-9x' }, cookie => $cookie, header => 1);
is($status, 200, 'a real password is accepted');
$answer = eval { JSON::PP->new->utf8->decode($body) } || {};
is($answer->{redirect}, '/', 'and sends the page back to the UI');

# ------------------------------------------------------ after the change ----

# The session is what matters: the change must not throw the page out and back
# into a credential dialog.
($status) = request('GET', '/api/state', cookie => $cookie);
is($status, 200, 'the same session opens the API straight after the change');

($status, $body) = request('GET', '/', cookie => $cookie, accept => $html);
is($status, 200, 'and the UI is served');
like($body, qr/xtrachain/, 'as the real page');
unlike($body, qr/Wonderful-9x/, 'which never carries the password');

($status, $body) = request('GET', '/api/state', auth => basic('admin', 'admin'));
is($status, 401, 'the default password no longer works over basic auth');

($status) = request('GET', '/api/state', auth => basic('admin', 'Wonderful-9x'));
is($status, 200, 'the new password does, for scripts that use -u');

# ----------------------------------------- changing the configuration ----

# backup_root decides where the state directory lives, and the UI password is
# kept there. Saving a new root used to leave the record behind, so the next
# request read no password file, created admin/admin and answered "password
# change required" -- which the page showed as an invalid JSON error.
my $second_root = File::Spec->catdir($ws, 'backups2');
mkdir $second_root;

($status, $body) = $post->('/api/config', { backup_root => $second_root },
    cookie => $cookie, header => 1);
is($status, 200, 'the configuration saves after the password change') or diag $body;

($status) = request('GET', '/api/state', cookie => $cookie);
is($status, 200, 'the same session still opens the API afterwards');

my $moved = File::Spec->catfile($second_root, '.xtrachain', 'ui-passwd.json');
ok(-f $moved, 'the UI password moved with the state directory');
ok(!-f File::Spec->catfile($ws, 'backups', '.xtrachain', 'ui-passwd.json'),
    'and the old record is gone');

($status) = request('GET', '/api/state', auth => basic('admin', 'Wonderful-9x'));
is($status, 200, 'the chosen password still signs a script in');

($status) = request('GET', '/api/state', auth => basic('admin', 'admin'));
is($status, 401, 'and the default password did not come back');

my $saved_config = read_json($conf);
is($saved_config->{backup_root}, $second_root, 'the config carries the new root');

# A password with characters outside ASCII, the way a browser sends it.
my $unicode = "W\x{f6}rd-long-\x{663}\x{664}9";
my $bytes   = $unicode;
utf8::encode($bytes);

($status, $body) = $post->('/password',
    { new => $unicode, confirm => $unicode }, cookie => $cookie, header => 1);
is($status, 200, 'a password with non-ASCII characters is accepted') or diag $body;

($status) = request('GET', '/api/state', cookie => $cookie);
is($status, 200, 'and the session still works afterwards');

($status) = request('GET', '/api/state', auth => basic('admin', $bytes));
is($status, 200, 'while that password as UTF-8 bytes signs a script in');

($status) = request('GET', '/api/state', auth => basic('admin', 'Wonderful-9x'));
is($status, 401, 'and the previous one is gone');

# ------------------------------------------------------------- signing out ---

($status) = request('GET', '/logout', cookie => $cookie);
is($status, 405, 'a GET does not sign out');

($status) = request('POST', '/logout', cookie => $cookie);
is($status, 403, 'and a POST without X-Requested-With is refused');

($status, undef, $headers) = request('POST', '/logout', cookie => $cookie, header => 1);
is($status, 302, 'signing out redirects');
is($headers->{location}, '/login', 'to the form');
like($headers->{'set-cookie'}, qr/Max-Age=0/, 'and clears the cookie');
unlike($headers->{'set-cookie'}, qr/Secure/, 'with no Secure flag on plain HTTP');

($status) = request('GET', '/api/state', cookie => $cookie);
is($status, 401, 'the old session is dead');

# A TLS proxy on this host is the one case where the cookie can carry Secure.
($status, undef, $headers) = request('POST', '/logout', header => 1,
    headers => { 'X-Forwarded-Proto' => 'https' });
like($headers->{'set-cookie'}, qr/Secure/,
    'a TLS proxy on this host gets a Secure cookie');

# A script signed in with basic auth has no session of its own: the change must
# hand it one, or it would have to sign in again for no reason.
($status, $body, $headers) = $post->('/password',
    { new => 'Script-chosen-9', confirm => 'Script-chosen-9' },
    auth => basic('admin', $bytes), header => 1);
is($status, 200, 'a change over basic auth is accepted');
my ($script_cookie) = ($headers->{'set-cookie'} || '') =~ /\A(xtrachain_session=[^;]+)/;
ok($script_cookie, 'and it returns a session cookie');

($status) = request('GET', '/api/state', cookie => $script_cookie);
is($status, 200, 'which opens the API straight away');

($status, $body) = $post->('/password', { new => 'admin1234567', confirm => 'admin1234567' },
    cookie => $script_cookie, header => 1);
is($status, 422, 'a long but simple password is refused');
like($body, qr/include upper case/, 'and says what is missing');

stop_server();
done_testing();
