use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace new_backup slurp tick);

# A failed run leaves an almost empty directory behind. It must never become the
# base of the next increment and never be offered as a restore point: that is
# exactly the bug that silently killed a live chain.
my $ws = workspace();
my $backup = new_backup($ws);

is($backup->take_full, 0, 'the full backup succeeds');
my ($full) = @{ $backup->entries };
my $full_name = $full->{name};

{
    local $ENV{XTRACHAIN_MOCK_FAIL} = '1';
    is($backup->take_incremental, 1, 'a failing incremental reports failure');
}

my $entries = $backup->entries;
is(scalar @$entries, 2, 'the failed run left a directory behind');
my $failed = $entries->[1];
is($failed->{meta}{status}, 'failed', 'and it is marked failed');

ok(!$backup->restorable($failed), 'a failed backup is not restorable');
ok(!$backup->usable($failed), 'a failed backup cannot seed the next increment');
is($backup->chain_tip->{name}, $full_name, 'the chain keeps using the last good backup');

my ($nearest) = $backup->nearest_to(time);
is($nearest->{name}, $full_name, 'a failed run is never the nearest restore point');

# The next incremental goes back to the last good base instead of dying or
# building on the empty directory.
tick();
is($backup->take_incremental, 0, 'the next incremental succeeds');

$entries = $backup->entries;
is(scalar @$entries, 3, 'a third directory exists');
is($entries->[2]{meta}{status}, 'ok', 'the new incremental is ok');
is($entries->[2]{meta}{basedir}, $full_name, 'it was based on the last good backup');
is($entries->[2]{checkpoints}{from_lsn}, $full->{checkpoints}{to_lsn},
    'so the LSN chain is continuous again');
is($backup->verify($entries->[2]{name}), 0, 'the chain verifies after recovering');

# A failed run carried no data, so the chain must leave it out rather than try
# to prepare an empty directory.
is(scalar @{ $backup->chain_for($entries->[2]{name}) }, 2,
    'the restored chain skips the failed run');

my $after = File::Spec->catdir($ws, 'restored-after-failure');
is($backup->restore(backup => $entries->[2]{name}, datadir => $after), 0,
    'the newest incremental restores with a failed run in between');
like(slurp(File::Spec->catfile($after, 'xtrabackup_checkpoints')), qr/full-prepared/,
    'and the result is a prepared datadir');

my $refused = !eval {
    $backup->restore(backup => $failed->{name}, datadir => File::Spec->catdir($ws, 'never'));
    1;
};
ok($refused, 'restoring a failed backup is refused');
like($@, qr/did not finish/, 'and the error says why');

# ------------------------------------------------- a prepared base is done --

my $ws2 = workspace();
my $other = new_backup($ws2);
is($other->take_full, 0, 'a second workspace gets its full backup');
my ($only) = @{ $other->entries };

is($other->prepare($only->{name}), 0, 'prepare in place succeeds');
like(slurp(File::Spec->catfile($only->{dir}, 'xtrabackup_checkpoints')),
    qr/backup_type = full-prepared/, 'the base is now prepared');
ok(!$other->usable($other->entries->[0]), 'a prepared base is not usable');
ok($other->restorable($other->entries->[0]), 'but it is still restorable');

my $died = !eval { $other->take_incremental; 1 };
ok($died, 'an incremental refuses a prepared chain');
like($@, qr/no full backup found/, 'and says why');

# ------------------------------------ a failed full does not head the chain --

my $ws3  = workspace();
my $last = new_backup($ws3);

is($last->take_full, 0, 'a first full backup succeeds');
tick();
{
    local $ENV{XTRACHAIN_MOCK_FAIL} = '1';
    is($last->take_full, 1, 'a failing full backup reports failure');
}
tick();
my $error = '';
eval { $last->take_incremental; 1 } or $error = $@;
like($error, qr/a full backup must come first/,
    'an increment after a failed full is refused');

# A full that finishes after the failure starts a clean chain.
tick();
is($last->take_full, 0, 'the next full backup succeeds');
tick();
is($last->take_incremental, 0, 'an increment runs again after it');

my $all = $last->entries;
is(scalar @$all, 4, 'two fulls, the failed one and one increment exist');
is($all->[3]{meta}{basedir}, $all->[2]{name},
    'the increment built on the full that finished after the failure');

my $chain = $last->chain_for($all->[3]{name});
is(scalar @$chain, 2, 'the chain starts at that full');
is($chain->[0]{name}, $all->[2]{name}, 'and not at the failed one');
is($last->verify($all->[3]{name}), 0, 'so the chain verifies');

done_testing();
