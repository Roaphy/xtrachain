package Xtrachain::Passwd;

# The web UI login, stored as a PBKDF2-HMAC-SHA256 hash.
#
# The UI can restore over a live datadir, so its password is not kept in the
# config and not kept in clear in the state directory either: one JSON record
# holds the user, a random salt and the hash, mode 0600. Digest::SHA is core
# Perl, so no CPAN is needed for any of it.
#
# A fresh install starts as admin/admin and the record is flagged, so the UI
# refuses everything but the change form until a real password is set.
use strict;
use warnings;
use Digest::SHA ();
use File::Basename ();
use File::Path ();
use File::Spec ();
use JSON::PP ();
use MIME::Base64 ();
use POSIX qw(strftime);

my $ALGO       = 'pbkdf2-sha256';
my $ITERATIONS = 120_000;
my $MIN_LENGTH  = 12;
my $MIN_CLASSES = 4;
my $DEFAULT_USER     = 'admin';
my $DEFAULT_PASSWORD = 'admin';
my $FILE             = 'ui-passwd.json';

# The obvious choices the NCA Secure Coding Standard names (A7-28). The list is
# short on purpose: it is a floor, not a dictionary. A word of six or more
# letters is also refused inside a longer password.
my %COMMON = map { $_ => 1 } qw(
    password passw0rd p@ssw0rd secret123 admin administrator qwerty
    letmein welcome changeme iloveyou monkey dragon football baseball
    sunshine princess shadow master xtrachain
);

sub default_user     { $DEFAULT_USER }
sub default_password { $DEFAULT_PASSWORD }
sub min_length       { $MIN_LENGTH }
sub min_classes      { $MIN_CLASSES }

# How many kinds of character a password uses: lower case, upper case, digits,
# anything else. Length alone let admin123 through, so the count is part of the
# rule. Judged on the bytes, so a non-ASCII letter counts as a symbol rather
# than depending on the perl that reads it.
sub _classes {
    my $bytes = _bytes(shift);
    my $kinds = 0;
    $kinds++ if $bytes =~ /[a-z]/;
    $kinds++ if $bytes =~ /[A-Z]/;
    $kinds++ if $bytes =~ /[0-9]/;
    $kinds++ if $bytes =~ /[^A-Za-z0-9]/;
    return $kinds;
}
sub iterations       { $ITERATIONS }

# Three or more characters in order, as in "abc" or "321".
sub _has_sequence {
    my $text = lc _bytes(shift);
    my ($up, $down) = (1, 1);
    for my $i (1 .. length($text) - 1) {
        my $step = ord(substr($text, $i, 1)) - ord(substr($text, $i - 1, 1));
        $up   = $step == 1  ? $up + 1   : 1;
        $down = $step == -1 ? $down + 1 : 1;
        return 1 if $up >= 3 || $down >= 3;
    }
    return 0;
}

# A listed word, alone or inside a longer password.
sub _common {
    my $lower = lc _bytes(shift);
    return 1 if $COMMON{$lower};
    for my $word (keys %COMMON) {
        return 1 if length($word) >= 6 && index($lower, $word) >= 0;
    }
    return 0;
}

sub path {
    my $dir = shift;
    return undef unless defined $dir && length $dir;
    return File::Spec->catfile($dir, $FILE);
}

# Read the record, or undef when there is none or it is not usable.
sub load {
    my $file = shift;
    return undef unless defined $file && length $file && -f $file;

    open my $fh, '<', $file or return undef;
    my $text = do { local $/; <$fh> };
    close $fh;

    my $record = eval { JSON::PP->new->utf8->decode($text) };
    return undef unless ref $record eq 'HASH';
    return undef unless defined $record->{user} && length $record->{user};
    return undef unless defined $record->{salt} && length $record->{salt};
    return undef unless defined $record->{hash} && length $record->{hash};
    return $record;
}

# Write it back 0600, through a temporary file, so a crash cannot leave half a
# record behind and nobody can read it while the service runs as another user.
sub save {
    my ($file, $record) = @_;
    die "no password file path given\n"
        unless defined $file && length $file;
    die "no record to save\n" unless ref $record eq 'HASH';

    my $dir = File::Basename::dirname($file);
    File::Path::make_path($dir) unless -d $dir;

    my $tmp = "$file.tmp.$$";
    open my $fh, '>', $tmp or die "cannot write $tmp: $!\n";
    chmod 0600, $tmp;
    print {$fh} JSON::PP->new->utf8->canonical->pretty->encode($record);
    close $fh or do {
        my $error = $!;
        unlink $tmp;
        die "cannot write $tmp: $error\n";
    };

    rename $tmp, $file or do {
        my $error = $!;
        unlink $tmp;
        die "cannot replace $file: $error\n";
    };
    chmod 0600, $file;
    return $record;
}

# A record holding the hash of $password for $user.
sub record {
    my ($user, $password, %opts) = @_;
    $user     = $DEFAULT_USER     unless defined $user && length $user;
    $password = $DEFAULT_PASSWORD unless defined $password;

    # Hash UTF-8 bytes, never characters. hmac_sha256() refuses a character
    # above U+00FF outright, and a Latin-1 character hashes differently from the
    # same password arriving as bytes over HTTP, which made the record unusable.
    $user     = _bytes($user);
    $password = _bytes($password);

    my $salt = MIME::Base64::encode_base64(_random_bytes(16), '');
    my $hash = _pbkdf2(
        $password,
        MIME::Base64::decode_base64($salt),
        $ITERATIONS,
        32,
    );

    return {
        user        => $user,
        algo        => $ALGO,
        iterations  => $ITERATIONS,
        salt        => $salt,
        hash        => MIME::Base64::encode_base64($hash, ''),
        must_change => $opts{must_change} ? JSON::PP::true : JSON::PP::false,
        updated_at  => strftime('%Y-%m-%d %H:%M:%S', localtime),
    };
}

