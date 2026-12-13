use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;

require_ok($_) for qw(
    Xtrachain::Activity
    Xtrachain::Config
    Xtrachain::Run
    Xtrachain::Backup
    Xtrachain::Log
    Xtrachain::Crypto
    Xtrachain::Jobs
    Xtrachain::Passwd
    Xtrachain::Schedule
    Xtrachain::Server
);

my $cli = File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xtrachain');
ok(-f $cli, 'bin/xtrachain is present');
ok(!-e File::Spec->catfile($FindBin::Bin, File::Spec->updir(), 'bin', 'xbm'),
    'the old xbm command is gone');

my $version = `"$^X" "$cli" --version 2>&1`;
is($? >> 8, 0, 'xtrachain --version exits 0');
like($version, qr/\Axtrachain \d+\.\d+/, 'xtrachain --version prints its version');

done_testing();
