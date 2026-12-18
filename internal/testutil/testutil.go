// Package testutil holds the shared fixtures of the Go test suite: a throw-away
// workspace, a config pointing at the mock xtrabackup, and JSON helpers.
package testutil

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Roaphy/xtrachain/internal/config"
)

// RepoFile finds a file relative to the repository root, whichever directory
// the test binary runs in.
func RepoFile(t *testing.T, relative string) string {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("cannot read the working directory: %v", err)
	}
	for depth := 0; depth < 8; depth++ {
		candidate := filepath.Join(dir, relative)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("cannot find %s above the working directory", relative)
	return ""
}

// Workspace is a fresh directory per test file: backups, datadir, tmp and the
// mock's state. TMPDIR is redirected too, so a test can prove the short-lived
// option file that carries the MySQL password is really removed.
func Workspace(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	for _, name := range []string{"backups", "datadir", "tmp", "mock-state", "bin"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatalf("cannot create %s: %v", name, err)
		}
	}

	state := filepath.Join(dir, "mock-state")
	tmp := filepath.Join(dir, "tmp")
	t.Setenv("XTRACHAIN_MOCK_STATE", state)
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TEMP", tmp)
	t.Setenv("TMP", tmp)
	// Nothing in the suite needs root, and sudo would prompt.
	t.Setenv("XTRACHAIN_SUDO", "")

	return dir
}

// MockPath copies the mock xtrabackup into the workspace and makes it
// executable, so the suite works even from a checkout where the file mode was
// not preserved.
func MockPath(t *testing.T, dir string) string {
	t.Helper()

	source := RepoFile(t, filepath.Join("t", "mock", "xtrabackup"))
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("cannot read %s: %v", source, err)
	}
	// A checkout made on Windows can carry CRLF, and a shell script with \r in
	// its shebang is not executable on Linux: the kernel cannot find /bin/sh\r.
	body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))

	target := filepath.Join(dir, "bin", "xtrabackup")
	if err := os.WriteFile(target, body, 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", target, err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatalf("cannot chmod %s: %v", target, err)
	}
	return target
}

// WriteConfig writes a config file; overrides replace top-level keys.
func WriteConfig(t *testing.T, dir string, overrides map[string]any) string {
	t.Helper()

	settings := map[string]any{
		"xtrabackup_bin": MockPath(t, dir),
		"backup_root":    filepath.Join(dir, "backups"),
		"datadir":        filepath.Join(dir, "datadir"),
		"log_file":       filepath.Join(dir, "xtrachain.log"),
		"parallel":       1,
		"compress":       "none",
		"encrypt":        "none",
		"extra_args":     []any{},
		"schedule": map[string]any{
			"enabled":           true,
			"inc_every_minutes": 15,
			"full_every_days":   1,
		},
		"retention": map[string]any{"full_backups": 3},
		// Health checks are enabled only by the tests that cover them, so a
		// developer machine with a MySQL server cannot change a test result.
		"health": map[string]any{"enabled": 0},
		// The documented form is 1, so the suite writes the config an operator
		// would: the Perl version refused a JSON boolean here.
		"restore_backup": 1,
		"ui":             map[string]any{"bind": "127.0.0.1", "port": 8765},
	}
	for key, value := range overrides {
		settings[key] = value
	}

	path := filepath.Join(dir, "xtrachain.json")
	WriteJSON(t, path, settings)
	return path
}

// NewConfig loads a config pointing at the mock.
func NewConfig(t *testing.T, dir string, overrides map[string]any) *config.Config {
	t.Helper()

	cfg, err := config.Load(WriteConfig(t, dir, overrides))
	if err != nil {
		t.Fatalf("cannot load the test config: %v", err)
	}
	return cfg
}

// WriteJSON writes pretty, canonical JSON.
func WriteJSON(t *testing.T, path string, data any) {
	t.Helper()

	body, err := json.MarshalIndent(data, "", "   ")
	if err != nil {
		t.Fatalf("cannot encode %s: %v", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o644); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
}

// ReadJSON reads a JSON object.
func ReadJSON(t *testing.T, path string) map[string]any {
	t.Helper()

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read %s: %v", path, err)
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		t.Fatalf("%s is not a JSON object: %v", path, err)
	}
	return data
}

// Slurp reads a text file.
func Slurp(t *testing.T, path string) string {
	t.Helper()

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read %s: %v", path, err)
	}
	return string(body)
}

// MockCalls is what the mock was asked to run, one line per invocation.
func MockCalls(t *testing.T) []string {
	t.Helper()

	state := os.Getenv("XTRACHAIN_MOCK_STATE")
	if state == "" {
		return nil
	}
	body, err := os.ReadFile(filepath.Join(state, "calls.log"))
	if err != nil {
		return nil
	}
	var lines []string
	for _, line := range splitLines(string(body)) {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// Tick waits for the clock to change: backup names are second-resolution, so
// two runs inside the same second would collide.
func Tick() {
	start := time.Now().Unix()
	for time.Now().Unix() == start {
		time.Sleep(20 * time.Millisecond)
	}
}

func splitLines(text string) []string {
	var out []string
	current := ""
	for _, char := range text {
		if char == '\n' {
			out = append(out, current)
			current = ""
			continue
		}
		current += string(char)
	}
	out = append(out, current)
	return out
}
