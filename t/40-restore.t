use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace new_backup slurp read_json write_json tick);

my $ws = workspace();
my $backup = new_backup($ws);

is($backup->take_full, 0, 'full backup');
tick();
is($backup->take_incremental, 0, 'incremental backup');

my $entries = $backup->entries;
my ($full, $inc) = @$entries;

# ---------------------------------------------------- restore by name ------

my $target = File::Spec->catdir($ws, 'restored');

is($backup->restore(backup => $inc->{name}, datadir => $target), 0,
    'restoring the incremental into an empty datadir succeeds');

my $checkpoints = slurp(File::Spec->catfile($target, 'xtrabackup_checkpoints'));
like($checkpoints, qr/backup_type = full-prepared/, 'the restored data is prepared');
like($checkpoints, qr/to_lsn = \Q$inc->{checkpoints}{to_lsn}\E/,
    'the restored datadir ends at the backup that was asked for');
like(slurp(File::Spec->catfile($target, 'mock-data.txt')),
    qr/\Q$inc->{checkpoints}{to_lsn}\E/, 'the increment was applied, not just the full');

# ------------------------------------------ the live chain is untouched ----

like(slurp(File::Spec->catfile($full->{dir}, 'xtrabackup_checkpoints')),
    qr/backup_type = full\n/, 'the live full backup is still unprepared');
like(slurp(File::Spec->catfile($inc->{dir}, 'xtrabackup_checkpoints')),
    qr/backup_type = incremental/, 'the live incremental is still unprepared');

my $stage = File::Spec->catdir($ws, 'backups', '.stage');
opendir my $dh, $stage or die "cannot read $stage: $!\n";
my @staged = grep { $_ ne '.' && $_ ne '..' } readdir $dh;
closedir $dh;
is(scalar @staged, 0, 'the staged copy was removed');

# -------------------------------------------------- guarding the target ----

my $refused = !eval { $backup->restore(backup => $inc->{name}, datadir => $target); 1 };
ok($refused, 'a restore into a non-empty datadir is refused');
like($@, qr/pass --force/, 'and the error explains how to proceed');

my $forcing = new_backup($ws, force => 1);
is($forcing->restore(backup => $inc->{name}, datadir => $target), 0,
    'with force the same restore goes through');

# ----------------------------------------------- restore point in time -----

# Pin the recorded times so the choice is not a race against the clock.
my $t0 = 1_700_000_000;
for my $pair ([$full, $t0], [$inc, $t0 + 600]) {
    my ($entry, $when) = @$pair;
    my $file = File::Spec->catfile($entry->{dir}, 'manager.json');
    my $meta = read_json($file);
    $meta->{finished_at} = $when;
    $meta->{started_at}  = $when;
    write_json($file, $meta);
}

$backup = new_backup($ws);
($full, $inc) = @{ $backup->entries };

my ($picked, $delta) = $backup->nearest_to($t0 + 300);
is($picked->{name}, $full->{name}, 'on a tie the earlier backup wins');
is($delta, -300, 'and the reported distance is signed');

($picked) = $backup->nearest_to($t0 + 500);
is($picked->{name}, $inc->{name}, 'the closer backup wins when it is not a tie');

($picked) = $backup->nearest_to($t0 - 5000);
is($picked->{name}, $full->{name}, 'a moment before every backup picks the oldest');

($picked) = $backup->nearest_to($t0 + 5000);
is($picked->{name}, $inc->{name}, 'a moment after every backup picks the newest');

my $at_target = File::Spec->catdir($ws, 'restored-at');
is($backup->restore(at => $t0 + 500, datadir => $at_target), 0,
    'restoring at a moment succeeds');
like(slurp(File::Spec->catfile($at_target, 'xtrabackup_checkpoints')),
    qr/to_lsn = \Q$inc->{checkpoints}{to_lsn}\E/, 'and restores the nearest backup');

# ---------------------------------------- a broken chain is not restored ---

my $broken = slurp(File::Spec->catfile($inc->{dir}, 'xtrabackup_checkpoints'));
(my $tampered = $broken) =~ s/from_lsn = \d+/from_lsn = 999999/;
open my $out, '>', File::Spec->catfile($inc->{dir}, 'xtrabackup_checkpoints')
    or die "cannot write the tampered checkpoints: $!\n";
print {$out} $tampered;
close $out;

is($backup->verify($inc->{name}), 1, 'a gap in the chain fails verification');

my $clean = File::Spec->catdir($ws, 'restored-broken');
is($backup->restore(backup => $inc->{name}, verify => 1, datadir => $clean), 1,
    'a restore with checks enabled refuses a chain that does not verify');
ok(!-e File::Spec->catfile($clean, 'xtrabackup_checkpoints'),
    'and nothing was written into the target');

done_testing();
