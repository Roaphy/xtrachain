use strict;
use warnings;
use Cwd ();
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

# A restore copies a whole datadir: it may only land under restore_roots.
my $outside = File::Spec->catdir(File::Spec->rootdir(), 'xtrachain-not-allowed-' . $$);
my $bounded = !eval {
    new_backup($ws, force => 1)->restore(backup => $inc->{name}, datadir => $outside);
    1;
};
ok($bounded, 'a restore outside restore_roots is refused');
like($@, qr/restore_roots/, 'and the error names the setting to change');
ok(!-e $outside, 'nothing was created there');

# ------------------------------- restarting MySQL and resetting the chain ----

my $ws2     = workspace();
my $restart = File::Spec->catfile($ws2, 'restarted.txt');
my $fresh   = new_backup($ws2,
    mysql_restart_command => ['/bin/sh', '-c', "echo restarted >> '$restart'"]);

is($fresh->take_full, 0, 'a full backup on the restart workspace');
tick();
is($fresh->take_incremental, 0, 'and an incremental');

is($fresh->chain_state->full_required, undef, 'no full backup is required before a restore');

my ($newest) = reverse @{ $fresh->entries };
is($fresh->restore(backup => $newest->{name},
                   datadir => File::Spec->catdir($ws2, 'restored')), 0,
    'the restore succeeds');

ok(-f $restart, 'the configured restart command ran');
is(slurp($restart), "restarted\n", 'exactly once');

like($fresh->chain_state->full_required, qr/restored/, 'the chain is marked as reset by the restore');
is($fresh->chain_state->due($fresh->config->schedule), 'full',
    'so the scheduler asks for a full backup next');

my $refused_inc = !eval { $fresh->take_incremental; 1 };
ok($refused_inc, 'an incremental is refused after a restore');
like($@, qr/take a full backup first/, 'and says what to do');

is($fresh->take_full, 0, 'a full backup is taken');
is($fresh->chain_state->full_required, undef, 'which clears the reset');
tick();
is($fresh->take_incremental, 0, 'and incrementals work again');

# A restart that fails must not be reported as a clean restore.
my $ws3    = workspace();
my $broken = new_backup($ws3, mysql_restart_command => ['/bin/false']);
is($broken->take_full, 0, 'a full backup on the third workspace');
my $broken_target = File::Spec->catdir($ws3, 'restored');
my ($only) = @{ $broken->entries };

is($broken->restore(backup => $only->{name}, datadir => $broken_target), 1,
    'a restore whose restart fails is reported as failed');
ok(-f File::Spec->catfile($broken_target, 'xtrabackup_checkpoints'),
    'even though the data was copied back');

# Restart can be turned off for a single restore.
my $ws4   = workspace();
my $quiet = new_backup($ws4, mysql_restart_command => ['/bin/sh', '-c', 'exit 0']);
is($quiet->take_full, 0, 'a full backup on the fourth workspace');
my ($sole) = @{ $quiet->entries };
is($quiet->restore(backup => $sole->{name}, datadir => File::Spec->catdir($ws4, 'restored'),
                   restart => 0), 0, 'restart can be turned off for one restore');

# Cleaning the staged copy returns to the old working directory, which dies
# when that directory is gone: the data is already back, so it must not fail.
my $ws5  = workspace();
my $cwd  = new_backup($ws5);
is($cwd->take_full, 0, 'a full backup on the fifth workspace');

my $gone = File::Spec->catdir($ws5, 'gone');
mkdir $gone or die "mkdir $gone: $!";
my $here  = Cwd::getcwd();
my $moved = chdir($gone) ? rmdir($gone) : 0;

if ($moved) {
    my ($only_full) = reverse @{ $cwd->entries };
    my $rc = $cwd->restore(backup => $only_full->{name},
                           datadir => File::Spec->catdir($ws5, 'restored'));
    is($rc, 0, 'a restore still succeeds when its working directory was removed');
    chdir($here) or die "chdir $here: $!";
} else {
    chdir($here);
    pass('this platform keeps the working directory around');
}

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

my $broken_cp = slurp(File::Spec->catfile($inc->{dir}, 'xtrabackup_checkpoints'));
(my $tampered = $broken_cp) =~ s/from_lsn = \d+/from_lsn = 999999/;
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

# ---------------------------------------- swapping the live datadir -------
# On a real host the directory above the datadir belongs to root, so the rename
# a restore needs is refused to the service account; validation passed and the
# restore died at exactly that step. The packaged helper does that one move.

my $helper = File::Spec->catfile($FindBin::Bin, File::Spec->updir(),
                                 'packaging', 'xtrachain-datadir');

