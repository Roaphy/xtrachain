use strict;
use warnings;
use FindBin ();
use File::Spec ();
use File::Path qw(make_path);
use Fcntl qw(O_RDWR O_CREAT LOCK_EX LOCK_NB);
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace new_backup mock_path slurp read_json write_json tick);
use Xtrachain::Log ();
use Xtrachain::Jobs ();
use Xtrachain::Schedule ();

# Fail-safe behaviour: checksums, locking, space checks, stale state and the
# rollback of a restore that did not copy all its files.

sub wrapper {
    my ($ws, $name, $body) = @_;
    my $mock = mock_path($ws);
    my $path = File::Spec->catfile($ws, 'bin', $name);
    open my $fh, '>', $path or die "cannot write $path: $!\n";
    print {$fh} "#!/bin/sh\nmock='$mock'\n$body\n";
    close $fh;
    chmod 0755, $path;
    return $path;
}

# ------------------------------------------- manifest and round trip --------

my $ws = workspace();
my $backup = new_backup($ws);
is($backup->take_full, 0, 'a full backup succeeds');
my ($full) = @{ $backup->entries };
my $manifest = $full->{meta}{manifest};
ok(ref $manifest eq 'HASH', 'the backup records a manifest');
is($manifest->{algorithm}, 'sha256', 'the manifest is SHA-256');
like($manifest->{digest}, qr/\A[0-9a-f]{64}\z/, 'and holds one 64-character digest');
cmp_ok($manifest->{files}, '>', 0, 'it covers the backup files');
is($backup->verify($full->{name}), 0, 'verify passes on the new backup');

tick();
is($backup->take_incremental, 0, 'an incremental succeeds');
my @all = @{ $backup->entries };
my $inc = $all[1];
is($backup->verify($inc->{name}), 0, 'the chain verifies with its checksums');

my $target = File::Spec->catdir($ws, 'restored');
is($backup->restore(backup => $inc->{name}, datadir => $target), 0,
    'the chain restores to a new datadir');
like(slurp(File::Spec->catfile($target, 'mock-data.txt')),
    qr/to_lsn=\Q$inc->{checkpoints}{to_lsn}\E/,
    'the restored data ends at the requested backup');

# ----------------------------------------------------- corrupt backup -------

my $ws2 = workspace();
my $b2 = new_backup($ws2);
is($b2->take_full, 0, 'a second workspace gets its full backup');
my ($e2) = @{ $b2->entries };
{
    my $file = File::Spec->catfile($e2->{dir}, 'mock-data.txt');
    open my $fh, '>', $file or die "cannot write $file: $!\n";
    print {$fh} "tampered\n";
    close $fh;
}
isnt($b2->verify($e2->{name}), 0, 'verify fails when a backup file was changed');
my $tgt2 = File::Spec->catdir($ws2, 'restored');
is($b2->restore(backup => $e2->{name}, datadir => $tgt2), 1,
    'restore refuses a backup whose checksum does not match');
ok(!-d $tgt2, 'and nothing was restored');

# A missing file is a checksum mismatch too.
unlink File::Spec->catfile($e2->{dir}, 'mock-data.txt');
isnt($b2->verify($e2->{name}), 0, 'a missing backup file fails verify');

# ------------------------------------------------------------- locking ------

my $ws3 = workspace();
my $b3 = new_backup($ws3);
my $root3 = $b3->root;
{
    my $lock = File::Spec->catfile($root3, '.lock');
    sysopen my $fh, $lock, O_RDWR | O_CREAT, 0600 or die "cannot open $lock: $!\n";
    ok(flock($fh, LOCK_EX | LOCK_NB), 'the test holds the backup lock');
    my $ran = eval { $b3->take_full; 1 };
    ok(!$ran, 'a second backup is refused while the lock is held');
    like($@, qr/already running/, 'and the error says another job is running');
    close $fh;
}
is(scalar @{ $b3->entries }, 0, 'the refused backup left nothing behind');
is($b3->take_full, 0, 'a backup runs once the lock is free');

