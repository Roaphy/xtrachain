package log

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestWritesTheSameLineFormatToConsoleAndFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "logs", "xtrachain.log")

	var out, errOut bytes.Buffer
	l := New(file, false)
	l.SetOutput(&out, &errOut)
	l.Infof("backup %s done", "full")
	l.Warn("no MySQL password")
	l.Close()

	line := regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} \[(?:\w+ *)\] `)

	if got := out.String(); !strings.Contains(got, "[info ]") || !strings.Contains(got, "backup full done") {
		t.Fatalf("stdout = %q", got)
	}
	if got := errOut.String(); !strings.Contains(got, "[warn ]") || !strings.Contains(got, "no MySQL password") {
		t.Fatalf("stderr = %q", got)
	}

	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("log file: %v", err)
	}
	for _, want := range []string{"[info ]", "[warn ]", "backup full done"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("log file %q is missing %q", body, want)
		}
	}
	for _, lineText := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		if !line.MatchString(lineText) {
			t.Fatalf("line %q does not follow the timestamp/level format", lineText)
		}
	}

	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o640 {
		t.Fatalf("log mode = %04o, want 0640", mode)
	}
}

func TestDebugIsHiddenWithoutVerbose(t *testing.T) {
	var out, errOut bytes.Buffer
	l := New("", false)
	l.SetOutput(&out, &errOut)
	l.Debug("only when asked")
	if out.Len() != 0 {
		t.Fatalf("debug line leaked: %q", out.String())
	}

	out.Reset()
	verbose := New("", true)
	verbose.SetOutput(&out, &errOut)
	verbose.Debug("only when asked")
	if !strings.Contains(out.String(), "[debug]") {
		t.Fatalf("verbose debug missing: %q", out.String())
	}
}
