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

    {
        local $ENV{XTRACHAIN_MOCK_FAIL}      = '1';
        local $ENV{XTRACHAIN_MOCK_FAIL_KIND} = 'full';
        tick();
        is($backup->take_full, 1, 'the second full backup fails');
    }

    my $why = $backup->chain_state->full_required;
    ok(defined $why && length $why, 'a failed full marks that a full is needed');

    my $error = '';
    eval { $backup->take_incremental; 1 } or $error = $@;
    like($error, qr/a full backup must come first/,
        'an increment after a failed full is refused');

    tick();
    is($backup->take_full, 0, 'the recovery full succeeds');
    ok(!defined $backup->chain_state->full_required,
        'a finished full clears the mark');

    tick();
    is($backup->take_incremental, 0, 'an increment works again');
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
