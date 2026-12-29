// Package crypto stores the MySQL password encrypted at rest.
//
// New keys are 4096-bit RSA private keys in PEM form, created on first use in
// xtrachain.key (mode 0600). Encrypt uses RSA-OAEP with SHA-256 and stores
// "XTCRSA1:" followed by the base64 ciphertext in password_enc.
//
// Old configs may still have a symmetric key file and a password_enc written by
// openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -salt -base64 -A, the scheme
// the Perl version used. Decrypt keeps that path so old values stay readable.
// When a new password is saved with an old symmetric key, the key file is
// upgraded to RSA 4096 and the old key is kept as <keyfile>.legacy (mode 0600),
// so old AES values can still be decrypted.
package crypto

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	rsaKeyBits = 4096
	rsaPrefix  = "XTCRSA1:"
)

var opts = []string{"-aes-256-cbc", "-pbkdf2", "-iter", "200000", "-salt", "-base64", "-A"}

var haveOpenSSL *bool

// Available reports whether openssl is installed. It is only needed for old
// AES-256-CBC values; RSA-4096 encryption and decryption use Go's standard
// library.
func Available() bool {
	if haveOpenSSL != nil {
		return *haveOpenSSL
	}
	cmd := exec.Command("openssl", "version")
	cmd.Stdout = nil
	cmd.Stderr = nil
	ok := cmd.Run() == nil
	haveOpenSSL = &ok
	return ok
}

func RandomBytes(count int) ([]byte, error) {
	if count <= 0 {
		count = 32
	}
	buf := make([]byte, count)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// RandomToken is a URL-safe login token: 32 random bytes, unpadded base64.
func RandomToken(count int) (string, error) {
	buf, err := RandomBytes(count)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// EnsureKey creates a 4096-bit RSA private key file on first use, mode 0600.
// An existing file is left alone; Encrypt migrates an old symmetric key.
func EnsureKey(file string) error {
	if file == "" {
		return errors.New("no key file path given")
	}
	if isFile(file) {
		return nil
	}
	key, err := newRSAKey()
	if err != nil {
		return err
	}
	return writePrivateKey(file, key)
}

// Scheme names the encryption scheme of a stored password_enc value.
func Scheme(blob string) string {
	if blob == "" {
		return ""
	}
	if strings.HasPrefix(blob, rsaPrefix) {
		return "RSA-4096"
	}
	return "AES-256"
}

// Encrypt encrypts plain with RSA-OAEP (SHA-256) and a 4096-bit RSA key in
// keyfile. A missing key file is created. An old symmetric key file is kept as
// <keyfile>.legacy and replaced with a new RSA key.
func Encrypt(plain, keyfile string) (string, error) {
	if keyfile == "" {
		return "", errors.New("no key file path given")
	}
	key, err := rsaKeyForEncrypt(keyfile)
	if err != nil {
		return "", err
	}
	limit := key.Size() - 2*sha256.Size - 2
	if len(plain) > limit {
		return "", fmt.Errorf("the password is %d bytes; RSA-%d OAEP (SHA-256) can encrypt at most %d bytes",
			len(plain), rsaKeyBits, limit)
	}
	ciphertext, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &key.PublicKey, []byte(plain), nil)
	if err != nil {
		return "", fmt.Errorf("cannot encrypt the password with the RSA key %s: %w", keyfile, err)
	}
	return rsaPrefix + base64.StdEncoding.EncodeToString(ciphertext), nil
}

// Decrypt decrypts a password_enc value. RSA values need the RSA key file.
// Old AES values need the old symmetric key, either as the key file itself or
// as <keyfile>.legacy after migration.
func Decrypt(blob, keyfile string) (string, error) {
	if keyfile == "" {
		return "", errors.New("no key file path given")
	}
	if strings.HasPrefix(blob, rsaPrefix) {
		return decryptRSA(blob, keyfile)
	}
	return decryptLegacy(blob, keyfile)
}

func decryptRSA(blob, keyfile string) (string, error) {
	encoded := strings.TrimPrefix(blob, rsaPrefix)
	ciphertext, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(ciphertext) == 0 {
		return "", errors.New("the stored password is not valid RSA ciphertext")
	}
	key, err := loadKey(keyfile)
	if err != nil {
		return "", err
	}
	if key.kind != keyKindRSA {
		return "", fmt.Errorf("the stored password uses RSA-%d, but %s is an old AES key; restore the RSA key file", rsaKeyBits, keyfile)
	}
	plain, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, key.rsa, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("could not decrypt the stored password with the RSA key %s (wrong key or damaged value)", keyfile)
	}
	return string(plain), nil
}

func decryptLegacy(blob, keyfile string) (string, error) {
	key, err := loadKey(keyfile)
	if err != nil {
		return "", err
	}
	legacyFile := keyfile
	if key.kind == keyKindRSA {
		legacyFile = keyfile + ".legacy"
		old, oldErr := loadKey(legacyFile)
		if oldErr != nil {
			return "", fmt.Errorf("the stored password uses the old AES scheme; the old key %s is needed: %w", legacyFile, oldErr)
		}
		if old.kind != keyKindLegacy {
			return "", fmt.Errorf("the old key %s is not an AES key", legacyFile)
		}
		key = old
	}
	return cryptLegacy([]string{"-d"}, blob, key.legacy, legacyFile)
}

