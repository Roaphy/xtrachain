package crypto

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func requireOpenSSL(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skip("openssl is not installed")
	}
}

func loadKeyForTest(t *testing.T, file string) *rsa.PrivateKey {
	t.Helper()

	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatalf("key file %s is not PEM", file)
	}
	if block.Type != "PRIVATE KEY" {
		t.Fatalf("PEM block type = %q, want PRIVATE KEY", block.Type)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("parse key file: %v", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		t.Fatalf("key file holds %T, want RSA", parsed)
	}
	if key.N.BitLen() != 4096 {
		t.Fatalf("RSA key = %d bits, want 4096", key.N.BitLen())
	}
	return key
}

func TestKeyFile(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "xtrachain.key")

	if _, err := os.Stat(keyFile); err == nil {
		t.Fatal("the key file exists before the first encrypt")
	}

	blob, err := Encrypt("s3cr3t", keyFile)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if !strings.HasPrefix(blob, rsaPrefix) {
		t.Fatalf("blob does not carry the RSA scheme prefix: %q", blob)
	}
	if blob == "s3cr3t" || strings.Contains(blob, "s3cr3t") {
		t.Fatal("ciphertext exposes the plaintext")
	}

	info, err := os.Stat(keyFile)
	if err != nil {
		t.Fatalf("the key file was not created: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("key mode = %04o, want 0600", mode)
	}
	loadKeyForTest(t, keyFile)

	ciphertext, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(blob, rsaPrefix))
	if err != nil {
		t.Fatalf("ciphertext is not base64: %v", err)
	}
	if len(ciphertext) != 512 {
		t.Fatalf("RSA-4096 ciphertext = %d bytes, want 512", len(ciphertext))
	}
}

func TestRoundTrip(t *testing.T) {
	key := filepath.Join(t.TempDir(), "xtrachain.key")

	for _, plain := range []string{
		"s3cr3t",
		`p@ss w"rd`,
		"quote'd",
		"with#hash;semi",
		strings.Repeat("x", 200),
		"\u00e9-un\u00efcode",
	} {
		blob, err := Encrypt(plain, key)
		if err != nil {
			t.Fatalf("encrypt %q: %v", plain, err)
		}
		if blob == plain {
			t.Fatalf("ciphertext equals the plaintext for %q", plain)
		}
		back, err := Decrypt(blob, key)
		if err != nil {
			t.Fatalf("decrypt %q: %v", plain, err)
		}
		if back != plain {
			t.Fatalf("round trip gave %q, want %q", back, plain)
		}
	}
}

func TestFreshCiphertextEveryTime(t *testing.T) {
	key := filepath.Join(t.TempDir(), "xtrachain.key")
	a, err := Encrypt("same-password", key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Encrypt("same-password", key)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two RSA-OAEP encryptions of the same password are identical")
	}
	for _, blob := range []string{a, b} {
		if back, err := Decrypt(blob, key); err != nil || back != "same-password" {
			t.Fatalf("decrypt = %q, %v", back, err)
		}
	}
}

