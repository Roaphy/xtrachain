package Xtrachain::Server;

# A small HTTP server on core Perl only (IO::Socket::INET, IO::Select) that
# serves one HTML page and a JSON API, and ticks the backup scheduler once a
# second. Every long operation runs as a forked job, so requests stay fast.
use strict;
use warnings;
use IO::Select ();
use IO::Socket::INET ();
use JSON::PP ();
use MIME::Base64 ();
use Digest::SHA qw(sha256_hex);
use File::Basename ();
use File::Path ();
use File::Spec ();
use POSIX qw(strftime);

use Xtrachain::Backup;
use Xtrachain::Config;
use Xtrachain::Jobs;
use Xtrachain::Activity;
use Xtrachain::Log;
use Xtrachain::Passwd;
use Xtrachain::Run;
use Xtrachain::Schedule;

sub new {
    my ($class, %args) = @_;
    my $config = $args{config};
    my $state  = $config->state_dir;
    File::Path::make_path($state) unless -d $state;
    eval { chmod 0700, $state };    # schedule state, job logs and the UI token live here

    my $self = {
        config             => $config,
        log                => $args{log},
        assets             => $args{assets},
        version            => $args{version} || '0.3.2',
        bind               => $args{bind},
        port               => $args{port},
        schedule_enabled   => defined $args{schedule} ? ($args{schedule} ? 1 : 0) : 1,
        xtrabackup_version => undef,
        last_tick          => 0,
        sessions           => {},
    };
    $self->{jobs} = Xtrachain::Jobs->new(dir => $state, log => $self->{log});
    $self->{schedule} = Xtrachain::Schedule->new(
        file => File::Spec->catfile($state, 'schedule.json'),
    );
    $self->{activity} = Xtrachain::Activity->new(dir => $state);
    bless $self, $class;
    $self->{login_fails} = $self->_load_login_fails;
    $self->{login_save_warned} = 0;
    return $self;
}

sub config   { $_[0]{config} }
sub jobs     { $_[0]{jobs} }
sub schedule { $_[0]{schedule} }
sub log      { $_[0]{log} }

# ------------------------------------------------------------------- login ---

# The UI can replace a live datadir, so an unauthenticated port is a data-loss
# button. Every request (the page included) needs HTTP basic credentials: the
# browser shows its own prompt, so the page needs no login form.

sub passwd_file {
    my $self = shift;
    return Xtrachain::Passwd::path($self->config->state_dir);
}

# The record the login is checked against. ui.auth_token_hash, when the config
# sets one, is the older shared-secret login and needs no file; otherwise the record
# lives in the state directory, created as admin/admin on first use.
sub credentials {
    my $self = shift;
    my $ui   = $self->config->ui;
    return undef if defined $ui->{auth_token_hash} && length $ui->{auth_token_hash};

    my $file = $self->passwd_file;
    return undef unless defined $file && length $file;

    my $record = Xtrachain::Passwd::load($file);
    return $record if $record;

    # A record that is there but unreadable or corrupt must not be replaced:
    # that would quietly turn the login back into the default admin/admin. Say
    # so once, and refuse every login until it is fixed.
    if (-e $file) {
        if (!$self->{warned_passwd}) {
            $self->{warned_passwd} = 1;
            $self->log->warn("cannot read the UI password file $file; fix its owner"
                . ' and mode, or reset it with: xtrachain passwd');
        }
        return undef;
    }

    my $new = eval { Xtrachain::Passwd::ensure($file, $ui->{user}) };
    if (!$new) {
        my $error = $@ || 'cannot create the UI password file';
        $error =~ s/\s+\z//;
        $self->log->warn($error);
        return undef;
    }
    return $new;
}

# One hash check per distinct password, not one per request: a browser sends
# basic credentials on every poll and PBKDF2 is slow on purpose. The cache is
# dropped when the password file changes, so `xtrachain passwd` takes effect
# without a restart.
sub _auth_cache {
    my $self = shift;
    my $file = $self->passwd_file;
    my @stat = defined $file ? stat $file : ();
    my $stamp = @stat ? join(':', @stat[7, 9]) : 'none';
    if (!defined $self->{auth_stamp} || $self->{auth_stamp} ne $stamp) {
        $self->{auth_stamp} = $stamp;
        $self->{auth_cache} = {};
    }
    return $self->{auth_cache} ||= {};
}

sub _log_login {
    my $self = shift;
    my $ui   = $self->config->ui;

    unless ($ui->{auth}) {
        $self->log->warn('ui.auth is false: the UI has no login, so anything that '
            . 'can open it can restore over your data');
        return 1;
    }

    if (defined $ui->{auth_token_hash} && length $ui->{auth_token_hash}) {
        $self->log->info('the UI login is user ' . $ui->{user} . ', password ui.auth_token_hash');
        return 1;
    }

    my $record = $self->credentials;
    if (!$record) {
        $self->log->warn('the UI has no usable password, so nobody can sign in;'
            . ' set one with: xtrachain passwd');
        return 1;
    }

    if ($record->{must_change}) {
        $self->log->info('the UI login is user ' . $record->{user}
            . ' with the default password; it has to be changed at the first sign-in'
            . ' (or run: xtrachain passwd)');
    } else {
        $self->log->info('the UI login is user ' . $record->{user}
            . '; the password is hashed in ' . $self->passwd_file);
    }
    return 1;
}

# The login is a form posting JSON, not the browser's own dialog: a dialog keeps
# coming back with no message of its own (and cannot say which half was wrong),
# which turned every password change into a prompt loop. A successful post sets
# an HttpOnly session cookie; basic auth stays available for scripts.
my $SESSION_COOKIE = 'xtrachain_session';
# A session ends after half an hour with no requests (NCA Secure Coding
# Standard, A7-34); each request pushes the end back.
my $SESSION_TTL    = 30 * 60;

sub session_cookie_name { $SESSION_COOKIE }

sub _cookie {
    my ($self, $headers) = @_;
    my $raw = $headers->{cookie};
    return '' unless defined $raw && length $raw;
    for my $pair (split /;\s*/, $raw) {
        my ($name, $value) = split /=/, $pair, 2;
        next unless defined $name && defined $value;
        return $value if $name eq $SESSION_COOKIE;
    }
    return '';
}

sub _session_user {
    my ($self, $headers) = @_;
    my $token = $self->_cookie($headers);
    return undef unless length $token;
    my $session = $self->{sessions}{$token} or return undef;
    if ($session->{expires} < time) {
        delete $self->{sessions}{$token};
        return undef;
    }
    $session->{expires} = time + $SESSION_TTL;    # an active tab stays signed in
    return $session->{user};
}

