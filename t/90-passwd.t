use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace write_config slurp);
use Xtrachain::Config;
use Xtrachain::Passwd;
use Xtrachain::Server;

# A log that only remembers, so the server can be built without a terminal.
package StubLog;
sub new  { bless { warnings => [] }, shift }
sub info { 1 }
sub warn { my ($self, $message) = @_; push @{ $self->{warnings} }, $message; 1 }
sub debug { 1 }
sub error { 1 }
package main;

my $ws   = workspace();
my $dir  = File::Spec->catdir($ws, 'state');
my $file = Xtrachain::Passwd::path($dir);

is($file, File::Spec->catfile($dir, 'ui-passwd.json'), 'the record has a fixed name');

# ------------------------------------------------------- the default record ---

ok(!-f $file, 'no password file before the first start');

my $record = Xtrachain::Passwd::ensure($file, 'admin');
ok($record, 'ensure() creates the record');
ok(-f $file, 'and writes it to the state directory');
is($record->{user}, 'admin', 'the default user is admin');
ok($record->{must_change}, 'a fresh record is flagged for a change');
is($record->{algo}, 'pbkdf2-sha256', 'the hash is PBKDF2-SHA256');
ok($record->{iterations} >= 100_000, 'with a real round count');

ok(Xtrachain::Passwd::verify($record, 'admin', 'admin'), 'admin/admin is accepted');
ok(!Xtrachain::Passwd::verify($record, 'admin', 'nope'), 'another password is refused');
ok(!Xtrachain::Passwd::verify($record, 'root',  'admin'), 'another user is refused');
ok(!Xtrachain::Passwd::verify($record, 'admin', undef), 'an empty password is refused');

is(Xtrachain::Passwd::ensure($file, 'admin')->{salt}, $record->{salt},
    'a second call keeps the record it found');

# Windows (and the cygwin perl used to run the suite from one) derives the
# group and other bits from the ACL, so only a real POSIX host can show 0600.
if ($^O eq 'MSWin32' || $^O eq 'cygwin') {
    ok(-r $file, 'the owner can read the file');
} else {
    is((stat $file)[2] & 07777, 0600, 'the file is readable by its owner only');
}

# ------------------------------------------------------------- a new password ---

my $changed = Xtrachain::Passwd::set_password($file, 'admin', 'S3cret-horse-9');
ok(!$changed->{must_change}, 'setting a password clears the flag');
unlike(slurp($file), qr/S3cret-horse-9/, 'the password is not stored in clear');
ok(Xtrachain::Passwd::verify($changed, 'admin', 'S3cret-horse-9'), 'the new password works');
ok(!Xtrachain::Passwd::verify($changed, 'admin', 'admin'), 'the default no longer does');

is(scalar Xtrachain::Passwd::load($file)->{user}, 'admin', 'load() reads the record back');
ok(!defined Xtrachain::Passwd::load(File::Spec->catfile($dir, 'missing.json')),
    'load() is undef when there is no file');

# ------------------------------------------------ characters outside ASCII ---

# A password with characters outside ASCII has to round-trip whichever form it
# arrives in: JSON::PP hands back characters, a browser sends UTF-8 bytes.
my $unicode = "P\x{e4}ssw\x{f6}rd-long-9\x{663}";
my $wide    = Xtrachain::Passwd::record('admin', $unicode);
ok(Xtrachain::Passwd::verify($wide, 'admin', $unicode),
    'a UTF-8 password verifies as characters');
my $bytes = $unicode;
utf8::encode($bytes);
ok(Xtrachain::Passwd::verify($wide, 'admin', $bytes),
    'and as the bytes a browser sends');
ok(!Xtrachain::Passwd::verify($wide, 'admin', 'psswrd'),
    'while another password is refused');

# ---------------------------------------------------------- password policy ---

like(Xtrachain::Passwd::problem('short'), qr/at least 12/, 'a short password is refused');
like(Xtrachain::Passwd::problem('admin1234567'), qr/include upper case/,
    'a long but simple password is refused');
