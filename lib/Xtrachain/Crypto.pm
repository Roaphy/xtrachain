package Xtrachain::Crypto;

# Encryption at rest for the stored MySQL password.
#
# Core Perl ships no cipher, and pulling a CPAN crypto stack onto a database
# server is a worse trade than shelling out to openssl, which every distro has.
# The key lives in its own file (mode 0600, separate from the config), so the
# password is not readable from the config file alone.
#
# The plaintext and the ciphertext go through a pipe, and the key is handed to
# openssl in an environment variable: no temporary files, and no path that a
# non-cygwin binary could fail to resolve.
use strict;
use warnings;
use Digest::SHA ();
use File::Basename ();
use File::Path ();
use File::Spec ();
use MIME::Base64 ();

my @OPTS = ('-aes-256-cbc', '-pbkdf2', '-iter', '200000', '-salt', '-base64', '-A');

my $HAVE_OPENSSL;

sub available {
    return $HAVE_OPENSSL if defined $HAVE_OPENSSL;

    # Run the probe quietly: its banner would otherwise land in the job log.
    my $null = File::Spec->devnull;
    open my $saved, '>&', \*STDOUT or return $HAVE_OPENSSL = 0;
    if (open my $devnull, '>', $null) {
        open STDOUT, '>&', $devnull;
        my $rc = system('openssl', 'version');
        open STDOUT, '>&', $saved;
        return $HAVE_OPENSSL = ($rc == 0 ? 1 : 0);
    }
    close $saved;
    my $rc = system('openssl', 'version');
    return $HAVE_OPENSSL = ($rc == 0 ? 1 : 0);
}

# Random bytes from the kernel, or a digest of process noise where there is no
# /dev/urandom (Windows).
sub random_bytes {
    my $count = shift || 32;

    my $bytes = '';
    if (open my $rnd, '<:raw', '/dev/urandom') {
        read($rnd, $bytes, $count);
        close $rnd;
    }
    if (!defined $bytes || length($bytes) < $count) {
        $bytes = Digest::SHA::sha256(join ':', time, $$, rand(), scalar(localtime), 'xtrachain-key');
    }
    return $bytes;
}

# A URL-safe token for the UI login: 43 characters from 32 random bytes.
sub random_token {
    my $count = shift || 32;
    my $token = MIME::Base64::encode_base64(random_bytes($count), '');
    $token =~ tr{+/}{-_};
    $token =~ s/=+\z//;
    return $token;
}

# Create the key file on first use: 32 random bytes, mode 0600.
sub ensure_key {
    my $file = shift;
    return 1 if defined $file && -f $file;
    die "no key file path given\n" unless defined $file && length $file;

    my $dir = File::Basename::dirname($file);
    File::Path::make_path($dir) unless -d $dir;

    my $bytes = random_bytes(32);

    open my $fh, '>', $file or die "cannot write $file: $!\n";
    chmod 0600, $file;
    print {$fh} MIME::Base64::encode_base64($bytes, '') . "\n";
    close $fh;
    return 1;
}

sub _read_key {
    my $file = shift;
    open my $fh, '<', $file or die "cannot read the key file $file: $!\n";
    my $key = <$fh>;
    close $fh;
    $key = '' unless defined $key;
    $key =~ s/\s+\z//;
    die "the key file $file is empty\n" unless length $key;
    return $key;
}

sub encrypt {
    my ($plain, $keyfile) = @_;
    return _crypt([], $plain, $keyfile);
}

sub decrypt {
    my ($blob, $keyfile) = @_;
    return _crypt(['-d'], $blob, $keyfile);
}

sub _crypt {
    my ($direction, $input, $keyfile) = @_;

    die "openssl is required to store an encrypted password (not found in PATH)\n"
        unless available();
    ensure_key($keyfile);

    require IPC::Open2;
    my $key = _read_key($keyfile);
    my $var = 'XTRACHAIN_SECRET_' . $$ . '_' . int(rand(1_000_000));
    local $ENV{$var} = $key;

    my ($child_out, $child_in);
    my $pid = IPC::Open2::open2($child_out, $child_in,
        'openssl', 'enc', @$direction, @OPTS, '-pass', "env:$var");

    print {$child_in} $input;
    close $child_in;

    my $result = do { local $/; <$child_out> };
    close $child_out;
    waitpid($pid, 0);

    my $rc = $? >> 8;
    die "openssl could not process the password (exit $rc); is the key file $keyfile the one used to encrypt it?\n"
        if $rc != 0;

    $result = '' unless defined $result;
    $result =~ s/\s+\z//;
    return $result;
}

1;
