use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use Xtrachain::Crypto;
use XtrachainTest qw(workspace slurp);

plan skip_all => 'openssl is not installed' unless Xtrachain::Crypto::available();

my $ws = workspace();
my $key = File::Spec->catfile($ws, 'xtrachain.key');

# ----------------------------------------------------------------- key ------

ok(!-e $key, 'the key file does not exist yet');
my $ciphertext = Xtrachain::Crypto::encrypt('s3cr3t', $key);
ok(-e $key, 'encrypting creates the key file');
ok(length $ciphertext, 'and returns a ciphertext');

my $key_body = slurp($key);
like($key_body, qr/\A[A-Za-z0-9+\/=\n]+\z/, 'the key is base64');
cmp_ok(length($key_body), '>=', 40, 'the key has real length');
SKIP: {
    skip 'cygwin does not keep POSIX modes on every filesystem', 1 if $^O eq 'cygwin';
    my $mode = (stat $key)[2] & 07777;
    skip 'no file modes on this platform', 1 if $mode == 0;
    is(sprintf('%04o', $mode), '0600', 'the key file is only readable by its owner');
}

# -------------------------------------------------------------- roundtrip ---

isnt($ciphertext, 's3cr3t', 'the ciphertext is not the plaintext');

my $plain = Xtrachain::Crypto::decrypt($ciphertext, $key);
is($plain, 's3cr3t', 'decrypting gives the password back');

for my $awkward ('p@ss w"rd', "quote'd", 'with#hash;semi', 'x' x 200, '\x{e9}-un\x{ef}code') {
    my $blob = Xtrachain::Crypto::encrypt($awkward, $key);
    is(Xtrachain::Crypto::decrypt($blob, $key), $awkward, "an awkward password round-trips ($awkward)");
}

# Two encryptions of the same password differ: a random salt every time.
my $a = Xtrachain::Crypto::encrypt('same-password', $key);
my $b = Xtrachain::Crypto::encrypt('same-password', $key);
isnt($a, $b, 'each encryption uses a fresh salt');

# ------------------------------------------------------------ wrong key -----

my $other = Xtrachain::Crypto::encrypt('other-secret', File::Spec->catfile($ws, 'other.key'));
my $wrong = Xtrachain::Crypto::encrypt('unrelated', $key);
my $died = !eval { Xtrachain::Crypto::decrypt($other, $key); 1 };
ok($died, 'decrypting with the wrong key fails');
like($@, qr/openssl could not process the password/, 'and says so');

my $empty_key = File::Spec->catfile($ws, 'empty.key');
open my $fh, '>', $empty_key or die "cannot write $empty_key: $!\n";
close $fh;
$died = !eval { Xtrachain::Crypto::decrypt($wrong, $empty_key); 1 };
ok($died, 'an empty key file is refused');
like($@, qr/is empty/, 'and says why');

done_testing();
