use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace new_backup slurp mock_calls read_json tick quiet);
use Xtrachain::Log ();
use Xtrachain::Run ();

my $ws = workspace();
my $backup = new_backup($ws);
my $root   = $backup->root;

# ---------------------------------------------------------------- full ------

is($backup->take_full, 0, 'a full backup succeeds');

my $entries = $backup->entries;
is(scalar @$entries, 1, 'one backup exists');
my $full = $entries->[0];
is($full->{type}, 'full', 'it is a full backup');
is($full->{meta}{status}, 'ok', 'its status is ok');
ok(-f File::Spec->catfile($full->{dir}, 'manager.json'), 'manager.json was written');
ok(-f File::Spec->catfile($full->{dir}, 'xtrabackup_checkpoints'), 'checkpoints were written');
like(slurp(File::Spec->catfile($full->{dir}, 'xtrabackup_checkpoints')),
    qr/backup_type = full/, 'the checkpoints say full');
cmp_ok($full->{meta}{bytes}, '>', 0, 'its size was recorded');
cmp_ok($full->{meta}{seconds}, '>=', 0, 'its duration was recorded');
ok(defined $full->{checkpoints}{to_lsn}, 'it has a to_lsn');
ok(defined $backup->entry_time($full), 'it has a timestamp for the UI');

# ------------------------------------------------------- incrementals ------

tick();
is($backup->take_incremental, 0, 'an incremental succeeds');

$entries = $backup->entries;
is(scalar @$entries, 2, 'two backups exist');
my $inc = $entries->[1];
is($inc->{type}, 'inc', 'the new one is an incremental');
is($inc->{meta}{status}, 'ok', 'its status is ok');
is($inc->{checkpoints}{from_lsn}, $full->{checkpoints}{to_lsn},
    'the increment starts where the full ended');
is($inc->{meta}{basedir}, $full->{name}, 'it records the backup it built on');

tick();
is($backup->take_incremental, 0, 'a second incremental succeeds');

$entries = $backup->entries;
is(scalar @$entries, 3, 'three backups exist');
my $inc2 = $entries->[2];
is($inc2->{checkpoints}{from_lsn}, $inc->{checkpoints}{to_lsn},
    'the second increment continues the first');
is($inc2->{meta}{basedir}, $inc->{name}, 'and names it as its base');

# ------------------------------------------------------------- chain --------

ok($backup->restorable($inc2), 'the newest backup is restorable');
ok($backup->usable($inc2), 'and can be built on');
is($backup->chain_tip->{name}, $inc2->{name}, 'the chain tip is the newest backup');
is($backup->verify($inc2->{name}), 0, 'the whole chain verifies');
is(scalar @{ $backup->chain_for($inc2->{name}) }, 3, 'the chain has all three backups');
is($backup->list_backups, 0, 'list_backups runs');

is($backup->find($inc->{name})->{name}, $inc->{name}, 'find() locates a backup by name');

# ------------------------------------------------ credentials on disk ------

my @chunks = mock_calls();
cmp_ok(scalar @chunks, '>=', 3, 'the mock xtrabackup was actually called');

my $defaults_log = File::Spec->catfile($ENV{XTRACHAIN_MOCK_STATE}, 'defaults.log');
my @used = -f $defaults_log ? split(/\n/, slurp($defaults_log)) : ();
ok(scalar @used >= 3, 'every backup was handed a --defaults-file');
my @outside = grep { index($_, $ENV{TMPDIR}) != 0 } @used;
is(scalar @outside, 0, 'the option files are written to the temp directory')
    or diag "unexpected paths: @outside";
my @left = grep { -e $_ } @used;
is(scalar @left, 0, 'and every option file is deleted afterwards')
    or diag "left behind: @left";

my @temp = glob(File::Spec->catfile($ENV{TMPDIR}, 'xtrachain-*'));
is(scalar @temp, 0, 'no temporary defaults file is left in the temp directory');