# ------------------------------------------------------- not enough space ---

my $ws4 = workspace();
my $datadir4 = File::Spec->catdir($ws4, 'datadir');
{
    my $file = File::Spec->catfile($datadir4, 'ibdata1');
    open my $fh, '>', $file or die "cannot write $file: $!\n";
    print {$fh} 'some data that needs room' x 100;
    close $fh;
}
my $b4 = new_backup($ws4);
{
    no warnings 'redefine';
    local *Xtrachain::Backup::free_bytes = sub { 10 };
    my $ran = eval { $b4->take_full; 1 };
    ok(!$ran, 'a backup is refused when the disk has too little room');
    like($@, qr/not enough space/, 'and the error says how much space is missing');
}
is(scalar @{ $b4->entries }, 0, 'the refused backup did not start');

# ------------------------------------------- backup without checkpoints -----

my $ws5 = workspace();
my $nocp = wrapper($ws5, 'xtrabackup-nocp', <<'SH');
rc=0
"$mock" "$@"
rc=$?
t=""
for a in "$@"; do
    case "$a" in --target-dir=*) t="${a#--target-dir=}" ;; esac
done
[ -n "$t" ] && rm -f "$t/xtrabackup_checkpoints"
exit $rc
SH
my $b5 = new_backup($ws5, xtrabackup_bin => $nocp);
is($b5->take_full, 1, 'a backup that leaves no checkpoints reports failure');
my ($e5) = @{ $b5->entries };
is($e5->{meta}{status}, 'failed', 'and it is marked failed, not ok');
is($e5->{meta}{reason}, 'no-checkpoints', 'the reason is recorded');
ok(!$b5->restorable($e5), 'such a backup is not restorable');

# ------------------------------------- failed copy-back rolls the datadir ---

my $ws6 = workspace();
my $failcopy = wrapper($ws6, 'xtrabackup-failcopy', <<'SH');
for a in "$@"; do
    case "$a" in --copy-back) echo 'mock copy-back failure' >&2; exit 1 ;; esac
done
exec "$mock" "$@"
SH
my $b6 = new_backup($ws6, xtrabackup_bin => $failcopy, force => 1);
is($b6->take_full, 0, 'the full backup with the wrapper succeeds');
my ($e6) = @{ $b6->entries };
my $datadir6 = File::Spec->catdir($ws6, 'datadir');
{
    my $file = File::Spec->catfile($datadir6, 'old.txt');
    open my $fh, '>', $file or die "cannot write $file: $!\n";
    print {$fh} "original data\n";
    close $fh;
}
is($b6->restore(backup => $e6->{name}, datadir => $datadir6), 1,
    'a failed copy-back reports failure');
is(slurp(File::Spec->catfile($datadir6, 'old.txt')), "original data\n",
    'the original datadir is put back after a failed copy-back');
my @left = glob("$datadir6.pre-restore-*");
is(scalar @left, 0, 'no preserved copy is left beside the datadir');

# ------------------------------------ a partial copy is a failed restore ----

my $ws7 = workspace();
my $shortcopy = wrapper($ws7, 'xtrabackup-shortcopy', <<'SH');
"$mock" "$@"
rc=$?
for a in "$@"; do
    case "$a" in
        --copy-back) ;;
        --datadir=*) d="${a#--datadir=}" ;;
    esac
done
if [ $rc -eq 0 ] && [ -n "${d:-}" ] && [ -f "$d/ibdata1" ]; then
    rm -f "$d/ibdata1"
fi
exit $rc
SH
my $b7 = new_backup($ws7, xtrabackup_bin => $shortcopy, force => 1);
is($b7->take_full, 0, 'the full backup with the short-copy wrapper succeeds');
my ($e7) = @{ $b7->entries };
my $datadir7 = File::Spec->catdir($ws7, 'datadir');
{
    my $file = File::Spec->catfile($datadir7, 'old.txt');
    open my $fh, '>', $file or die "cannot write $file: $!\n";
    print {$fh} "keep me\n";
    close $fh;
}
is($b7->restore(backup => $e7->{name}, datadir => $datadir7), 1,
    'a restore that copied only part of the backup fails');