sub _new_session {
    my ($self, $user) = @_;
    require Xtrachain::Crypto;
    my $token = Xtrachain::Crypto::random_token(32);
    my $now   = time;
    for my $key (keys %{ $self->{sessions} }) {
        delete $self->{sessions}{$key} if $self->{sessions}{$key}{expires} < $now;
    }
    $self->{sessions}{$token} = { user => $user, expires => $now + $SESSION_TTL };
    return $token;
}

sub session_header {
    my ($self, $token) = @_;
    return "Set-Cookie: $SESSION_COOKIE=$token; Path=/; HttpOnly; SameSite=Lax"
        . ($self->{secure} ? '; Secure' : '') . "\r\n";
}

sub clear_cookie {
    my $self = shift;
    return "Set-Cookie: $SESSION_COOKIE=; Path=/; HttpOnly; SameSite=Lax; Max-Age=0"
        . ($self->{secure} ? '; Secure' : '') . "\r\n";
}

# The panel speaks plain HTTP by itself. A TLS proxy in front of it is the one
# case where the cookie can carry Secure, and only the proxy on this host may
# say so: a client on the network must not be able to set the flag itself.
sub _secure_request {
    my ($self, $headers, $ip) = @_;
    my $proto = $headers->{'x-forwarded-proto'} || '';
    return 1 if $proto =~ /\Ahttps\b/i && ($ip eq '127.0.0.1' || $ip eq '::1');
    return 0;
}

sub api_logout {
    my ($self, $client, $headers) = @_;
    my $token = $self->_cookie($headers);
    delete $self->{sessions}{$token} if length $token;
    return $self->respond_redirect($client, '/login', $self->clear_cookie);
}

# The user a request speaks for, or undef. A session cookie wins; the Authorization
# header is still accepted so curl and the tests can skip the form.
sub _auth_user {
    my ($self, $headers, $ip) = @_;
    my $ui = $self->config->ui;
    return $ui->{user} unless $ui->{auth};

    my $session = $self->_session_user($headers);
    return $session if defined $session && length $session;

    my $header = $headers->{authorization};
    return undef unless defined $header && length $header;
    my ($blob) = $header =~ /\ABasic[ \t]+([A-Za-z0-9+\/=._-]+)[ \t]*\z/i
        or return undef;

    my $decoded = eval { MIME::Base64::decode_base64($blob) };
    return undef unless defined $decoded && length $decoded;
    my ($user, $password) = split /:/, $decoded, 2;
    return undef unless defined $password;

    if (defined $ip && length $ip) {
        return undef if $self->_login_blocked($ip);
    }
    if ($self->check_password($user, $password)) {
        $self->_login_ok($ip) if defined $ip && length $ip;
        return $user;
    }
    $self->_login_failed($ip) if defined $ip && length $ip;
    return undef;
}

sub _authorized {
    my ($self, $headers) = @_;
    return defined $self->_auth_user($headers) ? 1 : 0;
}

# Check a user and password pair, without touching the request.
sub check_password {
    my ($self, $user, $password) = @_;
    my $ui = $self->config->ui;
    return 0 unless $ui->{auth};
    return 0 unless defined $user && defined $password;

    if (defined $ui->{auth_token_hash} && length $ui->{auth_token_hash}) {
        my $user_ok     = _same($user, $ui->{user});
        my $password_ok = _same(sha256_hex($password), lc $ui->{auth_token_hash});
        return ($user_ok && $password_ok) ? 1 : 0;
    }

    # Keyed by a hash, so the cache never keeps the typed password in memory.
    my $key   = sha256_hex("$user\0$password");
    my $cache = $self->_auth_cache;
    return 1 if $cache->{$key};

    my $record = $self->credentials;
    return 0 unless $record;

    my $ok = Xtrachain::Passwd::verify($record, $user, $password);
    $cache->{$key} = 1 if $ok;
    return $ok;
}

# A fresh install starts as admin/admin and stays flagged until that is
# replaced, so every route but the form is refused before a real password
# exists.
sub _must_change {
    my $self = shift;
    my $ui   = $self->config->ui;
    return 0 unless $ui->{auth};
    return 0 if defined $ui->{auth_token_hash} && length $ui->{auth_token_hash};
    my $record = $self->credentials;
    return ($record && $record->{must_change}) ? 1 : 0;
}

# A fresh install has neither a stored MySQL password nor MYSQL_PWD, and
# xtrabackup cannot connect to the server without one. The UI asks for it before
# it runs anything, and the API refuses a job instead of starting one that dies
# with an xtrabackup error a second later.
sub needs_mysql_password {
    my $self = shift;
    return 0 if $self->config->password_set;
    return 0 if defined $ENV{MYSQL_PWD} && length $ENV{MYSQL_PWD};
    return 1;
}

# Compare without leaking where the first difference is.
sub _same {
    my ($a, $b) = @_;
    return 0 unless defined $a && defined $b;
    my $diff = length($a) ^ length($b);
    my $len  = length($a) < length($b) ? length($a) : length($b);
    $diff |= ord(substr($a, $_, 1)) ^ ord(substr($b, $_, 1)) for 0 .. $len - 1;
    return $diff == 0 ? 1 : 0;
}

# DNS rebinding: a page on another origin can point its own name at 127.0.0.1
# and then talk to this server as if it were same-origin. Only the names this
# UI is served under are accepted.
sub _host_ok {
    my ($self, $host) = @_;
    return 0 unless defined $host && length $host;

    my ($name, $port) = $host =~ /\A(\[[^\]]+\]|[^:\[\]]+)(?::(\d+))?\z/
        or return 0;
    return 0 if defined $port && $port !~ /\A\d+\z/;

    my %ok = map { lc($_) => 1 } ('127.0.0.1', 'localhost', '[::1]', '::1');
    for my $extra ($self->config->ui->{bind}, $self->{bind}) {
        $ok{ lc $extra } = 1 if defined $extra && length $extra;
    }
    # The names the operator says the UI is published under.
    my $hosts = $self->config->ui->{hosts};
    if (ref $hosts eq 'ARRAY') {
        for my $extra (@$hosts) {
            $ok{ lc $extra } = 1
                if defined $extra && !ref $extra && length $extra;
        }
    }
    return 1 if $ok{ lc $name };

    # A wildcard bind puts the UI on an address this config never names, so the
    # browser sends that address -- 192.168.1.30 or [fd00::1] -- as the Host,
    # and refusing it makes the UI unreachable where it was deliberately
    # published. An IP literal cannot be forged by a rebinding page, because
    # that attack needs a name, so literals are accepted and names are not.
    return 1 if _ip_literal($name) && _wildcard_bind($self->_bind_addr);

    return 0;
}

# The address the UI listens on: --bind wins over ui.bind, and no setting at
# all means every interface, which is what IO::Socket::INET does with an
# undefined LocalAddr.
sub _bind_addr {
    my $self = shift;
    my $bind = $self->{bind};
    return $bind if defined $bind && length $bind;
    my $ui = $self->config->ui->{bind};
    return $ui if defined $ui && length $ui;
    return '';
}

