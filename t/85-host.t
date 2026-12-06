use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace write_config);

require Xtrachain::Server;

my $ws = workspace();

# A server object only: nothing is listening, the Host check is a pure function
# of the config.
sub check {
    my ($bind, $host, %extra) = @_;
    my $conf = write_config($ws,
        ui => { bind => $bind, port => 8765, auth_token => 'token-0123456789', %extra });
    my $config = Xtrachain::Config->load($conf);
    my $server = Xtrachain::Server->new(
        config  => $config,
        log     => Xtrachain::Log->new,
        version => 'test',
    );
    return $server->_host_ok($host);
}

ok(check('127.0.0.1', '127.0.0.1:8765'), 'loopback is accepted');
ok(check('127.0.0.1', 'localhost:8765'), 'the name localhost is accepted');
ok(check('127.0.0.1', '[::1]:8765'), 'an IPv6 loopback is accepted');
ok(!check('127.0.0.1', '192.168.1.30:8765'),
    'a LAN address is refused while the UI is bound to loopback');
ok(!check('127.0.0.1', 'evil.example:8765'), 'a foreign name is refused');

ok(check('0.0.0.0', '192.168.1.30:8765'),
    'a wildcard bind accepts the LAN address the browser was given');
ok(check('0.0.0.0', '192.168.1.30'), 'with or without the port');
ok(check('0.0.0.0', '[fd00::1]:8765'), 'and an IPv6 address');
ok(!check('0.0.0.0', 'evil.example:8765'),
    'but still refuses a name, which is what a rebinding page needs');

ok(check('0.0.0.0', 'db.example.com:8765', hosts => ['db.example.com']),
    'ui.hosts adds the name the UI is published under');
ok(!check('0.0.0.0', 'db.example.com:8765'), 'which is refused without it');

ok(!check('127.0.0.1', ''), 'an empty Host is refused');
ok(!check('127.0.0.1', 'a b'), 'a malformed Host is refused');

done_testing();
