use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;

use Xtrachain::Activity;
use XtrachainTest qw(workspace);

my $ws  = workspace();
my $dir = File::Spec->catdir($ws, '.xtrachain');
my $log = Xtrachain::Activity->new(dir => $dir);

$log->add(user => 'admin', action => 'delete', detail => 'delete one', job => 'job-1');
$log->add(user => 'admin', action => 'validate', detail => 'validate newest', job => 'job-2');

my $entries = $log->list(10);
is(scalar @$entries, 2, 'two actions are kept');
is($entries->[0]{action}, 'validate', 'the newest action is listed first');
is($entries->[0]{status}, 'started', 'a job action starts as started');
is($entries->[1]{user}, 'admin', 'and it records who did it');

$log->finish('job-1', 'ok');
my ($one) = grep { ($_->{job} // '') eq 'job-1' } @{ $log->list(10) };
ok($one, 'the finished job is still in the log');
is($one->{status}, 'ok', 'and finish records the outcome');

# The log lives in a file, so a second reader sees the same entries.
my $again = Xtrachain::Activity->new(dir => $dir);
is(scalar @{ $again->list(10) }, 2, 'the log survives a reload');

$log->add(user => 'admin', action => 'restore', detail => 'restore into /x') for 1 .. 5;
is(scalar @{ $log->list(3) }, 3, 'list honours its limit');

ok($log->clear, 'clear removes the log');
is(scalar @{ $log->list(10) }, 0, 'and nothing is left');

done_testing();