my @password_in_argv = grep { /password=/ } @chunks;
is(scalar @password_in_argv, 0, 'no password ever appears on a command line');

# ------------------------------------------------------------- layout -------

my $meta = read_json(File::Spec->catfile($inc2->{dir}, 'manager.json'));
is($meta->{name}, $inc2->{name}, 'manager.json describes its own backup');
is($meta->{type}, 'inc', 'and records its type');

# ---------------------------------------------- one line per copied file ----

# xtrabackup writes a "Copying" note and then a "Done: Copying" echo for every
# file it copies. The job log keeps the first line and drops the echo, so a
# long chain does not double its log; nothing else is filtered, stderr stays.
my $script = File::Spec->catfile($ENV{TMPDIR}, 'xtrachain-noisy-command');
open my $sfh, '>', $script or die "cannot write $script: $!\n";
print {$sfh} join("\n",
    '#!/bin/sh',
    "echo '[Xtrabackup] Copying a.ibd to ./a.ibd'",
    "echo '[Xtrabackup] Done: Copying a.ibd to ./a.ibd'",
    "echo 'a note on stderr' >&2",
    "echo 'completed OK!'",
    'exit 3',
    ''), "\n";
close $sfh;
chmod 0755, $script;

# ------------------------------------------------------- the backup root ----

# A backup_root outside the packaged default belongs to the operator to create.
# When it cannot be created, say which command does it instead of dying with
# "Permission denied" and no path.
my $blocked = File::Spec->catfile($ws, 'blocked');
open my $blocked_fh, '>', $blocked or die "cannot write $blocked: $!\n";
print {$blocked_fh} "a file, not a directory\n";
close $blocked_fh;

my $stuck = Xtrachain::Backup->new(
    config => XtrachainTest::new_config($ws, backup_root => File::Spec->catfile($blocked, 'backups')),
    log    => Xtrachain::Log->new(file => File::Spec->catfile($ws, 'blocked.log')),
    run    => Xtrachain::Run->new(log => Xtrachain::Log->new(file => File::Spec->catfile($ws, 'blocked.log'))),
);
my $created = eval { $stuck->root; 1 };
ok(!$created, 'a backup root that cannot be created is refused') or diag $@;
like($@, qr/install -d -o xtrachain -g mysql/,
    'with the command that creates it for the service account');

# A datadir this account cannot enter has to say which two commands fix it,
# instead of letting xtrabackup fail with a bare "Permission denied".
my $advice = $backup->datadir_access_advice('/mysql/data');
like($advice, qr/usermod -aG mysql xtrachain/,
    'the datadir advice adds the account to the datadir group');
like($advice, qr{chmod 750 '/mysql/data'},
    'and gives the directory the group permission it needs');
like($advice, qr/systemctl restart xtrachain/,
    'and says the service has to be restarted for the new group');

my $run_log = File::Spec->catfile($ENV{TMPDIR}, 'xtrachain-run.log');
my $run_out = File::Spec->catfile($ENV{TMPDIR}, 'xtrachain-run.out');
my $rc = quiet(sub {
    open my $save, '>&', \*STDOUT or die "cannot dup STDOUT: $!\n";
    open STDOUT, '>', $run_out or die "cannot write $run_out: $!\n";
    my $code = Xtrachain::Run->new(log => Xtrachain::Log->new(file => $run_log))->run($script);
    open STDOUT, '>&', $save or die "cannot restore STDOUT: $!\n";
    return $code;
});

my $printed = -f $run_out ? slurp($run_out) : '';
is($rc, 3, 'run() returns the exit code of the command');
like($printed, qr{\QCopying a.ibd to ./a.ibd\E}, 'the copy line reaches the job log');
unlike($printed, qr/Done: Copying/, 'its Done: echo does not, so each file is logged once');
like($printed, qr/a note on stderr/, 'stderr is in the job log as well');
like($printed, qr/completed OK!/, 'and so is the last line the command printed');

done_testing();
