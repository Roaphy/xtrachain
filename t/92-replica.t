use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace new_backup new_config);

# ---------------------------------------------------------------- the key ----

{
    my $ws = workspace();

    is(new_config($ws)->replica_mode, 'auto', 'replica defaults to auto');
    is(new_config(workspace(), replica => 'on')->replica_mode, 'on',
        'on is accepted');
    is(new_config(workspace(), replica => 'OFF')->replica_mode, 'off',
        'off is accepted in any case');

    eval { new_config(workspace(), replica => 'yes') };
    like($@, qr/replica must be one of auto, on or off/,
        'a value that is not auto, on or off is refused');
}

# ------------------------------------------------------------- the backup ----

{
    my $backup = new_backup(workspace(), replica => 'on');
    is($backup->replica_info->{on}, 1, 'a forced replica counts as one');
    is($backup->take_full, 0, 'a full backup on a replica succeeds');

    my $entries = $backup->entries;
    is(scalar @$entries, 1, 'one backup exists');
    ok($entries->[0]{meta}{slave_info},
        'manager.json says the backup holds the source position');
}

{
    my $backup = new_backup(workspace(), replica => 'off');
    is($backup->replica_info->{on}, 0, 'off is not a replica');
    is($backup->take_full, 0, 'a full backup still succeeds');

    my $entries = $backup->entries;
    ok(!$entries->[0]{meta}{slave_info}, 'no slave_info in manager.json');
}

# A relay log in the datadir is the check that needs no MySQL client.
{
    my $ws = workspace();
    my $backup = new_backup($ws);
    ok(!$backup->replica_info->{on}, 'an empty datadir is not a replica');

    my $index = File::Spec->catfile($backup->config->datadir,
        'xbm-db-test-relay-bin.index');
    open my $fh, '>', $index or die "cannot write $index: $!";
    print {$fh} "./xbm-db-test-relay-bin.000002\n";
    close $fh;

    my $info = $backup->replica_info;
    ok($info->{on}, 'a relay log index makes it a replica');
    like($info->{why}, qr/relay log/, 'the reason names the relay log');
}

done_testing();