sub _wildcard_bind {
    my $addr = shift;
    return 1 unless defined $addr && length $addr;
    return $addr eq '0.0.0.0' || $addr eq '::' || $addr eq '[::]' || $addr eq '*';
}

sub _ip_literal {
    my $name = shift;
    return 0 unless defined $name && length $name;
    return 1 if $name =~ /\A\d{1,3}(?:\.\d{1,3}){3}\z/;
    return 1 if $name =~ /\A\[[0-9A-Fa-f:.]+\]\z/;
    return 1 if $name =~ /\A[0-9A-Fa-f]*(?::[0-9A-Fa-f]*){2,}\z/;
    return 0;
}

sub _origin_ok {
    my ($self, $origin) = @_;
    return 1 unless defined $origin && length $origin;
    my ($host) = $origin =~ m{\Ahttps?://([^/]+)/?\z}i or return 0;
    return $self->_host_ok($host);
}

# --------------------------------------------------------------------- http --

sub run {
    my $self = shift;
    my $ui   = $self->config->ui;
    my $addr = (defined $self->{bind} && length $self->{bind}) ? $self->{bind} : $ui->{bind};
    my $port = $self->{port} || $ui->{port};

    if (!$ui->{auth} && $addr ne '127.0.0.1' && $addr ne 'localhost'
        && $addr ne '::1' && $addr ne '[::1]') {
        die "ui.auth is false (no login), but the UI is bound to $addr. "
            . "Set ui.auth to 1, or bind it to 127.0.0.1\n";
    }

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
        $self->log->warn("the UI is listening on $addr, not loopback: keep it behind "
            . 'a VPN or an SSH tunnel, the login is the only thing in front of it');
    }
    $self->_log_login;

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

    # One request at a time and no worker pool, so a client that sends a line
    # and then goes quiet would hang the UI (and the scheduler) for good.
    my $ok = eval {
        local $SIG{ALRM} = sub { die "request timed out\n" };
        alarm 20;
        $self->_handle($client);
        alarm 0;
        1;
    };
    alarm 0;

    if (!$ok) {
        my $err = $@ || 'unknown error';
        chomp $err;
        $self->log->error("request failed: $err");
        eval { $self->respond($client, 500, 'text/plain; charset=utf-8', "xtrachain: $err\n") };
    }
    eval { close $client };
    return 1;
}

