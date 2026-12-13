package passwd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestDefaultRecord is t/90's first half: a fresh install starts as admin/admin
// and the record is flagged, so the UI refuses everything but the change form.
func TestDefaultRecord(t *testing.T) {
	dir := t.TempDir()
	file := Path(dir)
	if file != filepath.Join(dir, "ui-passwd.json") {
		t.Fatalf("Path = %q, want the fixed record name", file)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("no password file should exist before the first start")
	}

	record, err := Ensure(file, "admin")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if record.User != "admin" {
		t.Errorf("user = %q, want admin", record.User)
	}
	if !record.MustChange {
		t.Error("a fresh record must be flagged for a change")
	}
	if record.Algo != Algorithm {
		t.Errorf("algo = %q, want %q", record.Algo, Algorithm)
	}
	if record.Iterations < 100000 {
		t.Errorf("iterations = %d, want a real round count", record.Iterations)
	}
	if !Verify(record, "admin", "admin") {
		t.Error("admin/admin should be accepted")
	}
	if Verify(record, "admin", "nope") {
		t.Error("another password must be refused")
	}
	if Verify(record, "root", "admin") {
		t.Error("another user must be refused")
	}
	if Verify(record, "admin", "") {
		t.Error("an empty password must be refused")
	}

	again, err := Ensure(file, "admin")
	if err != nil {
		t.Fatalf("ensure again: %v", err)
	}
	if again.Salt != record.Salt {
		t.Error("a second ensure must keep the record it found")
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %o, want 0600", info.Mode().Perm())
		}
	}
}

// TestSetPasswordReplacesTheDefault is the rest of t/90: the new password works,
// the old one does not, and the clear text never reaches the file.
func TestSetPasswordReplacesTheDefault(t *testing.T) {
	dir := t.TempDir()
	file := Path(dir)

	changed, err := SetPassword(file, "admin", "S3cret-horse-9")
	if err != nil {
		t.Fatalf("set_password: %v", err)
	}
	if changed.MustChange {
		t.Error("setting a password must clear the flag")
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(body), "S3cret-horse-9") {
		t.Error("the password must not be stored in clear")
	}
	if !Verify(changed, "admin", "S3cret-horse-9") {
		t.Error("the new password should work")
	}
	if Verify(changed, "admin", "admin") {
		t.Error("the default password must no longer work")
	}

	loaded := Load(file)
	if loaded == nil || loaded.User != "admin" {
		t.Fatalf("load() = %#v, want the record back", loaded)
	}
	if Load(filepath.Join(dir, "missing.json")) != nil {
		t.Error("load() must be nil when there is no file")
	}
}

// TestUnicodePasswordsRoundTrip: a password outside ASCII has to verify for the
// text a JSON body carries.
func TestUnicodePasswordsRoundTrip(t *testing.T) {
	unicode := "Pässwörd-long-٣"
	record, err := NewRecord("admin", unicode, false)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if !Verify(record, "admin", unicode) {
		t.Error("a UTF-8 password must verify")
	}
	if Verify(record, "admin", "psswrd") {
		t.Error("another password must be refused")
	}
}

// TestPasswordPolicy is the policy section of t/90.
func TestPasswordPolicy(t *testing.T) {
	cases := []struct {
		password string
		want     string
	}{
		{"short", "at least 12"},
		{"admin1234567", "include upper case"},
		{"lowercaseonly", "include upper case"},
		{"admin", "default password"},
		{"two\nlines", "line break"},
		{"", "empty"},
		{strings.Repeat("x", 2000), "1024"},
		{"Xtra-backup-2026", ""},
		{"Long-enough-1", ""},
		{"Pässwörd-long-9", ""},
		{"My-Password-2026", "too common"},
		{"Repeat-aaa-2026", "repeat"},
		{"Sequence-abc-2026", "sequence"},
		{"Admin-pass-2026", "user name"},
	}
	for _, item := range cases {
		got := Problem("admin", item.password)
		if item.want == "" {
			if got != "" {
				t.Errorf("Problem(%q) = %q, want accepted", item.password, got)
			}
			continue
		}
		if !strings.Contains(got, item.want) {
			t.Errorf("Problem(%q) = %q, want %q", item.password, got, item.want)
		}
	}
}

// TestRecordWrittenByThePerlVersionVerifies holds a record the Perl version
// wrote (its PBKDF2 keys the first HMAC with salt||password). If the Go port
// drifted to textbook PBKDF2, every existing install would be locked out.
func TestRecordWrittenByThePerlVersionVerifies(t *testing.T) {
	record := &Record{
		User:       "admin",
		Algo:       Algorithm,
		Iterations: Iterations,
		Salt:       "YvLd7jRy5TPLpJeNmLruog==",
		Hash:       "ULq273BfTHZ1/LzKtAFznwLIFLZISt3K+vRIvDzJNkQ=",
	}

	if !Verify(record, "admin", "Xtra-Bench-2026") {
		t.Error("the record written by the Perl version must verify")
	}
	if Verify(record, "admin", "Xtra-Bench-2027") {
		t.Error("another password must still be refused")
	}
}

// TestIterationsAreClamped: a tampered record cannot make a login hang, and a
// tiny round count is raised to the floor.
func TestIterationsAreClamped(t *testing.T) {
	record, err := NewRecord("admin", "Xtra-backup-2026", false)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	record.Iterations = 1
	if Verify(record, "admin", "Xtra-backup-2026") {
		t.Error("a record with 1 iteration still hashes with the floor, so the stored hash cannot match")
	}
}
