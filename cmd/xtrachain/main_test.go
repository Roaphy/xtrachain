package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Roaphy/xtrachain/internal/passwd"
	"github.com/Roaphy/xtrachain/internal/testutil"
)

// TestParseAt: the CLI accepts 'now', an epoch and a local timestamp, and
// refuses anything else instead of guessing.
func TestParseAt(t *testing.T) {
	accepted := []string{"now", "1800000000", "2026-12-04 20:30", "2026-12-04 20:30:15", "2026-12-04T20:30"}
	for _, text := range accepted {
		if _, ok := parseAt(text); !ok {
			t.Errorf("parseAt(%q) should be accepted", text)
		}
	}

	rejected := []string{"", "tomorrow", "2026-13-40 99:99", "12345"}
	for _, text := range rejected {
		if epoch, ok := parseAt(text); ok {
			t.Errorf("parseAt(%q) = %d, want it refused", text, epoch)
		}
	}

	when, ok := parseAt("2026-12-04 20:30")
	if !ok {
		t.Fatal("a local timestamp should parse")
	}
	want := time.Date(2026, 12, 4, 20, 30, 0, 0, time.Local).Unix()
	if when != want {
		t.Errorf("parseAt = %d, want %d", when, want)
	}
}

// TestVersionHelpAndUnknownCommand keeps the exit codes the Perl script used.
func TestVersionHelpAndUnknownCommand(t *testing.T) {
	if code := Run([]string{"--version"}); code != 0 {
		t.Errorf("--version = %d, want 0", code)
	}
	if code := Run([]string{"--help"}); code != 0 {
		t.Errorf("--help = %d, want 0", code)
	}
	if code := Run([]string{"nonsense"}); code != 2 {
		t.Errorf("an unknown command = %d, want 2", code)
	}
	if code := Run([]string{"full", "extra"}); code != 2 {
		t.Errorf("an unexpected argument = %d, want 2", code)
	}
	if code := Run([]string{"--no-such-option", "full"}); code != 2 {
		t.Errorf("an unknown option = %d, want 2", code)
	}
}

// TestValidateIsACommand: the port kept validate in the package and the API but
// dropped it from the CLI, so `xtrachain validate` printed the help text.
func TestValidateIsACommand(t *testing.T) {
	if _, ok := commands["validate"]; !ok {
		t.Fatal("validate must be a listed command")
	}

	dir := testutil.Workspace(t)
	configPath := testutil.WriteConfig(t, dir, nil)

	// No backups yet: a real answer (exit 1), not a usage error (exit 2).
	if code := Run([]string{"-c", configPath, "validate"}); code != 1 {
		t.Errorf("validate with no backups = %d, want 1", code)
	}
}

// withStdin points os.Stdin at a pipe holding the given text.
func withStdin(t *testing.T, text string) {
	t.Helper()

	read, write, err := os.Pipe()
	if err != nil {
		t.Fatalf("cannot make a pipe: %v", err)
	}
	if _, err := write.WriteString(text); err != nil {
		t.Fatalf("cannot write to the pipe: %v", err)
	}
	write.Close()

	saved := os.Stdin
	os.Stdin = read
	t.Cleanup(func() {
		os.Stdin = saved
		read.Close()
	})
}

// TestPasswdReadsBothLines: with a scripted answer (a pipe, not a terminal) the
// command must read both prompts from the same stream and write a usable record.
func TestPasswdReadsBothLines(t *testing.T) {
	dir := testutil.Workspace(t)
	configPath := testutil.WriteConfig(t, dir, nil)

	withStdin(t, "Cli-Secret-2026\nCli-Secret-2026\n")
	if code := Run([]string{"-c", configPath, "passwd"}); code != 0 {
		t.Fatalf("passwd = %d, want 0", code)
	}

	record := passwd.Load(filepath.Join(dir, "backups", ".xtrachain", passwd.FileName))
	if record == nil {
		t.Fatal("the command should write the record the server reads")
	}
	if record.User != "admin" || record.MustChange {
		t.Errorf("record = %+v, want admin without the change flag", record)
	}
	if !passwd.Verify(record, "admin", "Cli-Secret-2026") {
		t.Error("the record should verify with the password it was given")
	}
}

// TestPasswdRefusesMismatchedAndWeakPasswords: both are a usage error (exit 2),
// said on stderr, and nothing is written.
func TestPasswdRefusesMismatchedAndWeakPasswords(t *testing.T) {
	dir := testutil.Workspace(t)
	configPath := testutil.WriteConfig(t, dir, nil)
	record := filepath.Join(dir, "backups", ".xtrachain", passwd.FileName)

	withStdin(t, "Cli-Secret-2026\nOther-Secret-2026\n")
	if code := Run([]string{"-c", configPath, "passwd"}); code != 2 {
		t.Errorf("mismatched passwords = %d, want 2", code)
	}
	if _, err := os.Stat(record); err == nil {
		t.Error("a refused password must not write a record")
	}

	withStdin(t, "short\nshort\n")
	if code := Run([]string{"-c", configPath, "passwd"}); code != 2 {
		t.Errorf("a short password = %d, want 2", code)
	}
}
