package crypto

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func ageKeyPair(t *testing.T, dir string) (identity, public string) {
	t.Helper()

	identity = filepath.Join(dir, "identity.txt")
	out, err := exec.Command("age-keygen", "-o", identity).CombinedOutput()
	if err != nil {
		t.Fatalf("age-keygen: %v (%s)", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "Public key: ") {
			public = strings.TrimSpace(strings.TrimPrefix(line, "Public key: "))
		}
	}
	if public == "" {
		t.Fatalf("no public key in age-keygen output: %s", out)
	}
	return identity, public
}

func TestAgeRoundTrip(t *testing.T) {
	if !AgeAvailable() {
		t.Skip("age is not installed")
	}

	dir := t.TempDir()
	identity, public := ageKeyPair(t, dir)

	in := filepath.Join(dir, "key")
	if err := os.WriteFile(in, []byte("secret-backup-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	encrypted := filepath.Join(dir, "key.age")
	if err := AgeEncryptFile(public, in, encrypted); err != nil {
		t.Fatalf("encrypt: %v", err)
	}

	plain := filepath.Join(dir, "plain")
	if err := AgeDecryptFile(identity, encrypted, plain); err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	body, err := os.ReadFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "secret-backup-key" {
		t.Errorf("plain = %q", body)
	}

	other, _ := ageKeyPair(t, t.TempDir())
	if err := AgeDecryptFile(other, encrypted, filepath.Join(dir, "wrong")); err == nil {
		t.Error("a different identity should not decrypt the key")
	}
}
