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

# A restore ends the chain: the marker forces a full backup next.
$schedule->mark('inc', $t0 + 6000);
is($schedule->full_required, undef, 'no full is required normally');

$schedule->require_full('restored 20261205-120000-inc');
like($schedule->full_required, qr/restored/, 'the marker records why a full is needed');
is($schedule->due($every, $t0 + 6100), 'full', 'a full is due whatever the intervals say');

$schedule->mark('full', $t0 + 6200);
is($schedule->full_required, undef, 'taking a full clears the marker');
is($schedule->due($every, $t0 + 7000), 'inc', 'and incrementals resume');

# The marker is on disk, so it survives a restart of the tool.
$schedule->require_full('restored again');
my $again = Xtrachain::Schedule->new(file => $file);
like($again->full_required, qr/restored again/, 'the reason is read back after a reload');
is($again->due($every, $t0 + 7300), 'full', 'and the reloaded schedule still wants a full');
$again->clear_full_required;
is($again->full_required, undef, 'the marker can be cleared');

done_testing();
