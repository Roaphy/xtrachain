use strict;
use warnings;
use FindBin ();
use File::Path ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;

use Xtrachain::Backup;
use Xtrachain::Config;
use Xtrachain::Log;
use Xtrachain::Run;
use Xtrachain::Server;
use XtrachainTest qw(workspace new_config write_json);

# The UI reads its rows from Xtrachain::Server::state, so build one directly:
# no port and no jobs, just the state of one backup root.
my $ws     = workspace();
my $config = new_config($ws);
my $log    = Xtrachain::Log->new(file => $config->log_file, level => 'error');
my $assets = File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'assets');

my $server = Xtrachain::Server->new(
    config  => $config,
    log     => $log,
    assets  => $assets,
    version => 'test',
);

sub row_named {
    my ($state, $name) = @_;
    my ($row) = grep { $_->{name} eq $name } @{ $state->{backups} || [] };
    return $row;
}

# ------------------------------------------------ what the status says ----

my $name = '20260101-000000-full';
my $dir  = File::Spec->catdir($config->backup_root, $name);
File::Path::make_path($dir);    # xtrabackup has started, manager.json is not written yet

my $state = $server->state;
ok(row_named($state, $name), 'a directory without manager.json is still listed');
is(row_named($state, $name)->{status}, 'incomplete',
    'a backup no job is writing any more is incomplete, not unknown');
unlike(scalar(join ' ', map { $_->{status} } @{ $state->{backups} }), qr/unknown/,
    'no row says unknown');

# The job that names this directory is alive, so the row is being written now.
$server->{jobs}{current} = {
    id      => $name,
    kind    => 'full',
    label   => 'full backup',
    pid     => $$,
    started => time,
    log     => '',
};
my $live = row_named($server->state, $name);
is($live->{status}, 'running', 'the backup whose job is running is marked running');
ok(defined $live->{started_at},
    'a running backup reports a start from its name, so its row can count up');
ok(!defined $live->{finished_at}, 'and no finish time yet');
ok(!defined $live->{seconds}, 'and no recorded duration');

delete $server->{jobs}{current};

# A failed backup says so from its own metadata, not from the job list.
write_json(File::Spec->catfile($dir, 'manager.json'), {
    name => $name, type => 'full', status => 'failed', exit => 1,
});
is(row_named($server->state, $name)->{status}, 'failed',
    'a backup that recorded a failure keeps saying failed');

# ------------------------------------------------ how long a backup took ----

# A finished backup records both epochs, so the row can show an exact duration.
my $timed     = '20260103-000000-full';
my $timed_dir = File::Spec->catdir($config->backup_root, $timed);
File::Path::make_path($timed_dir);
write_json(File::Spec->catfile($timed_dir, 'manager.json'), {
    name       => $timed,
    type       => 'full',
    status     => 'ok',
    started_at  => 1767225600,
    finished_at => 1767225720,
    seconds    => 120,
});
my $timed_row = row_named($server->state, $timed);
is($timed_row->{started_at}, 1767225600, 'a finished backup reports when it started');
is($timed_row->{finished_at}, 1767225720, 'and when it finished');
is($timed_row->{seconds}, 120, 'so the row has a duration to show');

# A backup from before the epochs were stored has only its own count. Keep that
# number, and still derive a start from the name, so the UI never prints NaN.
my $older     = '20260104-000000-full';
my $older_dir = File::Spec->catdir($config->backup_root, $older);
File::Path::make_path($older_dir);
write_json(File::Spec->catfile($older_dir, 'manager.json'), {
    name => $older, type => 'full', status => 'ok', seconds => 95,
});
my $older_row = row_named($server->state, $older);
is($older_row->{seconds}, 95, 'a backup with only a recorded count keeps it');
ok(defined $older_row->{started_at}, 'and gets a start from its directory name');
ok(!defined $older_row->{finished_at}, 'with no finish time to contradict it');

# Nothing recorded at all: the column says — instead of inventing a number.
my $untimed     = '20260105-000000-full';
my $untimed_dir = File::Spec->catdir($config->backup_root, $untimed);
File::Path::make_path($untimed_dir);
write_json(File::Spec->catfile($untimed_dir, 'manager.json'),
    { name => $untimed, type => 'full', status => 'ok' });
ok(!defined row_named($server->state, $untimed)->{seconds},
    'a backup with no timing has no duration to show');

# A first use has no MySQL password, so the UI must ask for one before it lets
# any job start; MYSQL_PWD in the environment counts as configured.
is($server->state->{needs_mysql_password}, 1,
    'a config with no MySQL password asks for one');
{
    local $ENV{MYSQL_PWD} = 'from-the-environment';
    is($server->state->{needs_mysql_password}, 0,
        'MYSQL_PWD counts as the password being there');
}

# ----------------------------------------------------- staging and state ----

