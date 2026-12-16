package run

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Roaphy/xtrachain/internal/log"
)

func TestQuoteArg(t *testing.T) {
	cases := map[string]string{
		"":            "''",
		"plain":       "plain",
		"--backup":    "--backup",
		"/var/lib/a":  "/var/lib/a",
		"two words":   "'two words'",
		"it's":        `'it'\''s'`,
		"--target=/x": "--target=/x",
	}
	for input, want := range cases {
		if got := QuoteArg(input); got != want {
			t.Errorf("QuoteArg(%q) = %q, want %q", input, got, want)
		}
	}

	if got := Display([]string{"cp", "-a", "a b", "c"}); got != "cp -a 'a b' c" {
		t.Errorf("Display = %q", got)
	}
}

// TestRunFiltersTheCopyEcho is t/20's last section: xtrabackup writes a
// "Copying" note and then a "Done: Copying" echo for every file, and the job log
// keeps the first line only. stderr is in the log too.
func TestRunFiltersTheCopyEcho(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the mock is a shell script")
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "noisy-command")
	body := strings.Join([]string{
		"#!/bin/sh",
		"echo '[Xtrabackup] Copying a.ibd to ./a.ibd'",
		"echo '[Xtrabackup] Done: Copying a.ibd to ./a.ibd'",
		"echo 'a note on stderr' >&2",
		"echo 'completed OK!'",
		"exit 3",
		"",
	}, "\n")
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", script, err)
	}

	out, err := os.Create(filepath.Join(dir, "out.log"))
	if err != nil {
		t.Fatalf("cannot create the output: %v", err)
	}
	defer out.Close()

	logger := log.New("", false)
	logger.SetOutput(out, out)

	runner := &Runner{Log: logger, Out: out}
	if rc := runner.Run(script); rc != 3 {
		t.Fatalf("run() = %d, want the command's exit code 3", rc)
	}
	out.Close()

	printed := readString(t, out.Name())
	for _, want := range []string{"Copying a.ibd to ./a.ibd", "a note on stderr", "completed OK!"} {
		if !strings.Contains(printed, want) {
			t.Errorf("the job log is missing %q:\n%s", want, printed)
		}
	}
	if strings.Contains(printed, "Done: Copying") {
		t.Errorf("the Done: echo should be dropped, so each file is logged once:\n%s", printed)
	}
}

func TestCaptureReadsBothStreams(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the mock is a shell script")
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "version")
	body := "#!/bin/sh\nprintf 'xtrabackup version 8.0.35\\n' >&2\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", script, err)
	}

	logger := log.New("", false)
	logger.SetOutput(devNull(t), devNull(t))

	lines, rc := New(logger, false).Capture(script)
	if rc != 0 {
		t.Fatalf("capture() = %d", rc)
	}
	if len(lines) != 1 || lines[0] != "xtrabackup version 8.0.35" {
		t.Errorf("capture() = %q, want the stderr line", lines)
	}
}

func TestDryRunDoesNotExecute(t *testing.T) {
	logger := log.New("", false)
	logger.SetOutput(devNull(t), devNull(t))

	runner := New(logger, true)
	if rc := runner.Run("/nonexistent/command", "arg"); rc != 0 {
		t.Errorf("dry run should succeed without running anything, got %d", rc)
	}
}

func devNull(t *testing.T) *os.File {
	t.Helper()
	handle, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("cannot open %s: %v", os.DevNull, err)
	}
	return handle
}

func readString(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read %s: %v", path, err)
	}
	return string(body)
}

func TestRunRejectsUnsafeCommandName(t *testing.T) {
	logger := log.New("", false)
	logger.SetOutput(io.Discard, io.Discard)
	runner := &Runner{Log: logger}
	if rc := runner.Run("bad name;touch /tmp/xtrachain-should-not-exist"); rc != 255 {
		t.Fatalf("unsafe command name exited %d, want 255", rc)
	}
}