like(Xtrachain::Passwd::problem('lowercaseonly'), qr/include upper case/,
    'one kind of character is not enough');
like(Xtrachain::Passwd::problem('admin', 'Admin-pass-2026'), qr/user name/,
    'the user name inside the password is refused');
like(Xtrachain::Passwd::problem('Repeat-aaa-2026'), qr/repeat/,
    'three equal characters in a row are refused');
like(Xtrachain::Passwd::problem('Sequence-abc-2026'), qr/sequence/,
    'a run like abc is refused');
like(Xtrachain::Passwd::problem('My-Password-2026'), qr/common/,
    'a common word is refused');
ok(!defined Xtrachain::Passwd::problem('Xtra-backup-2026'), 'a mixed password is accepted');
like(Xtrachain::Passwd::problem('admin'), qr/default password/, 'the default cannot be kept');
like(Xtrachain::Passwd::problem("two\nlines"), qr/line break/, 'a line break is refused');
like(Xtrachain::Passwd::problem(''), qr/empty/, 'an empty password is refused');
like(Xtrachain::Passwd::problem('x' x 2000), qr/1024/, 'an absurdly long password is refused');
ok(!defined Xtrachain::Passwd::problem($unicode), 'a non-ASCII password is allowed');
ok(!defined Xtrachain::Passwd::problem('Long-enough-1'), 'a sensible password is accepted');

# -------------------------------------------------- the passwd CLI command ---

my $conf = write_config($ws);
my $cli  = File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xtrachain');
my $in   = File::Spec->catfile($ws, 'password-in.txt');

sub cli_passwd {
    my ($password, $again) = @_;
    $again = $password unless defined $again;
    open my $fh, '>', $in or die "cannot write $in: $!\n";
    print {$fh} "$password\n$again\n";
    close $fh;
    my $out = `"$^X" "$cli" -c "$conf" passwd < "$in" 2>&1`;
    return ($? >> 8, $out);
}

my ($rc, $out) = cli_passwd('Cli-secret-1');
is($rc, 0, 'xtrachain passwd exits 0') or diag $out;
like($out, qr/password updated for user admin/, 'and names the user');

my $stored = Xtrachain::Passwd::load(Xtrachain::Passwd::path(
    File::Spec->catdir($ws, 'backups', '.xtrachain')));
ok($stored, 'the command wrote the record the server reads');
ok(Xtrachain::Passwd::verify($stored, 'admin', 'Cli-secret-1'), 'with the password it was given');
ok(!$stored->{must_change}, 'and without the change flag');

($rc, $out) = cli_passwd('Cli-secret-2', 'Cli-secret-3');
is($rc, 2, 'mismatched passwords exit 2');
like($out, qr/not the same/, 'and say so');

($rc, $out) = cli_passwd('short');
is($rc, 2, 'a short password exits 2');
like($out, qr/at least 12/, 'and says why');

# A name other than the stored one is allowed: the record carries the login.
($rc, $out) = cli_passwd('Another-secret-4');
is($rc, 0, 'the password can be set again');

my $help = `"$^X" "$cli" --help 2>&1`;
like($help, qr/^\s+passwd\s/m, 'the help lists the command');
like($help, qr/--user NAME/, 'and the option to set the login name');

# A record the service cannot read must never be replaced by the default: that
# would quietly reopen the login as admin/admin.
{
    my $state = File::Spec->catdir($ws, 'state-broken');
    File::Path::make_path($state) unless -d $state;
    my $broken = Xtrachain::Passwd::path($state);
    open my $fh, '>', $broken or die "cannot write $broken: $!\n";
    print {$fh} "not a record\n";
    close $fh;

    my $log    = StubLog->new;
    my $config = Xtrachain::Config->new({ backup_root => $ws, state_dir => $state }, $conf);
    my $server = Xtrachain::Server->new(config => $config, log => $log, assets => $ws);

    ok(!defined $server->credentials, 'a corrupt record yields no credentials');
    is(slurp($broken), "not a record\n", 'and is left exactly as it was');
    ok(scalar @{ $log->{warnings} }, 'the failure is logged');
}

done_testing();