func TestWrongAndEmptyKey(t *testing.T) {
	dir := t.TempDir()
	keyA := filepath.Join(dir, "a.key")
	keyB := filepath.Join(dir, "b.key")

	blobA, err := Encrypt("other-secret", keyA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Encrypt("other-secret", keyB); err != nil {
		t.Fatal(err)
	}
	if _, err := Decrypt(blobA, keyB); err == nil {
		t.Fatal("decrypting with the wrong RSA key succeeded")
	} else if !strings.Contains(err.Error(), "could not decrypt") {
		t.Fatalf("unexpected error: %v", err)
	}

	empty := filepath.Join(dir, "empty.key")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Decrypt(blobA, empty); err == nil {
		t.Fatal("an empty key file was accepted")
	} else if !strings.Contains(err.Error(), "is empty") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := Encrypt("secret", empty); err == nil {
		t.Fatal("encrypting with an empty key file succeeded")
	}

	broken := filepath.Join(dir, "broken.key")
	if err := os.WriteFile(broken, []byte("-----BEGIN PRIVATE KEY-----\nnot base64\n-----END PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Encrypt("secret", broken); err == nil {
		t.Fatal("encrypting with a broken PEM key succeeded")
	}

	legacy := filepath.Join(dir, "legacy.key")
	if err := os.WriteFile(legacy, []byte(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Decrypt(blobA, legacy); err == nil {
		t.Fatal("an RSA value decrypted with an old AES key")
	} else if !strings.Contains(err.Error(), "old AES key") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRSAKeyMustBe4096Bits(t *testing.T) {
	dir := t.TempDir()
	weak, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(weak)
	if err != nil {
		t.Fatal(err)
	}
	weakFile := filepath.Join(dir, "weak.key")
	body := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(weakFile, body, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Encrypt("secret", weakFile); err == nil {
		t.Fatal("a 2048-bit RSA key was accepted")
	} else if !strings.Contains(err.Error(), "needs RSA 4096") {
		t.Fatalf("unexpected error: %v", err)
	}

	blob := rsaPrefix + base64.StdEncoding.EncodeToString(make([]byte, weak.Size()))
	if _, err := Decrypt(blob, weakFile); err == nil {
		t.Fatal("a 2048-bit RSA key decrypted a value")
	} else if !strings.Contains(err.Error(), "needs RSA 4096") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPasswordLimitForRSAOAEP(t *testing.T) {
	key := filepath.Join(t.TempDir(), "xtrachain.key")

	if _, err := Encrypt(strings.Repeat("x", 447), key); err == nil {
		t.Fatal("a 447-byte password was accepted")
	} else if !strings.Contains(err.Error(), "at most 446 bytes") {
		t.Fatalf("unexpected error: %v", err)
	}

	long := strings.Repeat("y", 446)
	blob, err := Encrypt(long, key)
	if err != nil {
		t.Fatalf("encrypt 446 bytes: %v", err)
	}
	if back, err := Decrypt(blob, key); err != nil || back != long {
		t.Fatalf("decrypt 446 bytes = %d chars, %v", len(back), err)
	}
}

func TestLegacyAESValuesStillReadable(t *testing.T) {
	requireOpenSSL(t)

	dir := t.TempDir()
	keyFile := filepath.Join(dir, "xtrachain.key")
	legacyKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	if err := os.WriteFile(keyFile, []byte(legacyKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const oldPlain = "old-aes-secret"
	oldBlob, err := cryptLegacy(nil, oldPlain, []byte(legacyKey), keyFile)
	if err != nil {
		t.Fatalf("legacy encrypt: %v", err)
	}
	if strings.HasPrefix(oldBlob, rsaPrefix) {
		t.Fatal("the legacy ciphertext carries the RSA prefix")
	}
	back, decryptErr := Decrypt(oldBlob, keyFile)
	if decryptErr != nil || back != oldPlain {
		t.Fatalf("read old value = %q, %v", back, decryptErr)
	}

	const newPlain = "new-rsa-secret"
	newBlob, err := Encrypt(newPlain, keyFile)
	if err != nil {
		t.Fatalf("migrate and encrypt: %v", err)
	}
	if !strings.HasPrefix(newBlob, rsaPrefix) {
		t.Fatal("encrypt did not switch to RSA")
	}
	loadKeyForTest(t, keyFile)

	legacyFile := keyFile + ".legacy"
	info, err := os.Stat(legacyFile)
	if err != nil {
		t.Fatalf("the old key was not kept: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("legacy key mode = %04o, want 0600", mode)
	}
	oldKey, err := os.ReadFile(legacyFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(oldKey)) != legacyKey {
		t.Fatal("the kept old key does not match the original AES key")
	}

	if back, err := Decrypt(newBlob, keyFile); err != nil || back != newPlain {
		t.Fatalf("read RSA value = %q, %v", back, err)
	}
	got, decryptErr := Decrypt(oldBlob, keyFile)
	if decryptErr != nil || got != oldPlain {
		t.Fatalf("read old value after migration = %q, %v", got, decryptErr)
	}

	if err := os.Remove(legacyFile); err != nil {
		t.Fatal(err)
	}
	if _, err := Decrypt(oldBlob, keyFile); err == nil {
		t.Fatal("an old value decrypted without the old key")
	} else if !strings.Contains(err.Error(), "old AES scheme") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRandomToken(t *testing.T) {
	token, err := RandomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 43 {
		t.Fatalf("token length = %d, want 43", len(token))
	}
	if strings.ContainsAny(token, "+/=") {
		t.Fatalf("token is not URL-safe: %q", token)
	}
}
