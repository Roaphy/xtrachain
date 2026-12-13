use strict;
use warnings;
use Test::More;
use File::Temp qw(tempdir);
use lib 'lib';
use Xtrachain::Backup;

my $root = tempdir(CLEANUP => 1);
mkdir "$root/shop" or die $!;
open my $fh, '>', "$root/shop/users.ibd" or die $!;
close $fh;
is(Xtrachain::Backup::_unreadable_path($root), undef, 'a readable tree is accepted');

SKIP: {
    skip 'root ignores directory permissions', 1 if $> == 0;
    chmod 0400, "$root/shop";
    isnt(Xtrachain::Backup::_unreadable_path($root), undef,
        'a directory without search is refused');
    chmod 0755, "$root/shop";
}

done_testing();