is(slurp(File::Spec->catfile($datadir7, 'old.txt')), "keep me\n",
    'and the original datadir is back in place');
my @left7 = glob("$datadir7.pre-restore-*");
is(scalar @left7, 0, 'with no preserved copy left over');

# --------------------------------------------------- stale job state --------

my $ws8 = workspace();
my $jdir = File::Spec->catdir($ws8, 'jobs');
make_path($jdir);
my $now = time;
write_json(File::Spec->catfile($jdir, 'current.json'), {
    id => '20000101-000000-full', kind => 'full', label => 'stale',
    pid => 999999, started => $now - 100, log => '',
});
my $log8 = Xtrachain::Log->new(file => File::Spec->catfile($ws8, 'test.log'));
my $jobs = Xtrachain::Jobs->new(dir => $jdir, log => $log8);
my ($job_id, $job_err) = $jobs->start(kind => 'full', label => 'test',
    code => sub { return 0 });
ok(defined $job_id, 'a stale job record does not block a new job')
    or diag "start failed: " . ($job_err // '?');

# ------------------------------------------------------ atomic state --------

my $ws9 = workspace();
my $b9 = new_backup($ws9);
is($b9->take_full, 0, 'a last workspace gets its backup');
my $root9 = $b9->root;
opendir my $dh, $root9 or die "cannot read $root9: $!\n";
my @tmp = grep { /\.tmp\./ } readdir $dh;
closedir $dh;
is(scalar @tmp, 0, 'no temporary file is left in the backup root');
my $sched = Xtrachain::Schedule->new(
    file => File::Spec->catfile($ws9, 'schedule.json'));
$sched->mark('full', time);
$sched->require_full('test reset');
opendir my $sdh, $ws9 or die "cannot read $ws9: $!\n";
my @stmp = grep { /\.tmp\./ } readdir $sdh;
closedir $sdh;
is(scalar @stmp, 0, 'no temporary file is left in the state directory');
is($sched->full_required, 'test reset', 'the full-required marker was written');

# ------------------------------- copy check with the backup records --------
# Real xtrabackup --copy-back does not copy manager.json, backup-my.cnf and
# xtrabackup_* records, and writes binlog.index again. The copy check compares
# the data files only.
{
    my $ws10 = workspace();
    my $b10  = new_backup($ws10);
    my $src  = File::Spec->catdir($ws10, 'prepared');
    my $dst  = File::Spec->catdir($ws10, 'datadir');
    make_path($src, $dst);
    my $put = sub {
        my ($path, $text) = @_;
        open my $fh, '>', $path or die "cannot write $path: $!\n";
        print {$fh} $text;
        close $fh;
    };
    for my $name (qw(manager.json backup-my.cnf binlog.index xtrabackup_binlog_info
                     xtrabackup_checkpoints xtrabackup_info xtrabackup_logfile
                     xtrabackup_tablespaces)) {
        $put->(File::Spec->catfile($src, $name), "source $name\n");
    }
    for my $name (qw(ibdata1 users.ibd)) {
        $put->(File::Spec->catfile($src, $name), "data $name\n");
        $put->(File::Spec->catfile($dst, $name), "data $name\n");
    }
    $put->(File::Spec->catfile($dst, 'binlog.index'), "written again\n");
    my ($bad, $checked) = $b10->verify_copy($src, $dst);
    is_deeply($bad, [], 'a copy without the backup records and binlog index passes');
    is($checked, 2, 'only the data files are checked');
    $put->(File::Spec->catfile($dst, 'ibdata1'), "changed\n");
    ($bad, $checked) = $b10->verify_copy($src, $dst);
    is_deeply($bad, ['ibdata1'], 'a changed data file still fails the copy check');
}

done_testing();
