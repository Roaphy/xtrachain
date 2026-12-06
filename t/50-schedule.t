use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use Xtrachain::Schedule;
use XtrachainTest qw(workspace read_json);

my $ws   = workspace();
my $file = File::Spec->catfile($ws, 'schedule.json');

my $schedule = Xtrachain::Schedule->new(file => $file);
my $every    = { enabled => 1, inc_every_minutes => 15, full_every_days => 1 };

my $t0 = 1_700_000_000;

is($schedule->due($every, $t0), 'full', 'with no history the first job is a full backup');
is($schedule->due({ %$every, enabled => 0 }, $t0), undef, 'a paused schedule never runs');

$schedule->mark('full', $t0);
is($schedule->due($every, $t0 + 60), undef, 'nothing is due right after a full');
is($schedule->due($every, $t0 + 900), 'inc', 'an incremental is due after 15 minutes');
is($schedule->next_inc_at($every), $t0 + 900, 'the next incremental time is predictable');
is($schedule->next_full_at($every), $t0 + 86400, 'and so is the next full');

$schedule->mark('inc', $t0 + 900);
is($schedule->due($every, $t0 + 1200), undef, 'the schedule waits again after an incremental');

is($schedule->due($every, $t0 + 86400), 'full', 'a full is due after a day');
$schedule->mark('full', $t0 + 86400);
is($schedule->due($every, $t0 + 86400 + 900), 'inc', 'then incrementals again');

is($schedule->next_inc_at({ %$every, inc_every_minutes => 0 }), undef,
    'no incremental interval means no countdown');

# A failed backup backs off instead of retrying on every tick.
$schedule->mark_failed($t0 + 2000);
is($schedule->due($every, $t0 + 2100), undef, 'a failed backup blocks the next attempt');
is($schedule->due($every, $t0 + 2000 + 301), 'inc', 'and it retries after five minutes');

# The state survives a restart, which is what the scheduler relies on.
$schedule->mark('inc', $t0 + 5000);
my $reloaded = Xtrachain::Schedule->new(file => $file);
is($reloaded->data->{last_inc}, $t0 + 5000, 'last_inc survives a reload');
is($reloaded->data->{last_full}, $t0 + 86400, 'last_full too');
is($reloaded->due($every, $t0 + 5000 + 901), 'inc', 'and the reloaded state still schedules');

my $empty = Xtrachain::Schedule->new(file => File::Spec->catfile($ws, 'never-written.json'));
is_deeply($empty->data, {}, 'a missing state file starts empty');

done_testing();