my $other_root = File::Spec->catdir($ws, 'backups2');
my $other = Xtrachain::Config->new({ backup_root => $other_root }, $config->path);

is($other->stage_root, File::Spec->catdir($other_root, '.stage'),
    'stage_root follows a new backup_root');
is($other->state_dir, File::Spec->catdir($other_root, '.xtrachain'),
    'and so does state_dir, which holds the UI password');
is($other->stage_root_set, 0, 'neither counts as chosen by the operator');

my $pinned = Xtrachain::Config->new(
    { backup_root => $other_root, stage_root => '/var/tmp/xtrachain-stage' },
    $config->path,
);
is($pinned->stage_root, '/var/tmp/xtrachain-stage',
    'a staging directory that was typed in is kept');
is($pinned->stage_root_set, 1, 'and reported as chosen');

my $defaulted = Xtrachain::Config->new(
    { backup_root => $other_root, stage_root => File::Spec->catdir($other_root, '.stage') },
    $config->path,
);
is($defaulted->stage_root_set, 0, 'a value equal to the default is stored as unset');

# ------------------------------------------------------- retention policy ----

is($other->keep_full, 7, 'the default count keeps seven full chains');
is($other->max_age_days, 30, 'the default age drops a chain after thirty days');

# The test config sets retention itself; a config without one shows the
# defaults in the form, not two empty fields.
my $defaults = Xtrachain::Server->new(
    config  => $other,
    log     => $log,
    assets  => $assets,
    version => 'test',
);
my $shown = $defaults->state->{config}{retention};
is($shown->{full_backups}, 7, 'the state reports the default count, not an empty field');
is($shown->{max_age_days}, 30, 'and the default age');

for my $bad ({ full_backups => 0 }, { max_age_days => 0 }) {
    my ($key) = keys %$bad;
    my $ok = eval {
        Xtrachain::Config->new({ backup_root => $other_root, retention => $bad },
            $config->path);
        1;
    };
    ok(!$ok, "retention.$key 0 is refused instead of deleting everything");
}

# ------------------------------------------------- deleting one backup ----

my $root = $config->backup_root;
my $full = '20260102-000000-full';
my $inc  = '20260102-010000-inc';
for my $pair ([$full, 'full'], [$inc, 'inc']) {
    my ($entry, $type) = @$pair;
    my $path = File::Spec->catdir($root, $entry);
    File::Path::make_path($path);
    write_json(File::Spec->catfile($path, 'manager.json'),
        { name => $entry, type => $type, status => 'ok' });
}

my $backup = Xtrachain::Backup->new(
    config => $config,
    log    => $log,
    run    => Xtrachain::Run->new(log => $log),
);

isnt($backup->delete_backup($full), 0,
    'a full backup that later increments were taken from is refused');
ok(-d File::Spec->catdir($root, $full), 'and its directory is untouched');

is($backup->delete_backup($inc), 0, 'the newest increment can be deleted');
ok(!-d File::Spec->catdir($root, $inc), 'and its directory is gone');

is($backup->delete_backup($full), 0, 'afterwards the full backup can be deleted');
ok(!-d File::Spec->catdir($root, $full), 'and it is gone too');

isnt($backup->delete_backup('20990101-000000-full'), 0,
    'deleting a name that does not exist fails instead of succeeding quietly');

# ------------------------------------------------ the old log directory ----

# An upgraded host keeps its config, and an old default put the log in a
# directory with the old name. The next start has to move it, or the service
# keeps writing there for ever.
# The paths live under the workspace, not under /var/log: a test must not need
# root to create the directory the migration is about to write into.
my $old_dir = File::Spec->catdir($ws, 'xbm');
my $old_log = File::Spec->catfile($old_dir, 'xbm.log');
my $new_log = File::Spec->catfile($ws, 'xtrachain', 'xtrachain.log');
File::Path::make_path($old_dir);
open my $old_fh, '>', $old_log or die "$old_log: $!";
print $old_fh "an old log line\n";
close $old_fh;

my $legacy_conf = File::Spec->catfile($ws, 'legacy.json');
write_json($legacy_conf, {
    xtrabackup_bin => $config->xtrabackup_bin,
    backup_root    => $config->backup_root,
    datadir        => $config->datadir,
    log_file       => $old_log,
});

my $legacy = Xtrachain::Config->load($legacy_conf);
{
    local $SIG{__WARN__} = sub { };
    is($legacy->migrate_legacy, 1, 'a log path under the old name is migrated');
}
is($legacy->log_file, $new_log, 'to the current log path');
ok(-f $new_log, 'the log file itself is moved, not just the setting');
ok(!-d $old_dir, 'and the directory that only held it is gone');
is(Xtrachain::Config->load($legacy_conf)->log_file, $new_log,
    'and the config file is rewritten');

is($legacy->migrate_legacy, 0, 'a second run has nothing left to migrate');

done_testing();