sub _handle {
    my ($self, $client) = @_;

    my $request = <$client>;
    return 1 unless defined $request;
    return $self->respond($client, 400, 'text/plain', "request line too long\n")
        if length $request > 8192;
    $request =~ s/\r?\n\z//;
    my ($method, $target)
        = $request =~ m{\A([A-Za-z]+)[ \t]+(\S+)(?:[ \t]+HTTP/\d+\.\d+)?\z}
        or return $self->respond($client, 400, 'text/plain', "bad request\n");

    # Origin-form only: an absolute URI means someone is using this as a proxy.
    return $self->respond($client, 400, 'text/plain', "absolute request targets are not accepted\n")
        unless $target =~ m{\A/};

    my %headers;
    my $header_bytes = 0;
    while (my $line = <$client>) {
        $header_bytes += length $line;
        return $self->respond($client, 431, 'text/plain', "request headers too large\n")
            if $header_bytes > 32_768 || length($line) > 8192;
        $line =~ s/\r?\n\z//;
        last unless length $line;
        my ($key, $value) = $line =~ /\A([^:]+):\s*(.*)\z/ or next;
        return $self->respond($client, 431, 'text/plain', "too many request headers\n")
            if keys %headers >= 100;
        $headers{ lc $key } = $value;
    }

    unless ($self->_host_ok($headers{host})) {
        return $self->respond($client, 400, 'text/plain', "unexpected Host header\n");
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

    my $ip        = eval { $client->peerhost } || '';
    $self->{secure} = $self->_secure_request(\%headers, $ip);
    my $auth_user = $self->_auth_user(\%headers, $ip);
    $self->{current_user} = defined $auth_user ? $auth_user : '';

    # The sign-in page needs its own files before a session exists. Every other
    # file in /assets names the panel, so it waits for a session like the page.
    if ($method eq 'GET' && $path =~ m{\A/assets/([A-Za-z0-9._-]+)\z}) {
        my $name = $1;
        if ($name !~ /\Alogin\./) {
            return $self->respond_redirect($client, '/login')
                if !defined $auth_user && _wants_html($headers{accept});
            return $self->respond($client, 401, 'text/plain', "login required\n")
                unless defined $auth_user;
            return $self->respond($client, 403, 'text/plain', "password change required\n")
                if $name !~ /\Apassword\./ && $self->_must_change;
        }
        return $self->serve_static($client, $name);
    }

    if ($method eq 'GET' && $path eq '/login') {
        return $self->respond_redirect($client, '/')
            if defined $auth_user && length $auth_user;
        return $self->serve_login_page($client);
    }

    # Signing out changes state, so it is a POST like every other action: a
    # page on another site cannot end the session with a link or an image.
    if ($method eq 'GET' && $path eq '/logout') {
        return $self->respond($client, 405, 'text/plain', "signing out needs a POST\n");
    }

    # A sign-out works without a session: a stale cookie is cleared the same
    # way, and the browser lands on the form. The custom header still applies.
    if ($method eq 'POST' && $path eq '/logout') {
        unless (($headers{'x-requested-with'} || '') eq 'xtrachain') {
            return $self->respond($client, 403, 'text/plain',
                "missing X-Requested-With: xtrachain\n");
        }
        return $self->api_logout($client, \%headers);
    }

    if ($method eq 'POST' && $path eq '/login') {
        return $self->api_login($client, $body, \%headers);
    }

    # A browser that lands on a page without a session goes to the form; an API
    # call gets a 401 and no WWW-Authenticate, so no dialog pops up over the UI.
    if (!defined $auth_user) {
        return $self->respond_redirect($client, '/login')
            if $method eq 'GET' && _wants_html($headers{accept});
        return $self->respond($client, 401, 'text/plain', "login required\n");
    }

    # Until the default password is replaced nothing but the change form is
    # reachable: the UI can restore over a live datadir, so an install left on
    # admin/admin is an open data-loss button on whatever port it listens on.
    if ($path ne '/password' && $path ne '/logout' && $self->_must_change) {
        return $self->respond_redirect($client, '/password')
            if $method eq 'GET' && _wants_html($headers{accept});
        return $self->respond($client, 403, 'text/plain', "password change required\n");
    }

    if ($method eq 'GET') {
        return $self->serve_password_page($client) if $path eq '/password';
        return $self->serve_index($client) if $path eq '/' || $path eq '/index.html';
        return $self->respond($client, 204, 'text/plain', '') if $path eq '/favicon.ico';
        return $self->respond_json($client, 200, $self->state) if $path eq '/api/state';
        return $self->serve_log($client, $params{id}, 0) if $path eq '/api/log';
        return $self->serve_log($client, $params{id}, 1) if $path eq '/api/log/download';
        return $self->respond($client, 404, 'text/plain', "not found\n");
    }

    # Every state-changing call needs the custom header: a page on another
    # origin cannot send it without a preflight we never approve.
    unless (($headers{'x-requested-with'} || '') eq 'xtrachain') {
        return $self->respond($client, 403, 'text/plain', "missing X-Requested-With: xtrachain\n");
    }

    unless ($self->_origin_ok($headers{origin})) {
        return $self->respond($client, 403, 'text/plain', "cross-origin request refused\n");
    }

    my $json = {};
    if (length $body) {
        $json = eval { JSON::PP->new->utf8->decode($body) };
        return $self->respond($client, 400, 'text/plain', "invalid JSON body\n")
            unless ref $json eq 'HASH';
    }



    return $self->api_password($client, $json, \%headers) if $path eq '/password';
    return $self->api_nearest($client, $json)  if $path eq '/api/nearest';
    return $self->api_pitr($client, $json)     if $path eq '/api/pitr';
    return $self->api_backup($client, $json)   if $path eq '/api/backup';
    return $self->api_validate($client, $json) if $path eq '/api/validate';
    return $self->api_delete($client, $json)   if $path eq '/api/delete';
    return $self->api_restore($client, $json)  if $path eq '/api/restore';
    return $self->api_prune($client, $json)    if $path eq '/api/prune';
    return $self->api_cancel($client, $json)   if $path eq '/api/cancel';
    return $self->api_config($client, $json)   if $path eq '/api/config';
    return $self->api_activity_clear($client)  if $path eq '/api/activity/clear';

    return $self->respond($client, 404, 'text/plain', "not found\n");
}

sub _decode {
    my $text = shift;
    $text =~ tr/+/ /;
    $text =~ s/%([0-9A-Fa-f]{2})/chr hex $1/ge;
    return $text;
}

sub respond {
    my ($self, $client, $status, $type, $body, $extra) = @_;
    my %reason = (
        200 => 'OK', 204 => 'No Content', 302 => 'Found', 303 => 'See Other',
        400 => 'Bad Request', 401 => 'Unauthorized',
        403 => 'Forbidden', 404 => 'Not Found', 405 => 'Method Not Allowed',
        409 => 'Conflict', 422 => 'Unprocessable Entity', 429 => 'Too Many Requests',
        431 => 'Request Header Fields Too Large', 500 => 'Internal Server Error',
    );
    $body = '' unless defined $body;
    print {$client} "HTTP/1.1 $status " . ($reason{$status} || 'OK') . "\r\n";
    print {$client} "Content-Type: $type\r\n";
    print {$client} 'Content-Length: ' . length($body) . "\r\n";
    print {$client} "Cache-Control: no-store\r\n";
    print {$client} "X-Content-Type-Options: nosniff\r\n";
    print {$client} "X-Frame-Options: DENY\r\n";
    print {$client} "Referrer-Policy: no-referrer\r\n";
    print {$client} "Permissions-Policy: camera=(), microphone=(), geolocation=(), "
        . "payment=(), usb=()\r\n";
    print {$client} "Strict-Transport-Security: max-age=31536000; includeSubDomains\r\n"
        if $self->{secure};
    print {$client} "Content-Security-Policy: default-src 'self'; img-src 'self' data:; "
        . "style-src 'self'; script-src 'self'; "
        . "connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; "
        . "object-src 'none'\r\n";
    if (ref $extra eq 'ARRAY') {
        print {$client} grep { defined && length } @$extra;
    } else {
        print {$client} $extra if defined $extra && length $extra;
    }
    print {$client} "Connection: close\r\n\r\n";
    print {$client} $body;
    return 1;
}

sub respond_json {
    my ($self, $client, $status, $data) = @_;
    my $body = JSON::PP->new->utf8->canonical->encode($data);
    return $self->respond($client, $status, 'application/json; charset=utf-8', $body);
}

sub respond_redirect {
    my ($self, $client, $location, $extra) = @_;
    return $self->respond($client, 302, 'text/plain', "moved to $location\n",
        [ "Location: $location\r\n", (defined $extra ? $extra : ()) ]);
}

# A browser navigation asks for HTML; a fetch() from the page does not.
sub _wants_html {
    my $accept = shift;
    return 0 unless defined $accept && length $accept;
    return $accept =~ m{text/html}i ? 1 : 0;
}

my %STATIC_TYPES = (
    'index.css'    => 'text/css; charset=utf-8',
    'index.js'     => 'application/javascript; charset=utf-8',
    'login.css'    => 'text/css; charset=utf-8',
    'login.js'     => 'application/javascript; charset=utf-8',
    'password.css' => 'text/css; charset=utf-8',
    'password.js'  => 'application/javascript; charset=utf-8',
);

sub serve_static {
    my ($self, $client, $name) = @_;
    my $type = $STATIC_TYPES{$name}
        or return $self->respond($client, 404, 'text/plain', "not found\n");
    my $file = File::Spec->catfile($self->{assets}, $name);
    return $self->respond($client, 500, 'text/plain', "missing $file\n")
        unless -f $file;
    open my $fh, '<', $file
        or return $self->respond($client, 500, 'text/plain', "cannot read $file\n");
    my $body = do { local $/; <$fh> };
    close $fh;
    return $self->respond($client, 200, $type, $body);
}

sub serve_login_page {
    my ($self, $client) = @_;
    my $file = File::Spec->catfile($self->{assets}, 'login.html');
    return $self->respond($client, 500, 'text/plain', "missing $file\n") unless -f $file;
    open my $fh, '<', $file
        or return $self->respond($client, 500, 'text/plain', "cannot read $file\n");
    my $html = do { local $/; <$fh> };
    close $fh;
    return $self->respond($client, 200, 'text/html; charset=utf-8', $html);
}

# A password guesser is slowed down: five wrong passwords from one address
# lock it for an hour (NCA Secure Coding Standard, A7-5). Thirty wrong
# passwords from any addresses in ten minutes lock everyone for a minute, so a
# distributed attack gains little. The counters survive a restart.
sub _login_state_file {
    my $self = shift;
    return File::Spec->catfile($self->{config}->state_dir, 'login-fails.json');
}

sub _load_login_fails {
    my $self = shift;
    my $file = $self->_login_state_file;
    my $fails = {};
    if (-f $file) {
        open my $fh, '<', $file or return $fails;
        my $raw = do { local $/; <$fh> };
        close $fh;
        my $data = eval { JSON::PP->new->utf8->decode($raw) };
        $fails = $data if ref $data eq 'HASH';
    }
    my $now = time;
    for my $key (keys %$fails) {
        my $record = $fails->{$key};
        next unless ref $record eq 'HASH';
        delete $fails->{$key}
            if $now >= ($record->{until} || 0)
                && (!defined $record->{at} || $now - $record->{at} > 900);
    }
    return $fails;
}

sub _save_login_fails {
    my $self = shift;
    my $file = $self->_login_state_file;
    my $tmp  = "$file.tmp";
    my $ok = eval {
        open my $fh, '>', $tmp or die "cannot write $tmp: $!\n";
        print {$fh} JSON::PP->new->canonical->encode($self->{login_fails});
        close $fh or die "cannot close $tmp: $!\n";
        chmod 0600, $tmp;
        rename $tmp, $file or die "cannot replace $file: $!\n";
        1;
    };
    if (!$ok && !$self->{login_save_warned}) {
        $self->{login_save_warned} = 1;
        $self->log->warn("cannot save the login failure state: $@");
    }
}

sub _login_blocked {
    my ($self, $ip) = @_;
    my $now  = time;
    my $wait = 0;
    for my $key ('*', $ip) {
        my $record = $self->{login_fails}{$key} or next;
        my $left = ($record->{until} || 0) - $now;
        if ($left > 0) {
            $wait = $left if $left > $wait;
            next;
        }
        delete $self->{login_fails}{$key} if $record->{until};
    }
    return $wait ? $wait + 1 : 0;
}

sub _login_failed {
    my ($self, $ip) = @_;
    my $now = time;
    for my $key (keys %{ $self->{login_fails} }) {
        my $record = $self->{login_fails}{$key};
        delete $self->{login_fails}{$key}
            if $now - ($record->{at} || 0) > 900 && $now >= ($record->{until} || 0);
    }
    my $record = $self->{login_fails}{$ip}
        ||= { count => 0, until => 0, at => $now };
    $record->{count}++;
    $record->{at} = $now;
    if ($record->{count} >= 5) {
        $record->{until} = $now + 3600;
        $record->{count} = 0;
    }

    my $global = $self->{login_fails}{'*'};
    if (!$global || $now - ($global->{at} || 0) > 600) {
        $global = { count => 0, until => 0, at => $now };
    }
    $global->{count}++;
    if ($global->{count} >= 30) {
        $global->{until} = $now + 60;
        $global->{count} = 0;
    }
    $self->{login_fails}{'*'} = $global;
    $self->_save_login_fails;
}

sub _login_ok {
    my ($self, $ip) = @_;
    delete $self->{login_fails}{$ip};
    delete $self->{login_fails}{'*'};
    $self->_save_login_fails;
}

sub api_login {
    my ($self, $client, $body, $headers) = @_;

    unless (($headers->{'x-requested-with'} || '') eq 'xtrachain') {
        return $self->respond($client, 403, 'text/plain', "missing X-Requested-With: xtrachain\n");
    }
    unless ($self->_origin_ok($headers->{origin})) {
        return $self->respond($client, 403, 'text/plain', "cross-origin request refused\n");
    }

    return $self->respond_json($client, 200, { ok => 1, redirect => '/' })
        unless $self->config->ui->{auth};

    my $json = eval { JSON::PP->new->utf8->decode($body) };
    $json = {} unless ref $json eq 'HASH';

    my $user     = ref $json->{user}     ? '' : ($json->{user}     // '');
    my $password = ref $json->{password} ? '' : ($json->{password} // '');

    if (!length $user || !length $password) {
        return $self->respond_json($client, 400,
            { error => 'enter the user and the password' });
    }

    my $ip = eval { $client->peerhost } || '';
    if (my $wait = $self->_login_blocked($ip)) {
        # No exact second in the body: the wait is the server's business. The
        # header tells a browser when to try again.
        return $self->respond($client, 429, 'application/json; charset=utf-8',
            JSON::PP->new->utf8->canonical->encode(
                { error => 'too many failed sign-ins; try again later' }),
            "Retry-After: $wait\r\n");
    }

    if (!$self->check_password($user, $password)) {
        $self->_login_failed($ip);
        my $shown = $user;
        $shown =~ s/[\r\n]+/ /g;
        $self->log->warn("the UI login for user $shown from $ip failed: wrong user or password");
        return $self->respond_json($client, 401, { error => 'wrong user or password' });
    }
    $self->_login_ok($ip);

    my $token = $self->_new_session($user);
    my $shown = $user;
    $shown =~ s/[\r\n]+/ /g;
    $self->log->info("the UI login for user $shown from $ip succeeded");
    my $redirect = $self->_must_change ? '/password' : '/';
    return $self->respond($client, 200, 'application/json; charset=utf-8',
        JSON::PP->new->utf8->canonical->encode({ ok => 1, redirect => $redirect }),
        $self->session_header($token));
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

# The change form, served while the password is still the default and whenever
# someone opens /password on purpose.
sub serve_password_page {
    my ($self, $client) = @_;
    my $file = File::Spec->catfile($self->{assets}, 'password.html');
    return $self->respond($client, 500, 'text/plain', "missing $file\n") unless -f $file;
    open my $fh, '<', $file
        or return $self->respond($client, 500, 'text/plain', "cannot read $file\n");
    my $html = do { local $/; <$fh> };
    close $fh;

    my $ui     = $self->config->ui;
    my $record = $self->credentials;
    my $user   = $record && defined $record->{user} ? $record->{user} : $ui->{user};
    $user = Xtrachain::Passwd::default_user() unless defined $user && length $user;

    my $mode = $self->_must_change ? 'first' : 'change';
    $html =~ s/\{\{USER\}\}/_escape($user)/ge;
    $html =~ s/\{\{MODE\}\}/$mode/ge;
    return $self->respond($client, 200, 'text/html; charset=utf-8', $html);
}

sub _escape {
    my $text = defined $_[0] ? "$_[0]" : '';
    $text =~ s/&/&amp;/g;
    $text =~ s/</&lt;/g;
    $text =~ s/>/&gt;/g;
    $text =~ s/"/&quot;/g;
    $text =~ s/'/&#39;/g;
    return $text;
}

sub api_password {
    my ($self, $client, $json, $headers) = @_;
    $headers ||= {};
    my $ui = $self->config->ui;

    if (defined $ui->{auth_token_hash} && length $ui->{auth_token_hash}) {
        return $self->respond_json($client, 409, { error =>
            'the password is fixed by ui.auth_token_hash in the config; change it there' });
    }

    my $new     = ref $json->{new}     ? '' : ($json->{new}     // '');
    my $confirm = ref $json->{confirm} ? '' : ($json->{confirm} // '');

    if ($new ne $confirm) {
        return $self->respond_json($client, 422,
            { error => 'the two passwords are not the same' });
    }

    my $record = $self->credentials;
    my $user   = $record && defined $record->{user} ? $record->{user} : $ui->{user};
    $user = Xtrachain::Passwd::default_user() unless defined $user && length $user;

    my $problem = Xtrachain::Passwd::problem($user, $new);
    return $self->respond_json($client, 422, { error => $problem }) if $problem;

    my $saved = eval { Xtrachain::Passwd::set_password($self->passwd_file, $user, $new) };
    if (!$saved) {
        # Perl's own message, with its file and line, belongs in the log, not in
        # the browser.
        my $error = $@ || 'could not save the new password';
        $error =~ s/\s+at\s+\S+\s+line\s+\d+\.?\s*\z//;
        $error =~ s/\s+\z//;
        $self->log->warn("cannot save the UI password: $error");
        return $self->respond_json($client, 500,
            { error => 'the password could not be saved; see the service log' });
    }

    $self->{auth_stamp} = undef;    # the cached hashes belong to the old password
    # Every other session was opened under the old password: drop them. The
    # session that made this change stays signed in.
    my $current = $self->_cookie($headers);
    for my $token (keys %{ $self->{sessions} }) {
        delete $self->{sessions}{$token} if !length($current) || $token ne $current;
    }
    $self->log->info("the UI password for user $user was changed from the UI");
    $self->{activity}->add(
        user   => $self->{current_user} || $user,
        action => 'password',
        detail => 'password changed from the UI',
        status => 'ok',
    );

    # A form user already has a session and keeps it. A script that signed in
    # with basic auth has none, so it gets one here: nobody should have to sign
    # in again right after choosing a password.
    my $session = $self->_session_user($headers);
    my $extra   = '';
    if (!defined $session || !length $session) {
        $extra = $self->session_header($self->_new_session($user));
    }

    return $self->respond($client, 200, 'application/json; charset=utf-8',
        JSON::PP->new->utf8->canonical->encode({
            ok       => 1,
            user     => $user,
            redirect => '/',
            message  => 'Password changed, and you are signed in.',
        }),
        $extra || ());
}

sub serve_log {
    my ($self, $client, $id, $download) = @_;
    if (!defined $id || $id eq '') {
        my $current = $self->jobs->current;
        if ($current) {
            $id = $current->{id};
        } else {
            my $history = $self->jobs->history;
            $id = $history->[-1]{id} if @$history;
        }
    }

    # ?download: the whole log as an attachment, named after the job. The id was
    # checked against a filename-safe pattern by log_path(), so it is safe in
    # the header.
    if ($download) {
        my $text = defined $id ? $self->jobs->log_text($id) : undef;
        return $self->respond($client, 404, 'text/plain', "no job log yet\n")
            unless defined $text;
        my $name = $id =~ /\A[A-Za-z0-9._-]+\z/ ? "$id.log" : 'xtrachain-job.log';
        return $self->respond($client, 200, 'text/plain; charset=utf-8', $text,
            "Content-Disposition: attachment; filename=\"$name\"\r\n");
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

    # Nothing that runs xtrabackup may start before the password is stored: the
    # job would fail with a connection error that says nothing about the cause.
    # This sits here rather than in the router so a malformed request is still
    # answered with its own 400 first.
    if ($self->needs_mysql_password) {
        return $self->respond_json($client, 409, { error =>
            'set the MySQL password under Configuration first; no job can run without it' });
    }

    my $config = $self->config;
    my $client_ref = $client;

    my ($id, $error) = $self->jobs->start(
        kind   => $kind,
        label  => $label,
        close  => [$client_ref],
        code   => sub {
            my $log = Xtrachain::Log->new(file => $config->log_file);
            my $run = Xtrachain::Run->new(log => $log);
            my $backup = Xtrachain::Backup->new(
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
    $self->{activity}->add(
        user   => $self->{current_user} || '',
        action => $kind,
        detail => $label,
        job    => $id,
    );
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
    # An empty name means the newest backup. Anything else must be one name,
    # the same rule /api/delete uses, so a path never reaches the job.
    if (defined $name && (ref $name
            || (length $name && $name !~ /\A[A-Za-z0-9._-]+\z/))) {
        return $self->respond_json($client, 400, { error => 'backup must name one backup' });
    }
    return $self->_job(
        $client, 'validate', 'validate ' . (defined $name && length $name ? $name : 'newest'),
        sub {
            my ($backup) = @_;
            return $backup->validate($name);
        },
    );
}

sub api_delete {
    my ($self, $client, $json) = @_;
    my $name = $json->{backup};
    if (!defined $name || ref $name || $name !~ /\A[A-Za-z0-9._-]+\z/) {
        return $self->respond_json($client, 400, { error => 'backup must name one backup' });
    }

    my $entry = eval {
        Xtrachain::Backup->new(
            config => $self->config,
            log    => $self->log,
            run    => Xtrachain::Run->new(log => $self->log),
        )->find($name);
    };
    return $self->respond_json($client, 404, { error => "no backup named $name" })
        unless $entry;

    return $self->_job($client, 'delete', "delete $name",
        sub {
            my ($backup) = @_;
            return $backup->delete_backup($name);
        });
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

    # Answer before forking, so an out-of-bounds target is a clear 400 here
    # instead of a job that fails a second later.
    my $target_ok = eval {
        Xtrachain::Backup->new(
            config => $self->config,
            log    => $self->log,
            run    => Xtrachain::Run->new(log => $self->log),
        )->check_restore_target($datadir);
        1;
    };
    unless ($target_ok) {
        my $error = $@ || 'invalid datadir';
        $error =~ s/\s+\z//;
        return $self->respond_json($client, 400, { error => $error });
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

    my $backup = Xtrachain::Backup->new(
        config => $self->config,
        log    => $self->log,
        run    => Xtrachain::Run->new(log => $self->log),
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

    my $backup = Xtrachain::Backup->new(
        config => $self->config,
        log    => $self->log,
        run    => Xtrachain::Run->new(log => $self->log),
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

# Empty the UI activity log. Clearing itself is written to the service log, not
# to the activity log, so the button leaves a blank page.
sub api_activity_clear {
    my ($self, $client) = @_;
    unless ($self->{activity}->clear) {
        return $self->respond_json($client, 500, { error => 'could not clear the activity log' });
    }
    $self->log->info('the UI activity log was cleared');
    return $self->respond_json($client, 200, { ok => 1 });
}

# Perl's own message names its file and line, which means nothing to the person
# reading the UI and hides the one sentence that does.
sub _plain_error {
    my $error = shift;
    $error = '' unless defined $error;
    $error =~ s/\s+at\s+\S+\s+line\s+\d+\.?//g;
    $error =~ s/\s+\z//;
    return $error;
}

# Why the backup root cannot be used, or undef when it can be. Only an absolute
# path is judged: a relative one is resolved against the service's working
# directory, which says nothing about where a backup will land.
sub _backup_root_error {
    my ($self, $config) = @_;
    my $root = $config->backup_root;
    return undef unless defined $root && length $root;
    return undef unless File::Spec->file_name_is_absolute($root);

    my $who = getpwuid($<);
    $who = $< unless defined $who && length $who;

    if (!-e $root) {
        # Walk up to the nearest existing directory: that is where the service
        # account has to be allowed to write for the root to be created at all.
        my $dir = $root;
        $dir = File::Basename::dirname($dir)
            while !-e $dir && $dir ne File::Basename::dirname($dir);

        if (-e $dir && !-d $dir) {
            return "the backup root $root cannot be created: $dir is a file, not a directory";
        }
        if (!-w $dir || !-x $dir) {
            return "the backup root $root does not exist, and the service account "
                . "($who) cannot create it because $dir is not writable.\n"
                . "Create it from a shell, then save again:\n"
                . "  install -d -o $who -g mysql -m 0750 $root";
        }
        return undef;
    }

    return "the backup root $root is not a directory" unless -d $root;

    if (!-w $root || !-x $root) {
        return "the service account ($who) cannot write into the backup root "
            . "$root.\nGive it the directory, then save again:\n"
            . "  chown -R $who:mysql $root\n  chmod 750 $root";
    }
    return undef;
}

sub api_config {
    my ($self, $client, $json) = @_;
    my $current = $self->config;
    my %raw = %$current;
    delete $raw{_path};
    delete $raw{password_env};   # obsolete: the password itself is stored encrypted

    for my $key (qw(backup_root datadir defaults_file socket user log_file
                    xtrabackup_bin compress encrypt encrypt_key_file stage_root
                    state_dir datadir_owner replica)) {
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
        require Xtrachain::Crypto;
        my $key = (defined $json->{password_key_file} && length $json->{password_key_file})
            ? $json->{password_key_file}
            : $current->password_key_file;
        my $encrypted = eval { Xtrachain::Crypto::encrypt($json->{password}, $key) };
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

    my $new = eval { Xtrachain::Config->new(\%raw, $current->path) };
    if (!$new) {
        return $self->respond_json($client, 422,
            { error => _plain_error($@ || 'invalid configuration') });
    }

    # The service account writes backups and the state directory under the
    # backup root, so an unusable root is refused here, with the command that
    # fixes it, instead of failing later inside a job with a perl message about
    # mkdir (/var/backups is root-owned, so "/var/backups/mysql2" is the usual
    # case). A missing root the account can create is created below.
    my $root_error = $self->_backup_root_error($new);
    return $self->respond_json($client, 422, { error => $root_error })
        if defined $root_error;

    # A missing root the account may create is created now, so the save leaves a
    # usable tree instead of a path whose first backup fails.
    if (!-e $new->backup_root && File::Spec->file_name_is_absolute($new->backup_root)) {
        my $made = eval { File::Path::make_path($new->backup_root); 1 };
        if (!$made) {
            return $self->respond_json($client, 422,
                { error => _plain_error($@ || 'could not create ' . $new->backup_root) });
        }
    }

    # The state directory holds the job history and the UI password, and by
    # default it follows backup_root. Moving it has to be all or nothing: a copy
    # that succeeds and a config that then cannot be written used to leave the
    # saved config pointing at the old directory while its files were already
    # gone, so the next request found no password file, made a fresh admin/admin
    # and answered "password change required" for ever. So: copy first (the old
    # directory stays), save, and only then drop the old copy.
    my $old_state = $current->state_dir;
    my $new_state = $new->state_dir;
    my $state_moved = 0;
    if (File::Spec->rel2abs($old_state) ne File::Spec->rel2abs($new_state)) {
        return $self->respond_json($client, 409, { error =>
            'a job is running; wait for it to finish before changing backup_root' })
            if $self->jobs->current;

        my $copied = eval { Xtrachain::Config::copy_state($old_state, $new_state); 1 };
        if (!$copied) {
            return $self->respond_json($client, 500,
                { error => _plain_error($@ || 'could not move the state directory') });
        }
        $state_moved = 1;
    }

    my $saved = eval { $new->save; 1 };
    if (!$saved) {
        my $error = _plain_error($@ || 'could not save the configuration');
        # The config still names the old state directory, so the copy is undone
        # and the running service keeps the login and the job history it had.
        if ($state_moved) {
            my $undone = eval { Xtrachain::Config::remove_state($new_state); 1 };
            $self->log->warn("the configuration could not be saved, and $new_state "
                . 'could not be removed either: ' . ($@ || 'unknown error'))
                unless $undone;
        }
        return $self->respond_json($client, 500, { error => $error });
    }

    $self->{config} = $new;
    delete $self->{replica_cache};    # replica may have changed
    delete $self->{replica_at};
    if ($state_moved) {
        # The config on disk now names the new directory, so the old copy is
        # only litter; a failure to remove it is logged, not answered with a 500.
        my $dropped = eval { Xtrachain::Config::remove_state($old_state); 1 };
        $self->log->warn("the state moved to $new_state, but $old_state could not "
            . 'be removed: ' . ($@ || 'unknown error')) unless $dropped;

        # The job list and the schedule belong to the old directory: rebuild
        # them on the new one, and keep the listening socket a job must close.
        my $close = $self->{jobs}{extra_close} || [];
        $self->{jobs} = Xtrachain::Jobs->new(dir => $new_state, log => $self->{log});
        $self->{jobs}{extra_close} = $close;
        $self->{schedule} = Xtrachain::Schedule->new(
            file => File::Spec->catfile($new_state, 'schedule.json'),
        );
        $self->{activity} = Xtrachain::Activity->new(dir => $new_state);
    }
    $self->{xtrabackup_version} = undef;    # the binary or its path may have changed
    $self->{auth_stamp} = undef;            # ui.auth_token_hash may have changed
    $self->{log}->info('configuration saved from the UI');
    $self->{activity}->add(
        user   => $self->{current_user} || '',
        action => 'config',
        detail => 'configuration saved',
        status => 'ok',
    );
    return $self->respond_json($client, 200, { ok => 1, config => $self->state->{config} });
}

# ------------------------------------------------------------------- state ---

# Does this host need --slave-info? The check costs a MySQL client call, so the
# answer is kept for a minute; saving the configuration drops it.
sub replica_info {
    my ($self) = @_;
    my $now = time;
    if ($self->{replica_at} && $now - $self->{replica_at} < 60) {
        return $self->{replica_cache};
    }

    my $backup = Xtrachain::Backup->new(
        config => $self->config,
        log    => $self->log,
        run    => Xtrachain::Run->new(log => $self->log),
    );

    my $info = eval { $backup->replica_info };
    if (!$info || ref $info ne 'HASH') {
        my $error = $@ || 'unknown error';
        $error =~ s/\s+\z//;
        $info = { on => 0, why => 'the replica check failed: ' . $error };
    }

    $self->{replica_cache} = $info;
    $self->{replica_at}    = $now;
    return $info;
}

sub state {
    my $self   = shift;
    my $config = $self->config;
    my $logger = $self->log;

    my $backup = Xtrachain::Backup->new(
        config => $config,
        log    => $logger,
        run    => Xtrachain::Run->new(log => $logger),
    );

    my $entries = eval { $backup->entries } || [];
    my $running = $self->jobs->current;
    my @backups;
    for my $entry (@$entries) {
        my $meta = $entry->{meta} || {};
        # How long the backup took. A finished one records both epochs, so the
        # difference is exact; one being written has no manager.json yet, so its
        # start comes from the directory name and the row shows the time so far.
        my $started_at  = $meta->{started_at};
        my $finished_at = $meta->{finished_at};
        $started_at = $backup->entry_time($entry)
            if !defined $started_at && !defined $finished_at;
        my $seconds = $meta->{seconds};
        $seconds = $finished_at - $started_at
            if defined $finished_at && defined $started_at;
        # A backup made by a job is named after it, so its log is <name>.log and
        # the row can offer that one log and nothing else.
        my $log_path = $self->jobs->log_path($entry->{name});
        push @backups, {
            name       => $entry->{name},
            type       => $entry->{type},
            size       => $meta->{bytes} || 0,
            size_human => Xtrachain::Backup::human_size($meta->{bytes} || 0),
            # A directory with no manager.json yet is the backup being written
            # right now, not an unexplained "unknown": say running while its job
            # is alive and incomplete once that job is gone without finishing.
            status     => (defined $meta->{status} && length $meta->{status})
                ? $meta->{status}
                : (($running && $running->{id} eq $entry->{name})
                    ? 'running' : 'incomplete'),
            to_lsn     => $entry->{checkpoints}{to_lsn},
            from_lsn   => $entry->{checkpoints}{from_lsn},
            prepared   => $meta->{prepared} ? 1 : 0,
            # How this backup was written, so the row can say plain, compressed
            # or encrypted without opening the job log. A backup from before
            # these settings existed has neither field and is plain.
            compress   => (defined $meta->{compress} && length $meta->{compress})
                ? $meta->{compress} : 'none',
            encrypt    => (defined $meta->{encrypt} && length $meta->{encrypt})
                ? $meta->{encrypt} : 'none',
            log        => ($log_path && -f $log_path) ? 1 : 0,
            started    => $meta->{started},
            seconds    => $seconds,
            started_at  => $started_at,
            finished_at => $finished_at,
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
        activity    => $self->{activity}->list(100),
        replica     => $self->replica_info,
        now         => $now,
        password_set      => $config->password_set ? 1 : 0,
        needs_mysql_password => $self->needs_mysql_password ? 1 : 0,
        # the file name only: the folder layout stays on the server
        password_key_file => do {
            my $key = $config->password_key_file;
            $key =~ m{([^/\\]+)\z} ? $1 : $key;
        },
        password_source   => $config->password_set ? 'stored'
            : ($ENV{MYSQL_PWD} ? 'env' : 'none'),
        xtrabackup  => $self->xtrabackup_version,
        config      => {
            backup_root    => $config->backup_root,
            datadir        => $config->datadir,
            defaults_file  => $config->defaults_file,
            socket         => $config->socket,
            # false when the socket is found rather than typed, so the form can
            # leave the field empty and show the resolved path as a hint
            socket_set     => $config->socket_set ? 1 : 0,
            user           => $config->user,
            log_file       => $config->log_file,
            xtrabackup_bin => $config->xtrabackup_bin,
            parallel       => $config->parallel,
            compress       => $config->compress,
            # the path only: the key itself never leaves the server
            encrypt        => $config->encrypt,
            encrypt_key_file => $config->encrypt_key_file,
            replica        => $config->replica_mode,
            extra_args     => [ $config->extra_args ],
            # the effective policy, defaults included: the form shows what
            # pruning will actually do, not an empty field
            retention      => {
                full_backups => $config->keep_full,
                max_age_days => $config->max_age_days,
            },
            schedule       => $settings,
            stage_root     => $config->stage_root,
            # false when the operator chose a staging dir, so the form can leave
            # the field empty and let it follow backup_root
            stage_root_set => $config->stage_root_set ? 1 : 0,
            state_dir      => $config->state_dir,
            restore_backup => $config->restore_backup,
            datadir_owner  => $config->datadir_owner,
            mysql_restart_command => [ $config->mysql_restart_command ],
            restore_roots  => [ $config->restore_roots ],
            # never the login secret itself, only how it is enforced
            ui             => {
                bind => $config->ui->{bind},
                port => $config->ui->{port},
                auth => $config->ui->{auth},
                user => $config->ui->{user},
            },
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
    my $run = Xtrachain::Run->new(log => $self->log);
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

    # Finish activity lines for jobs that ended before a restart; the line
    # must follow the job to its result, not stay at started.
    for my $done (@{ $jobs->history }) {
        next unless ref $done eq 'HASH';
        my $status = $done->{status};
        next unless defined $status && $status =~ /\A(?:ok|failed|cancelled)\z/;
        $self->{activity}->finish($done->{id}, $status);
    }

    my $before = $jobs->current;

    if ($before) {
        my $still = $jobs->poll;
        return 1 if $still;
        my $history = $jobs->history;
        my $finished = $history->[-1];
        if ($finished && defined $finished->{id}) {
            $self->{activity}->finish($finished->{id}, $finished->{status});
        }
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

    if ($self->needs_mysql_password) {
        # Say why once, rather than attempting a backup that cannot connect every
        # time it comes due.
        if (!$self->{warned_mysql_password}) {
            $self->{warned_mysql_password} = 1;
            $self->log->warn('the scheduler is paused until a MySQL password is stored:'
                . ' enter it in the UI, or export MYSQL_PWD and restart');
        }
        return 1;
    }

    my $settings = $self->config->schedule;
    my $due = $self->schedule->due($settings);
    return 1 unless $due;

    $self->log->info("scheduler starting $due backup");
    my $config = $self->config;
    my ($id, $error) = $jobs->start(
        kind  => $due,
        label => "scheduled $due backup",
        code  => sub {
            my $log = Xtrachain::Log->new(file => $config->log_file);
            my $run = Xtrachain::Run->new(log => $log);
            my $backup = Xtrachain::Backup->new(config => $config, log => $log, run => $run);
            return $due eq 'full' ? $backup->take_full : $backup->take_incremental;
        },
    );
    $self->log->error("scheduler could not start $due: $error") unless $id;
    $self->schedule->mark($due) if $id;
    return 1;
}

1;