if ($^O =~ /MSWin32|cygwin|msys/i) {
    ok(1, 'the datadir swap is tested on a POSIX host');
} else {
    ok(-f $helper, 'the package ships the datadir helper');

    # The helper's own guard rails, before anything uses it.
    my $root_rc = system('sh', $helper, 'move-aside', '/');
    is($root_rc >> 8, 2, 'the helper refuses to move the root directory');
    my $rel_rc = system('sh', $helper, 'move-aside', 'relative/dir');
    is($rel_rc >> 8, 2, 'the helper refuses a relative path');
    my $arg_rc = system('sh', $helper, 'move-aside');
    isnt($arg_rc, 0, 'the helper wants an action and a datadir');

    # The second privileged step: the restored files go back to their owner.
    my $bad_owner = system('sh', $helper, 'chown', $ws, 'root; id');
    is($bad_owner >> 8, 2, 'the helper refuses an owner that is not a plain user:group');
    my $bad_target = system('sh', $helper, 'chown', '/etc', 'mysql:mysql');
    is($bad_target >> 8, 2, 'the helper refuses to chown a system directory');
    my $no_owner = system('sh', $helper, 'chown', $ws);
    isnt($no_owner, 0, 'chown wants both a datadir and an owner');

    # A directory it is allowed to move, under a parent this account owns.
    my $home = File::Spec->catdir($ws, 'swap');
    mkdir $home or die "cannot create $home: $!\n";
    my $live = File::Spec->catdir($home, 'mysql');
    mkdir $live or die "cannot create $live: $!\n";
    open my $data, '>', File::Spec->catfile($live, 'ibdata1')
        or die "cannot write the fake datadir: $!\n";
    print {$data} "pages\n";
    close $data;

    my $out = `sh "$helper" move-aside "$live" 2>&1`;
    is($? >> 8, 0, 'the helper moves a datadir it is pointed at') or diag $out;
    chomp $out;
    ok(-d $out, 'and prints where the old datadir went');
    ok(-e File::Spec->catfile($out, 'ibdata1'), 'with the data inside it');
    ok(-d $live, 'and an empty datadir back in its place');

    opendir my $fresh_dh, $live or die "cannot read $live: $!\n";
    my @fresh = grep { $_ ne '.' && $_ ne '..' } readdir $fresh_dh;
    closedir $fresh_dh;
    is(scalar @fresh, 0, 'which is empty, as --copy-back needs');

    # Now the restore path: a datadir whose parent this account cannot write to
    # cannot be renamed, so the helper has to be used.
    # Root may rename a directory inside a read-only parent, so the branch
    # this block tests -- the helper does the move -- never runs for uid 0.
    # The packaged service runs as a normal account, and there it runs.
    SKIP: {
        skip 'as root the rename never fails, so the helper is never used', 6
            if $> == 0;

        my $locked = File::Spec->catdir($ws, 'locked');
        mkdir $locked or die "cannot create $locked: $!\n";
        my $kept_dir = File::Spec->catdir($locked, 'mysql');
        mkdir $kept_dir or die "cannot create $kept_dir: $!\n";
        open my $old, '>', File::Spec->catfile($kept_dir, 'ibdata1')
            or die "cannot write the fake datadir: $!\n";
        print {$old} "old pages\n";
        close $old;
        chmod 0555, $locked or die "cannot lock $locked: $!\n";

        # A stand-in for the packaged helper: only root could really move a datadir
        # out of a root-owned parent, so the double reports where it put it and the
        # test checks that the restore asked it and used its answer.
        my $aside  = File::Spec->catdir($ws, 'aside');
        my $marker = File::Spec->catfile($ws, 'helper-was-called');
        my $double = File::Spec->catfile($ws, 'datadir-helper-double.sh');
        open my $dh, '>', $double or die "cannot write $double: $!\n";
        print {$dh} "#!/bin/sh\n",
            "set -eu\n",
            "[ \"\$1\" = 'move-aside' ] || exit 2\n",
            ": > '$marker'\n",
            "mkdir -p '$aside'\n",
            "printf '%s\\n' '$aside'\n";
        close $dh;
        chmod 0755, $double or die "cannot make $double executable: $!\n";

        local $ENV{XTRACHAIN_DATADIR_HELPER} = $double;
        local $ENV{XTRACHAIN_SUDO} = '';

        my $swapping = new_backup($ws, force => 1);
        my $swapped = eval { $swapping->preserve_datadir($kept_dir) };
        is($@, '', 'a datadir this account cannot rename does not stop the restore')
            or diag $@;
        is($swapped, $aside, 'the restore uses the path the helper reported');
        ok(-e $marker, 'and the helper really was called');
        ok(-d $kept_dir, 'the datadir itself is left for the helper to deal with');

        # Without a helper there is nothing to pretend: say so, and say what to do.
        open my $again, '>', File::Spec->catfile($kept_dir, 'ibdata1')
            or die "cannot fill the fake datadir: $!\n";
        print {$again} "new pages\n";
        close $again;
        unlink $marker;
        local $ENV{XTRACHAIN_DATADIR_HELPER} = File::Spec->catfile($ws, 'no-such-helper');
        my $stuck = eval { $swapping->preserve_datadir($kept_dir); 1 };
        ok(!$stuck, 'without the helper the restore refuses to go on');
        like($@, qr/sudoers\.d\/xtrachain/, 'and names the sudoers file to fix');
        like($@, qr/move it yourself/, 'and how to finish by hand');
        like($@, qr{/no-such-helper}, 'and the helper path it looked for');

        chmod 0755, $locked;
    }

}

done_testing();

