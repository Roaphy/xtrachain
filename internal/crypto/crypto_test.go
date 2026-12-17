package crypto

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeyFile(t *testing.T) {
	if !Available() {
		t.Skip("openssl is not installed")
	}

	dir := t.TempDir()
	key := filepath.Join(dir, "xtrachain.key")

	if _, err := os.Stat(key); err == nil {
		t.Fatal("the key file exists before the first encrypt")
	}

	blob, err := Encrypt("s3cr3t", key)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if blob == "" {
		t.Fatal("encrypt returned nothing")
	}

	info, err := os.Stat(key)
	if err != nil {
		t.Fatalf("the key file was not created: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("key mode = %04o, want 0600", mode)
	}

	body, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(body))) < 40 {
		t.Fatalf("key file is too short: %q", body)
	}
}

func TestRoundTrip(t *testing.T) {
	if !Available() {
		t.Skip("openssl is not installed")
	}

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

func TestFreshSaltEveryTime(t *testing.T) {
	if !Available() {
		t.Skip("openssl is not installed")
	}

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
		t.Fatal("two encryptions of the same password are identical")
	}
}

func TestWrongAndEmptyKey(t *testing.T) {
	if !Available() {
		t.Skip("openssl is not installed")
	}

	dir := t.TempDir()
	key := filepath.Join(dir, "xtrachain.key")

	var other string
	var err error
	for i := 0; i < 8; i++ {
		var encErr error
		other, encErr = Encrypt("other-secret", filepath.Join(dir, fmt.Sprintf("other-%d.key", i)))
		if encErr != nil {
			t.Fatal(encErr)
		}
		_, err = Decrypt(other, key)
		if err != nil {
			break
		}
	}
	if err == nil {
		t.Fatal("decrypting with the wrong key succeeded")
	} else if !strings.Contains(err.Error(), "openssl could not process the password") {
		t.Fatalf("unexpected error: %v", err)
	}

	empty := filepath.Join(dir, "empty.key")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Decrypt(other, empty); err == nil {
		t.Fatal("an empty key file was accepted")
	} else if !strings.Contains(err.Error(), "is empty") {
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