func newRSAKey() (*rsa.PrivateKey, error) {
	key, err := rsa.GenerateKey(rand.Reader, rsaKeyBits)
	if err != nil {
		return nil, fmt.Errorf("cannot create an RSA-%d key: %w", rsaKeyBits, err)
	}
	if err := key.Validate(); err != nil {
		return nil, fmt.Errorf("cannot validate the RSA-%d key: %w", rsaKeyBits, err)
	}
	return key, nil
}

func rsaKeyForEncrypt(file string) (*rsa.PrivateKey, error) {
	if err := EnsureKey(file); err != nil {
		return nil, err
	}
	key, err := loadKey(file)
	if err != nil {
		return nil, err
	}
	if key.kind == keyKindRSA {
		return key.rsa, nil
	}

	// Keep the old symmetric key first, so an old password_enc remains
	// readable even if saving the new one fails later.
	legacyFile := file + ".legacy"
	if writeErr := writeSecretFile(legacyFile, key.legacy); writeErr != nil {
		return nil, fmt.Errorf("cannot keep the old AES key %s: %w", legacyFile, writeErr)
	}
	fresh, err := newRSAKey()
	if err != nil {
		return nil, err
	}
	if err := writePrivateKey(file, fresh); err != nil {
		return nil, err
	}
	return fresh, nil
}

type keyKind int

const (
	keyKindLegacy keyKind = iota
	keyKindRSA
)

type keyFile struct {
	kind   keyKind
	rsa    *rsa.PrivateKey
	legacy []byte
}

func loadKey(file string) (keyFile, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return keyFile{}, fmt.Errorf("cannot read the key file %s: %w", file, err)
	}
	if block, _ := pem.Decode(raw); block != nil {
		key, parseErr := parseRSAPrivateKey(block)
		if parseErr != nil {
			return keyFile{}, fmt.Errorf("the key file %s is not a valid RSA key: %w", file, parseErr)
		}
		if bits := key.N.BitLen(); bits != rsaKeyBits {
			return keyFile{}, fmt.Errorf("the RSA key in %s is %d bits; xtrachain needs RSA %d", file, bits, rsaKeyBits)
		}
		return keyFile{kind: keyKindRSA, rsa: key}, nil
	}
	if bytes.Contains(raw, []byte("-----BEGIN")) {
		return keyFile{}, fmt.Errorf("the key file %s has an invalid PEM block", file)
	}
	legacy := strings.TrimRight(string(raw), " \t\r\n")
	if legacy == "" {
		return keyFile{}, fmt.Errorf("the key file %s is empty", file)
	}
	return keyFile{kind: keyKindLegacy, legacy: []byte(legacy)}, nil
}

func parseRSAPrivateKey(block *pem.Block) (*rsa.PrivateKey, error) {
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		key = parsed
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("the private key is not RSA")
		}
		key = rsaKey
	default:
		return nil, fmt.Errorf("unsupported PEM block %q", block.Type)
	}
	if err := key.Validate(); err != nil {
		return nil, err
	}
	return key, nil
}

func writePrivateKey(file string, key *rsa.PrivateKey) error {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("cannot encode the RSA key: %w", err)
	}
	body := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return writeSecretFile(file, body)
}

func writeSecretFile(file string, body []byte) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cannot create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".xtrachain-secret-*")
	if err != nil {
		return fmt.Errorf("cannot write %s: %w", file, err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("cannot set mode on %s: %w", file, err)
	}
	if _, err := tmp.Write(body); err != nil {
		cleanup()
		return fmt.Errorf("cannot write %s: %w", file, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cannot close %s: %w", file, err)
	}
	if err := os.Rename(tmpName, file); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cannot replace %s: %w", file, err)
	}
	return nil
}

// cryptLegacy keeps the old openssl AES-256-CBC format readable. The key is
// passed in the environment and never in argv.
func cryptLegacy(direction []string, input string, key []byte, keyfile string) (string, error) {
	if !Available() {
		return "", errors.New("openssl is required to read a password stored with the old AES scheme (not found in PATH)")
	}
	name := fmt.Sprintf("XTRACHAIN_SECRET_%d_%d", os.Getpid(), randomInt(1_000_000))

	args := append([]string{"enc"}, direction...)
	args = append(args, opts...)
	args = append(args, "-pass", "env:"+name)

	cmd := exec.Command("openssl", args...)
	cmd.Env = append(os.Environ(), name+"="+string(key))
	cmd.Stdin = strings.NewReader(input)

	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	if err := cmd.Run(); err != nil {
		code := -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		return "", fmt.Errorf("openssl could not process the password (exit %d); is the key file %s the one used to encrypt it?", code, keyfile)
	}

	return strings.TrimRight(out.String(), " \t\r\n"), nil
}

func randomInt(max int64) int64 {
	n, err := rand.Int(rand.Reader, big.NewInt(max))
	if err != nil {
		return 0
	}
	return n.Int64()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
