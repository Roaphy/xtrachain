use strict;
use warnings;
use FindBin ();
use File::Path ();
use File::Spec ();
use IO::Socket::INET;
use JSON::PP ();
use MIME::Base64 ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use Xtrachain::Passwd;
use XtrachainTest qw(workspace write_config slurp read_json);

# Saving a new backup_root over the UI moves the state directory, and the state
# directory holds the UI password. A save that cannot finish must leave the
# login and the job history exactly as they were; before this test the state was
# moved and deleted first, so a failed save left the old config pointing at a
# directory that no longer existed and the UI answered "password change
# required" with a brand-new admin/admin login.
my $ws   = workspace();
my $cli  = File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xtrachain');
my $conf = write_config($ws, ui => { bind => '127.0.0.1', port => 8765 });

my $password = 'Config-save-pass-9';
my $state    = File::Spec->catdir($ws, 'backups', '.xtrachain');
File::Path::make_path($state);
my $passwd_file = File::Spec->catfile($state, 'ui-passwd.json');
Xtrachain::Passwd::set_password($passwd_file, 'admin', $password);

my $probe = IO::Socket::INET->new(
    LocalAddr => '127.0.0.1', LocalPort => 0, Proto => 'tcp',
    Listen => 1, ReuseAddr => 1,
);
plan skip_all => 'cannot bind a loopback port to test the config save' unless $probe;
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
    my ($method, $path, %args) = @_;
    my $sock = IO::Socket::INET->new(
        PeerAddr => '127.0.0.1', PeerPort => $port, Proto => 'tcp', Timeout => 20);
    return (0, '', {}) unless $sock;

    my $body = exists $args{body} ? $args{body} : undef;
    my $text = "$method $path HTTP/1.1\r\nHost: 127.0.0.1:$port\r\nConnection: close\r\n";
    $text .= 'Accept: ' . $args{accept} . "\r\n" if defined $args{accept};
    $text .= 'Cookie: ' . $args{cookie} . "\r\n" if defined $args{cookie};
    $text .= "X-Requested-With: xtrachain\r\n" if $args{header};
    if (defined $body) {
        $text .= "Content-Type: application/json\r\n";
        $text .= 'Content-Length: ' . length($body) . "\r\n";
    }
    $text .= "\r\n";
    $text .= $body if defined $body;
    print {$sock} $text;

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
    return ($status || 0, $payload, \%headers);
}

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

my $json = sub { JSON::PP->new->utf8->encode(shift) };

sub sign_in {
    my ($status, $body, $headers) = request('POST', '/login',
        body => JSON::PP->new->encode({ user => 'admin', password => $password }),
        header => 1);
    my ($cookie) = ($headers->{'set-cookie'} || '') =~ /\A(xtrachain_session=[^;]+)/;
    return ($status, $body, $cookie);
}

sub state_config {
    my ($cookie) = @_;
    my ($status, $body) = request('GET', '/api/state', cookie => $cookie);
    return ($status, eval { JSON::PP->new->utf8->decode($body) } || {});
}

# ------------------------------------------------------------- first sign-in ---

my ($status, undef, $cookie) = sign_in();
is($status, 200, 'the stored password signs in');
ok($cookie, 'and gives a session');
is((state_config($cookie))[0], 200, 'the API is open, so no forced change stands');

# ------------------------------------------------- a new root, with a slash ---

my $new_root = File::Spec->catdir($ws, 'backups2');
my ($save_status, $save_body) = request('POST', '/api/config',
    body => $json->({ backup_root => "$new_root/" }), cookie => $cookie, header => 1);
is($save_status, 200, 'a new backup_root typed with a trailing slash saves');

my $saved = eval { JSON::PP->new->utf8->decode($save_body) } || {};
is($saved->{config}{backup_root}, $new_root, 'the trailing slash is not kept');
is($saved->{config}{stage_root}, File::Spec->catdir($new_root, '.stage'),
    'the staging directory has one separator');
is($saved->{config}{state_dir}, File::Spec->catdir($new_root, '.xtrachain'),
    'and the state directory follows the new root');

my $on_disk = read_json($conf);
is($on_disk->{backup_root}, $new_root, 'the saved config holds the cleaned root');

my ($after_status, $after) = state_config($cookie);
is($after_status, 200, 'the API still answers after the move');
is($after->{config}{backup_root}, $new_root, 'with the new root');
is($after->{needs_mysql_password}, 1, 'and the usual state, not a forced password change');

my $new_state = File::Spec->catdir($new_root, '.xtrachain');
ok(-f File::Spec->catfile($new_state, 'ui-passwd.json'),
    'the UI password moved with the state');
ok(!-e $state, 'and the old state directory is gone');

my ($again) = sign_in();
is($again, 200, 'the same password still signs in after the root changed');

# ------------------------------------------------ a save that cannot finish ---

# <config>.tmp is a directory, so writing the temp file fails no matter which
# user the test runs as: exactly the half-done save that used to lose the login.
my $blocker = "$conf.tmp";
File::Path::make_path($blocker);

my $third_root = File::Spec->catdir($ws, 'backups3');
my ($fail_status, $fail_body) = request('POST', '/api/config',
    body => $json->({ backup_root => $third_root }), cookie => $cookie, header => 1);
