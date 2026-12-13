use strict;
use warnings;
use FindBin ();
use File::Spec ();
use lib File::Spec->catdir($FindBin::Bin, File::Spec->updir(), 'lib');
use lib File::Spec->catdir($FindBin::Bin, 'lib');
use Test::More;
use XtrachainTest qw(workspace new_backup new_config tick slurp mock_calls write_config);
use Xtrachain::Config ();

# A backup must open again with the key and the algorithm it was written with.
# The mock xtrabackup really hides the data files behind the key (wrong key =
# failure) and only uncovers them when decryption runs before decompression, so
# a chain that validates and restores here is one the real binary can read.

my %KEY_LENGTH = (AES128 => 16, AES192 => 24, AES256 => 32);

# ------------------------------------------------- each algorithm round trip --

for my $algorithm (sort keys %KEY_LENGTH) {
    my $ws     = workspace();
    my $backup = new_backup($ws, encrypt => $algorithm);
    my $config = $backup->config;

    is($config->encrypt, $algorithm, "$algorithm is the configured algorithm");
    is($backup->take_full, 0, "$algorithm: a full backup succeeds");

    my $entry = $backup->entries->[0];
    is($entry->{meta}{encrypt}, $algorithm, "$algorithm: the backup records its algorithm");

    my $key_file = $entry->{meta}{encrypt_key_file};
    ok(defined $key_file && -f $key_file, "$algorithm: a key file was created")
        or diag "key file: " . ($key_file // 'undef');
    is($key_file, $config->encrypt_key_file, "$algorithm: the key file is the configured one");

    my $key = slurp($key_file);
    is(length $key, $KEY_LENGTH{$algorithm},
        "$algorithm: the key is exactly $KEY_LENGTH{$algorithm} characters");
    like($key, qr/\A[A-Za-z0-9]+\z/, "$algorithm: the key is one line of plain text")
        or diag "key: $key";

    SKIP: {
        skip 'the mode bits of this filesystem do not carry permissions', 1
            unless $^O eq 'linux';
        is((stat $key_file)[2] & 07777, 0600, "$algorithm: the key file is mode 0600");
    }

    # The data is really encrypted on disk: the plain name is gone, the
    # ciphertext file is what a restore has to unwrap.
    ok(-f File::Spec->catfile($entry->{dir}, 'ibdata1.xbcrypt'),
        "$algorithm: the backup holds ciphertext");
    ok(!-f File::Spec->catfile($entry->{dir}, 'ibdata1'),
        "$algorithm: and not the plain file");

    is($backup->validate($entry->{name}), 0,
        "$algorithm: validate decrypts the chain and prepares it");
    ok(-f File::Spec->catfile($entry->{dir}, 'ibdata1.xbcrypt'),
        "$algorithm: the live chain is still encrypted after validate");

    my $target = File::Spec->catdir($ws, 'restored');
    is($backup->restore(backup => $entry->{name}, datadir => $target, preserve => 0), 0,
        "$algorithm: restore decrypts into the target datadir");

    ok(-f File::Spec->catfile($target, 'ibdata1'),
        "$algorithm: the system tablespace came back in clear");
    my @left = glob(File::Spec->catfile($target, '*.xbcrypt'));
    is(scalar @left, 0, "$algorithm: no ciphertext is left in the restored datadir");
    like(slurp(File::Spec->catfile($target, 'mock-data.txt')),
        qr/to_lsn=\Q$entry->{checkpoints}{to_lsn}\E/,
        "$algorithm: the restored data is the backup's own");
}

# --------------------------------------- compression and encryption together --

my $ws = workspace();
my $both = new_backup($ws, encrypt => 'AES256', compress => 'zstd');

is($both->take_full, 0, 'a compressed, encrypted full backup succeeds');
tick();
is($both->take_incremental, 0, 'and an increment on top of it');

my ($full, $inc) = @{ $both->entries };
is($full->{meta}{compress}, 'zstd', 'the full records its compressor');
is($full->{meta}{encrypt}, 'AES256', 'and its algorithm');

# Compressed first, encrypted second: both suffixes have to be undone, in the
# order the real binary wrote them.
ok(-f File::Spec->catfile($full->{dir}, 'ibdata1.zst.xbcrypt'),
    'the full holds a compressed file wrapped by the key');
ok(-f File::Spec->catfile($inc->{dir}, 'mock-data.txt.zst.xbcrypt'),
    'the increment is compressed and encrypted too');

my @calls = mock_calls();
ok(scalar(grep { /mode=backup .*compress=zstd encrypt=AES256/ } @calls),
    'xtrabackup was asked for both, on one command line');

is($both->validate($inc->{name}), 0,
    'validate decrypts and then decompresses the whole chain');
my @after = mock_calls();
ok(scalar(grep { /mode=decrypt .*encrypt=AES256/ } @after),
    'a decrypt step ran against the chain');
ok(scalar(grep { /mode=decompress/ } @after), 'and a decompress step');

my $target = File::Spec->catdir($ws, 'restored-both');
is($both->restore(backup => $inc->{name}, datadir => $target, preserve => 0), 0,
    'the compressed, encrypted chain restores');

like(slurp(File::Spec->catfile($target, 'mock-data.txt')),
    qr/to_lsn=\Q$inc->{checkpoints}{to_lsn}\E/,
    'the restored datadir ends at the increment, so the chain was applied');
ok(-f File::Spec->catfile($target, 'ibdata1'), 'the full tablespace is in the restore');
my @cipher = glob(File::Spec->catfile($target, '*.xbcrypt'));
is(scalar @cipher, 0, 'the restored datadir has no ciphertext');
my @packed = glob(File::Spec->catfile($target, '*.zst'));
is(scalar @packed, 0, 'and no compressed files');

# ----------------------------------------------------------- key rotation ----

my $ws_rot = workspace();
my $rot = new_backup($ws_rot, encrypt => 'AES256');
is($rot->take_full, 0, 'a backup before rotation');
my $old_entry = $rot->entries->[0];
my $old_id = $old_entry->{meta}{encrypt_key_id};
ok(defined $old_id && $old_id =~ /\A[0-9a-f]{64}\z/, 'the backup records its key id');
ok(defined $rot->config->stored_encrypt_key($old_id), 'and the key is in the store');

my ($before, $after) = $rot->config->rotate_encrypt_key;
is($before, $old_id, 'rotation reports the old id');
isnt($after, $old_id, 'and writes a new one');
ok(-f $rot->config->encrypt_key_file, 'the key file is still in place');

is($rot->validate($old_entry->{name}), 0, 'the old backup still validates');
my $rot_target = File::Spec->catdir($ws_rot, 'restored-rotated');
is($rot->restore(backup => $old_entry->{name}, datadir => $rot_target, preserve => 0), 0,
    'and still restores');
ok(-f File::Spec->catfile($rot_target, 'ibdata1'), 'the old data came back in clear');

tick();
is($rot->take_full, 0, 'a new backup uses the new key');
my $new_entry = $rot->entries->[-1];
is($new_entry->{meta}{encrypt_key_id}, $after, 'and records the new id');

# ------------------------------------------------------------- a wrong key ----

my $ws_wrong = workspace();
my $guarded  = new_backup($ws_wrong, encrypt => 'AES256');
is($guarded->take_full, 0, 'a backup to read with the right key');
my $guarded_entry = $guarded->entries->[0];

# Remove the stored key, so the replaced file is the only one left.
my $stored_id = $guarded_entry->{meta}{encrypt_key_id};
my $stored = defined $stored_id ? $guarded->config->stored_encrypt_key($stored_id) : undef;
ok(defined $stored, 'the backup was written with a key in the store');
unlink $stored if defined $stored;

my $replaced = $guarded->config->encrypt_key_file;
open my $bad_fh, '>', $replaced or die "cannot write $replaced: $!\n";
print {$bad_fh} 'x' x 32;    # a valid length, a different key
close $bad_fh;

my $outcome = $guarded->validate($guarded_entry->{name});
isnt($outcome, 0, 'validate fails when the key file no longer matches the backup');

# ------------------------------------------------------ a key of wrong length --

my $stub = File::Spec->catfile($ws_wrong, 'wrong-length.key');
open my $stub_fh, '>', $stub or die "cannot write $stub: $!\n";
print {$stub_fh} 'k' x 32;
close $stub_fh;

my $mismatch = XtrachainTest::new_config($ws_wrong,
    encrypt => 'AES128', encrypt_key_file => $stub);
ok(!eval { $mismatch->encrypt_key; 1 }, 'AES128 refuses a 32-character key');
like($@, qr/needs exactly 16/, 'and says the length it needs');

my $trailing = File::Spec->catfile($ws_wrong, 'newline.key');
open my $nl_fh, '>', $trailing or die "cannot write $trailing: $!\n";
print {$nl_fh} 'k' x 32 . "\n";
close $nl_fh;
my $tolerated = XtrachainTest::new_config($ws_wrong,
    encrypt => 'AES256', encrypt_key_file => $trailing);
is(length $tolerated->encrypt_key, 32, 'a trailing newline in the key file is ignored');

# ------------------------------------------------------------- age wrapping ---

{
    my @dirs = split /:/, defined $ENV{PATH} ? $ENV{PATH} : '';
    my ($age_ok) = grep {
        -x File::Spec->catfile($_, 'age') && -x File::Spec->catfile($_, 'age-keygen')
    } @dirs;

    SKIP: {
        skip 'age is not installed', 11 unless $age_ok;

        my $ws_age = workspace();
        my $id = File::Spec->catfile($ws_age, 'age-identity.txt');
        is(system('age-keygen', '-o', $id), 0, 'age-keygen writes an identity');

        my $public = '';
        if (open my $fh, '-|', 'age-keygen', '-y', $id) {
            local $/;
            $public = <$fh>;
            close $fh;
        }
        chomp $public;
        like($public, qr/\Aage1/, 'and a public recipient');

        my $age_backup = new_backup($ws_age, encrypt => 'AES256', age_recipient => $public);
        is($age_backup->take_full, 0, 'an age-wrapped backup succeeds');
        my $entry = $age_backup->entries->[0];
        is($entry->{meta}{encrypt_key_age}, 'key.age', 'the backup records the wrapped key');
        ok(-f File::Spec->catfile($entry->{dir}, 'key.age'), 'the wrapped key is beside the backup');
        ok(!exists $entry->{meta}{encrypt_key_file}, 'no plaintext key path is recorded');
        my @left = glob(File::Spec->catfile($age_backup->config->state_dir, 'backup-key-*'));
        is(scalar @left, 0, 'no plaintext key is left in the state directory');

        local $ENV{XTRACHAIN_AGE_IDENTITY} = '';
        ok(!eval { $age_backup->entry_encrypt_key($entry); 1 },
            'without the identity the key stays shut');

        $ENV{XTRACHAIN_AGE_IDENTITY} = $id;
        is($age_backup->validate($entry->{name}), 0,
            'with the identity the chain validates');
        my $target = File::Spec->catdir($ws_age, 'restored-age');
        is($age_backup->restore(backup => $entry->{name}, datadir => $target, preserve => 0), 0,
            'and restores');
        ok(-f File::Spec->catfile($target, 'ibdata1'), 'the data came back in clear');
    }
}

done_testing();