# The record a first start writes: admin/admin, flagged for a change.
sub default_record {
    my $user = shift;
    return record($user, $DEFAULT_PASSWORD, must_change => 1);
}

# The record on disk, created as admin/admin when there is none.
sub ensure {
    my ($file, $user) = @_;
    my $record = load($file);
    return $record if $record;
    return save($file, default_record($user));
}

# Replace the password. The flag is cleared, so the UI is fully open again.
sub set_password {
    my ($file, $user, $password) = @_;
    my $record = record($user, $password, must_change => 0);
    return save($file, $record);
}

# A reason to refuse a new password, or undef when it is acceptable. The rule
# follows the NCA Secure Coding Standard (Table A, A7-28 and A7-29): four
# character kinds, no run of three equal characters, no simple sequence, not
# the user name and not a common password.
sub problem {
    my ($first, $second) = @_;
    my ($user, $password) = defined $second ? ($first, $second) : (undef, $first);
    $password = '' unless defined $password;
    return 'the password is empty' unless length $password;
    return 'the default password cannot be kept: choose another one'
        if $password eq $DEFAULT_PASSWORD;
    return 'the password must not contain a line break'
        if $password =~ /[\r\n]/;
    return 'the password must be at least ' . $MIN_LENGTH . ' characters'
        if length($password) < $MIN_LENGTH;
    return 'the password must be 1024 bytes or fewer'
        if length(_bytes($password)) > 1024;
    return 'the password must include upper case, lower case, a digit and a symbol'
        if _classes($password) < $MIN_CLASSES;
    return 'the password must not repeat the same character three times in a row'
        if $password =~ /(.)\1\1/s;
    return 'the password must not contain a sequence like abc or 123'
        if _has_sequence($password);
    return 'the password must not contain the user name'
        if defined $user && length $user
        && index(lc(_bytes($password)), lc(_bytes($user))) >= 0;
    return 'the password is too common: choose another one'
        if _common($password);
    return undef;
}

sub verify {
    my ($record, $user, $password) = @_;
    return 0 unless ref $record eq 'HASH';
    return 0 unless defined $user && defined $password;

    # The browser sends the password as UTF-8 bytes; the record was hashed from
    # the same bytes.
    $user     = _bytes($user);
    $password = _bytes($password);

    my $want_user = defined $record->{user} ? $record->{user} : '';
    my $user_ok   = _same($user, $want_user);

    # Hash the guess even when the user is wrong, so the answer takes the same
    # time either way and does not reveal which half was wrong.
    my $salt = eval { MIME::Base64::decode_base64($record->{salt} // '') };
    my $want = eval { MIME::Base64::decode_base64($record->{hash} // '') };
    return 0 unless defined $salt && length $salt;
    return 0 unless defined $want && length $want;

    my $rounds = $record->{iterations};
    $rounds = $ITERATIONS unless defined $rounds && $rounds =~ /\A\d+\z/;
    $rounds = 1000        if $rounds < 1000;        # a tampered file cannot hang us
    $rounds = 1_000_000   if $rounds > 1_000_000;

    my $got       = _pbkdf2($password, $salt, $rounds, length $want);
    my $password_ok = _same($got, $want);
    return ($user_ok && $password_ok) ? 1 : 0;
}

# PBKDF2-HMAC-SHA256 (RFC 8018). hmac_sha256 is XS, so the round count is cheap
# enough to check on every request.
sub _pbkdf2 {
    my ($password, $salt, $rounds, $length) = @_;
    $length = 32 unless defined $length && $length > 0;

    my $out   = '';
    my $block = 1;
    while (length($out) < $length) {
        my $u = Digest::SHA::hmac_sha256(pack('N', $block), $salt . $password);
        my $t = $u;
        for (2 .. $rounds) {
            $u = Digest::SHA::hmac_sha256($u, $password);
            $t ^= $u;
        }
        $out .= $t;
        $block++;
    }
    return substr($out, 0, $length);
}

sub _random_bytes {
    my $count = shift || 16;
    my $bytes = '';
    if (open my $rnd, '<:raw', '/dev/urandom') {
        read($rnd, $bytes, $count);
        close $rnd;
    }
    if (!defined $bytes || length($bytes) < $count) {
        require Xtrachain::Crypto;
        $bytes = Xtrachain::Crypto::random_bytes($count);
    }
    return substr($bytes . ('0' x $count), 0, $count);
}

# Everything the hash touches is bytes: JSON::PP hands back character strings
# with the UTF8 flag set, and a browser sends UTF-8 bytes.
sub _bytes {
    my $text = shift;
    return '' unless defined $text;
    my $copy = "$text";
    utf8::encode($copy) if utf8::is_utf8($copy);
    return $copy;
}

# Compare without leaking where the first difference is.
sub _same {
    my ($a, $b) = @_;
    return 0 unless defined $a && defined $b;
    my $diff = length($a) ^ length($b);
    my $len  = length($a) < length($b) ? length($a) : length($b);
    $diff |= ord(substr($a, $_, 1)) ^ ord(substr($b, $_, 1)) for 0 .. $len - 1;
    return $diff == 0 ? 1 : 0;
}

1;
