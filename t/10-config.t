use strict;
use warnings;
use FindBin ();
use File::Spec ();
use Socket qw(SOCK_STREAM);
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use Xtrachain::Config;
use Xtrachain::Crypto;
use XtrachainTest qw(workspace write_config write_json read_json slurp);

my $ws = workspace();

# ------------------------------------------------------------- basics -------

my $path   = write_config($ws);
my $config = Xtrachain::Config->load($path);

is($config->backup_root, File::Spec->catdir($ws, 'backups'), 'backup_root is read');
is($config->schedule->{inc_every_minutes}, 15, 'schedule default survives a load');
is($config->keep_full, 3, 'retention.full_backups is read');
is($config->ui->{bind}, '127.0.0.1', 'ui bind is read');
is($config->socket, '', 'no socket configured and none in the datadir');
is($config->ui->{auth}, 1, 'the UI asks for a login by default');
is($config->ui->{user}, 'admin', 'with a fixed user name');
is(File::Spec->canonpath(($config->restore_roots)[0]), File::Spec->canonpath($ws),
    'restore_roots defaults to the datadir parent');

# ------------------------------------------------------------- socket -------

my $socket_path = File::Spec->catfile($ws, 'datadir', 'mysql.sock');
my $listener = eval {
    require IO::Socket::UNIX;
    IO::Socket::UNIX->new(Type => SOCK_STREAM, Local => $socket_path, Listen => 1);
};

if ($listener) {
    is($config->socket, $socket_path, 'the socket inside the datadir is found');
} else {
    ok(1, 'cannot create a unix socket on this host: skipping the socket probe');
}

my $explicit = Xtrachain::Config->load(write_config($ws, socket => '/run/mysqld/mysqld.sock'));
is($explicit->socket, '/run/mysqld/mysqld.sock', 'a configured socket wins');

# A host whose my.cnf already names the socket: xtrabackup is told to read that
# file, so the same value is used instead of xtrabackup's own fixed default.
my $cnf = File::Spec->catfile($ws, 'my.cnf');
open my $cnf_fh, '>', $cnf or die "cannot write $cnf: $!\n";
print {$cnf_fh} "[client]\nsocket = /tmp/client.sock\n\n"
    . "[mysqld]\n# the one the server really uses\nsocket = \"/data/mysql-data/mysql/mysql.sock\"\n";
close $cnf_fh;

my $from_cnf = Xtrachain::Config->load(write_config($ws, defaults_file => $cnf));
is($from_cnf->socket, '/data/mysql-data/mysql/mysql.sock',
    'the socket line of my.cnf is used, [mysqld] before [client]');
is($explicit->socket, '/run/mysqld/mysqld.sock', 'a configured socket still wins over my.cnf');

my @args = $explicit->connection_args;
ok((grep { $_ eq '--socket=/run/mysqld/mysqld.sock' } @args), 'connection_args carries --socket');

my $with_user = Xtrachain::Config->load(write_config($ws, user => 'backup'));
ok((grep { $_ eq '--user=backup' } $with_user->connection_args),
    'connection_args carries --user');

my $with_file = Xtrachain::Config->load(write_config($ws, defaults_file => '/etc/mysql/my.cnf'));
ok((grep { $_ eq '--defaults-file=/etc/mysql/my.cnf' } $with_file->connection_args),
    'connection_args carries --defaults-file');

# -------------------------------------------------------- validation -------

sub load_with {
    my (%over) = @_;
    my %base = (backup_root => File::Spec->catdir($ws, 'backups'));
    my $file = File::Spec->catfile($ws, 'raw.json');
    write_json($file, { %base, %over });
    return Xtrachain::Config->load($file);
}

sub error_of {
    my $config = eval { load_with(@_) };
    return $config ? '' : $@;
}

ok(load_with(), 'a config with only backup_root is valid');

ok(!eval { Xtrachain::Config->load($ws . '/does-not-exist.json') }, 'a missing config file is fatal');
like($@, qr/config file not found/, 'and the error says so');

like(error_of(backup_root => undef), qr/backup_root is required/,
    'backup_root is required and the error names it');
like(error_of(parallel => 'many'), qr/parallel must be a whole number/,
    'parallel must be numeric');
like(error_of(extra_args => [ {} ]), qr/extra_args must be a list of strings/,
    'extra_args must be plain strings');
like(error_of(retention => { full_backups => 'x' }), qr/retention\.full_backups must be a whole number/,
    'retention must be numeric');
like(error_of(ui => { port => 70000 }), qr/ui\.port must be a number between 1 and 65535/,
    'ui.port is range-checked');
like(error_of(schedule => { inc_every_minutes => 'often' }),
    qr/schedule\.inc_every_minutes must be a whole number/, 'schedule numbers are checked');
like(error_of(ui => 'nonsense'), qr/ui must be an object/, 'ui must be an object');
like(error_of(mysql_restart_command => 'systemctl restart mysqld'),
    qr/mysql_restart_command must be a list of strings/,
    'the restart command must be an argv list, not a shell string');

my $with_restart = Xtrachain::Config->load(write_config($ws,
    mysql_restart_command => ['/usr/bin/systemctl', 'restart', 'mysqld'],
    datadir_owner        => 'mysql:mysql'));
is_deeply([ $with_restart->mysql_restart_command ],
    ['/usr/bin/systemctl', 'restart', 'mysqld'], 'the restart command is read back as argv');
is($with_restart->datadir_owner, 'mysql:mysql', 'the datadir owner is read');

my $plain = Xtrachain::Config->load(write_config($ws));
is_deeply([ $plain->mysql_restart_command ], [], 'no restart command by default');

my $bounded = Xtrachain::Config->load(write_config($ws,
    datadir => '/var/lib/mysql', restore_roots => ['/var/lib', '/var/backups']));
is_deeply([ $bounded->restore_roots ], ['/var/lib', '/var/backups'],
    'restore_roots is read from the config');

like(error_of(restore_roots => 'everywhere'),
    qr/restore_roots must be a list of absolute paths/, 'restore_roots must be a list');
like(error_of(restore_roots => ['relative/dir']),
    qr/restore_roots must be a list of absolute paths/, 'and every root must be absolute');
like(error_of(ui => { auth => {} }), qr/ui\.auth must be true or false/,
    'ui.auth is a boolean');

# ---------------------------------------------------------- password -------

SKIP: {
    skip 'openssl is not installed', 6 unless Xtrachain::Crypto::available();

    my $pw_config = Xtrachain::Config->load(write_config($ws));
    ok(!$pw_config->password_set, 'no password stored to start with');

    $pw_config->set_password('sup3r-"secret"-p@ss');
    ok($pw_config->password_set, 'the password counts as set once stored');
    is($pw_config->password, 'sup3r-"secret"-p@ss', 'it decrypts back to the same text');
    $pw_config->save;

    my $saved = read_json($path);
    ok(!exists $saved->{password}, 'the plaintext password is never written');
    ok(length $saved->{password_enc}, 'the ciphertext is written instead');

    my $reloaded = Xtrachain::Config->load($path);
    is($reloaded->password, 'sup3r-"secret"-p@ss', 'a reloaded config still has the password');

    $reloaded->clear_password;
    ok(!$reloaded->password_set, 'Clear forgets the stored password');
}

done_testing();
