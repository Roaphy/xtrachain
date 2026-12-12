use strict;
use warnings;
use FindBin ();
use File::Spec ();
use File::Path ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace new_backup tick write_json);

# ------------------------------------- a failed full needs a new full -------

{
    my $ws     = workspace();
    my $backup = new_backup($ws);

    is($backup->take_full, 0, 'the first full backup succeeds');
    tick();
    is($backup->take_incremental, 0, 'its increment succeeds');

    {
        local $ENV{XTRACHAIN_MOCK_FAIL}      = '1';
        local $ENV{XTRACHAIN_MOCK_FAIL_KIND} = 'full';
        tick();
        is($backup->take_full, 1, 'the second full backup fails');
    }

    ok(!defined $backup->chain_state->full_required,
        'a failed full does not ask for a full backup');

    tick();
    is($backup->take_incremental, 0, 'an increment still runs after a failed full');

    my $all = $backup->entries;
    is(scalar @$all, 4, 'two fulls, the failed one and two increments exist');
    is($all->[3]{meta}{basedir}, $all->[1]{name},
        'the increment goes on from the last backup that finished');
}

# ------------------------------------- a broken chain is what stops it ------

{
    my $ws     = workspace();
    my $backup = new_backup($ws);

    is($backup->take_full, 0, 'a full backup');
    tick();
    is($backup->take_incremental, 0, 'an increment');

    my $all = $backup->entries;
    my $tip = $all->[-1];
    open my $fh, '>', File::Spec->catfile($tip->{dir}, 'xtrabackup_checkpoints')
        or die "cannot write the checkpoints: $!\n";
    print {$fh} "backup_type = incremental\nfrom_lsn = 999\nto_lsn = 1000\n";
    close $fh;

    tick();
    my $error = '';
    eval { $backup->take_incremental; 1 } or $error = $@;
    like($error, qr/is broken/, 'an increment on a broken chain is refused');
    like($error, qr/\Q$tip->{name}\E/, 'and the refusal names the chain');
}

# ------------------------------------- validate after a failure ------------

{
    my $ws     = workspace();
    my $backup = new_backup($ws);

    is($backup->take_full, 0, 'a full backup to validate');
    tick();
    is($backup->take_incremental, 0, 'and an increment');

    {
        local $ENV{XTRACHAIN_MOCK_FAIL}      = '1';
        local $ENV{XTRACHAIN_MOCK_FAIL_KIND} = 'full';
        tick();
        is($backup->take_full, 1, 'a full backup that fails');
    }

    my $all  = $backup->entries;
    my $good = $all->[1];

    is($backup->validate($good->{name}), 0,
        'validate passes on the last good chain after a failed full');
    isnt($backup->validate($all->[2]{name}), 0,
        'validate refuses the failed full');
}

# ------------------------------------- delete follows the chain -------------

{
    my $ws     = workspace();
    my $backup = new_backup($ws);

    is($backup->take_full, 0, 'the base full');
    tick();
    is($backup->take_incremental, 0, 'its increment');

    {
        local $ENV{XTRACHAIN_MOCK_FAIL}      = '1';
        local $ENV{XTRACHAIN_MOCK_FAIL_KIND} = 'full';
        tick();
        is($backup->take_full, 1, 'the second full fails');
    }

    my $entries = $backup->entries;
    is(scalar @$entries, 3, 'three entries in the list');
    my ($base, $inc, $failed) = @$entries;
    is($failed->{type}, 'full', 'the failed full is last');
    isnt($failed->{name}, $base->{name}, 'and it is a different full');

    # An increment that belongs to the first full but sorts after the failed
    # full: the case where the name order says one thing and the chain another.
    my $late = '20991231-235959-inc';
    my $dir  = File::Spec->catdir($backup->root, $late);
    File::Path::make_path($dir);
    write_json(File::Spec->catfile($dir, 'manager.json'), {
        name      => $late,
        type      => 'inc',
        status    => 'ok',
        basedir   => $base->{name},
        compress  => 'none',
        encrypt   => 'none',
    });
    open my $fh, '>', File::Spec->catfile($dir, 'xtrabackup_checkpoints')
        or die "cannot write the checkpoints: $!\n";
    print {$fh} "backup_type = incremental\nfrom_lsn = 2\nto_lsn = 3\n";
    close $fh;

    is(scalar @{ $backup->entries }, 4, 'the late increment is in the list');

    is($backup->delete_backup($failed->{name}), 0,
        'the failed full goes: it is not the base of anything');
    ok(!-d $failed->{dir}, 'and its directory is gone');

    isnt($backup->delete_backup($base->{name}), 0,
        'the real base is still refused while its increments are there');
}

done_testing();
