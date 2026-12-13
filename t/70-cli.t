use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace write_config slurp);

# The CLI is what the service and the cron jobs actually run, so drive it the
# same way: a real config file, the mock xtrabackup, real exit codes.
my $ws   = workspace();
my $conf = write_config($ws);
my $cli  = File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xtrachain');

sub cli {
    my @args = @_;
    my $cmd = join ' ', map { qq{"$_"} } $^X, $cli, @args;
    my $out = `$cmd 2>&1`;
    return ($? >> 8, $out);
}

my ($rc, $out) = cli('--version');
is($rc, 0, 'xtrachain --version');
like($out, qr/\Axtrachain \d/, 'prints a version');

($rc, $out) = cli('-c', $conf, 'full');
is($rc, 0, 'xtrachain full exits 0') or diag $out;

($rc, $out) = cli('-c', $conf, 'inc');
is($rc, 0, 'xtrachain inc exits 0') or diag $out;

($rc, $out) = cli('-c', $conf, 'list');
is($rc, 0, 'xtrachain list exits 0');
like($out, qr/-full/, 'the list shows the full backup');
like($out, qr/-inc/, 'and the incremental');

($rc, $out) = cli('-c', $conf, 'verify');
is($rc, 0, 'xtrachain verify exits 0') or diag $out;

($rc, $out) = cli('-c', $conf, 'validate');
is($rc, 0, 'xtrachain validate exits 0') or diag $out;
like($out, qr/validation PASSED/, 'and says the chain prepares cleanly');

($rc, $out) = cli('-c', $conf, 'status');
is($rc, 0, 'xtrachain status exits 0');
like($out, qr/newest:/, 'and reports the newest backup');

my $target = File::Spec->catdir($ws, 'cli-restore');
($rc, $out) = cli('-c', $conf, 'restore', '-d', $target);
is($rc, 0, 'xtrachain restore exits 0') or diag $out;
ok(-f File::Spec->catfile($target, 'xtrabackup_checkpoints'), 'the restored datadir has checkpoints');

# Restoring twice without --force must be refused, with a clear message.
($rc, $out) = cli('-c', $conf, 'restore', '-d', $target);
is($rc, 1, 'a second restore into the same datadir fails');
like($out, qr/pass --force/, 'and explains why');

($rc, $out) = cli('-c', $conf, 'restore', '-d', $target, '--force');
is($rc, 0, 'unless --force is given') or diag $out;

# Restore point in time, the way the README documents it.
my $at_target = File::Spec->catdir($ws, 'cli-restore-at');
($rc, $out) = cli('-c', $conf, 'restore', '--at', 'now', '-d', $at_target);
is($rc, 0, "xtrachain restore --at 'now' exits 0") or diag $out;
like($out, qr/nearest backup is/, 'and says which backup it chose');

# Usage errors are exit code 2, failures are 1.
($rc, $out) = cli('nonsense');
is($rc, 2, 'an unknown command exits 2');
like($out, qr/unknown command/, 'and says so');

($rc, $out) = cli('-c', File::Spec->catfile($ws, 'missing.json'), 'list');
is($rc, 2, 'a missing config exits 2');
like($out, qr/config file not found/, 'and names the problem');

($rc, $out) = cli('-c', $conf, 'restore', '--at', 'not-a-date', '-d', $target);
is($rc, 2, 'an unparseable --at exits 2');

done_testing();
