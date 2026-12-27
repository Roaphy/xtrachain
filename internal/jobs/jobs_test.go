package jobs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Roaphy/xtrachain/internal/log"
)

func newManager(t *testing.T) *Manager {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "state")
	logger := log.New("", false)
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("cannot open %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() { null.Close() })
	logger.SetOutput(null, null)
	return New(dir, logger)
}

func waitFor(t *testing.T, m *Manager, want bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if (m.CurrentJob() == nil) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the job did not finish in time")
}

// TestOneJobAtATime: the manager refuses a second job while one runs, records
// the first in the history and keeps its log.
func TestOneJobAtATime(t *testing.T) {
	m := newManager(t)
	release := make(chan struct{})

	id, err := m.Start("full", "full backup", func(ctx context.Context, out *os.File) int {
		_, _ = out.WriteString("working\n")
		<-release
		return 0
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if !strings.HasSuffix(id, "-full") {
		t.Errorf("id = %q, want it to end in -full", id)
	}

	if _, startErr := m.Start("inc", "another", func(context.Context, *os.File) int { return 0 }); startErr == nil {
		t.Error("a second job must be refused while one runs")
	} else if !strings.Contains(startErr.Error(), "already running") {
		t.Errorf("error = %q, want it to say a job is running", startErr)
	}

	close(release)
	waitFor(t, m, true)

	history := m.HistoryList()
	if len(history) != 1 {
		t.Fatalf("history = %d entries, want 1", len(history))
	}
	if status, _ := history[0]["status"].(string); status != "ok" {
		t.Errorf("status = %q, want ok", status)
	}
	if code, _ := history[0]["exit"].(int); code != 0 {
		t.Errorf("exit = %v, want 0", history[0]["exit"])
	}

	tail := m.LogTail(id, 0)
	if !strings.Contains(tail, "working") {
		t.Errorf("the job log should hold the job's output, got %q", tail)
	}
	text, ok := m.LogText(id)
	if !ok || !strings.Contains(text, "working") {
		t.Errorf("LogText = %q, %v", text, ok)
	}

	path := m.LogPath(id)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat the log: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("log mode = %o, want 0600", info.Mode().Perm())
	}
}

// TestFailureIsRecorded: a job that returns non-zero is kept as failed.
func TestFailureIsRecorded(t *testing.T) {
	m := newManager(t)

	if _, err := m.Start("validate", "validate", func(context.Context, *os.File) int { return 1 }); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, m, true)

	entry := m.LastHistory()
	if status, _ := entry["status"].(string); status != "failed" {
		t.Errorf("status = %q, want failed", status)
	}
}

// TestCancelStopsTheJob: cancelling reaches the job's context, and the job is
// recorded as failed.
func TestCancelStopsTheJob(t *testing.T) {
	m := newManager(t)

	started := make(chan struct{})
	if _, err := m.Start("restore", "restore", func(ctx context.Context, out *os.File) int {
		close(started)
		<-ctx.Done()
		return 1
	}); err != nil {
		t.Fatalf("start: %v", err)
	}

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the job never started")
	}

	if ok, _ := m.Cancel(); !ok {
		t.Error("cancel should reach the running job")
	}
	waitFor(t, m, true)

	if status, _ := m.LastHistory()["status"].(string); status != "failed" {
		t.Errorf("status = %q, want failed", status)
	}
	if ok, message := m.Cancel(); ok || message != "nothing to cancel" {
		t.Errorf("cancel with no job = %v, %q", ok, message)
	}
}

// TestLogPathRejectsTraversal: the id comes from a query string, so only a safe
// filename is accepted.
func TestLogPathRejectsTraversal(t *testing.T) {
	m := newManager(t)
	if got := m.LogPath("../../etc/passwd"); got != "" {
		t.Errorf("LogPath = %q, want it refused", got)
	}
	if got := m.LogPath("20260101-000000-full"); !strings.HasSuffix(got, "20260101-000000-full.log") {
		t.Errorf("LogPath = %q, want the log next to the state", got)
	}
}