is($fail_status, 500, 'a config that cannot be written answers 500');
like($fail_body, qr/cannot write/, 'and names the write that failed');

my $still = read_json($conf);
is($still->{backup_root}, $new_root, 'the config on disk is untouched');
ok(-f File::Spec->catfile($new_state, 'ui-passwd.json'),
    'the state the config still names is intact');
ok(!-e File::Spec->catdir($third_root, '.xtrachain'),
    'and nothing was left behind at the root that failed to save');

my ($kept_status) = state_config($cookie);
is($kept_status, 200, 'the API keeps answering with the same session');
is((sign_in())[0], 200, 'and the stored password still signs in');

# The next save works once the blocker is gone, and moves the state then.
File::Path::remove_tree($blocker);
my ($retry_status, $retry_body) = request('POST', '/api/config',
    body => $json->({ backup_root => $third_root }), cookie => $cookie, header => 1);
is($retry_status, 200, 'the same change saves once the config can be written');
is(read_json($conf)->{backup_root}, $third_root, 'and the config now names the new root');
ok(!-e $new_state, 'the previous state directory is gone');
ok(-f File::Spec->catfile($third_root, '.xtrachain', 'ui-passwd.json'),
    'and the login moved with it');
is((sign_in())[0], 200, 'which still accepts the same password');

# --------------------------------------------- a root that cannot be used ---

# The service account writes backups and the state directory under the root, so
# a root it cannot use is refused before anything is saved, with the command
# that fixes it. /var/backups is root-owned, which is how /var/backups/mysql2
# turned into "mkdir ... Permission denied at Config.pm line 538".
my $blocking_file = File::Spec->catfile($ws, 'blocked');
open my $block_fh, '>', $blocking_file or die "cannot write $blocking_file: $!\n";
print {$block_fh} "not a directory\n";
close $block_fh;

my $bad_root = File::Spec->catdir($blocking_file, 'bk');
my ($bad_status, $bad_body) = request('POST', '/api/config',
    body => $json->({ backup_root => $bad_root }), cookie => $cookie, header => 1);
is($bad_status, 422, 'a root that cannot be created is refused before it is saved');
like($bad_body, qr/backup root/, 'and the message names the backup root');
like($bad_body, qr/is a file, not a directory/, 'and says what stands in the way');
unlike($bad_body, qr/Config\.pm/, 'the perl file name is not shown');
unlike($bad_body, qr/line \d+/, 'nor a line number');
is(read_json($conf)->{backup_root}, $third_root, 'the config on disk is untouched');
is((state_config($cookie))[0], 200, 'and the service keeps answering');

# A path the account may create is created by the save, so the next backup has
# somewhere to write instead of failing on a missing directory.
my $made_root = File::Spec->catdir($ws, 'made', 'backups');
my ($made_status) = request('POST', '/api/config',
    body => $json->({ backup_root => $made_root }), cookie => $cookie, header => 1);
is($made_status, 200, 'a missing root under a writable parent saves');
ok(-d $made_root, 'and the directory is created by the save');
ok(-f File::Spec->catfile($made_root, '.xtrachain', 'ui-passwd.json'),
    'the login moved into it');
is((sign_in())[0], 200, 'and still works');

SKIP: {
    # Only a Linux host running as an ordinary user enforces the mode bits this
    # check reads: root ignores them, and the other platforms do not have them.
    skip 'permissions are only enforced on Linux, for a non-root user', 2
        if $> == 0 || $^O ne 'linux';

    my $locked = File::Spec->catdir($ws, 'locked');
    File::Path::make_path($locked);
    chmod 0555, $locked;

    my ($status, $body) = request('POST', '/api/config',
        body => $json->({ backup_root => File::Spec->catdir($locked, 'bk') }),
        cookie => $cookie, header => 1);
    chmod 0755, $locked;

    is($status, 422, 'a root the service account cannot create is refused');
    like($body, qr/install -d -o/, 'and the message carries the command that fixes it');
}

# -------------------------------------- the socket is found, or pinned ---

# The form leaves the socket field empty while the service finds the socket
# itself, the way the staging dir follows backup_root, so a resolved path is a
# hint and only a typed one is stored.
my ($sock_status, $sock_body) = request('POST', '/api/config',
    body => $json->({ socket => '/tmp/xtrachain-test.sock' }),
    cookie => $cookie, header => 1);
is($sock_status, 200, 'a typed socket saves');
my $sock_state = eval { JSON::PP->new->utf8->decode($sock_body) } || {};
is($sock_state->{config}{socket_set}, 1, 'and is reported as chosen');
is($sock_state->{config}{socket}, '/tmp/xtrachain-test.sock',
    'with the value that was typed');

($sock_status, $sock_body) = request('POST', '/api/config',
    body => $json->({ socket => '' }), cookie => $cookie, header => 1);
is($sock_status, 200, 'clearing the field saves');
$sock_state = eval { JSON::PP->new->utf8->decode($sock_body) } || {};
is($sock_state->{config}{socket_set}, 0, 'and goes back to finding the socket');

stop_server();
done_testing();
