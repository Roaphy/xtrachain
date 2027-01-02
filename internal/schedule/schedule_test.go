package schedule

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Roaphy/xtrachain/internal/config"
)

func settings(enabled bool, minutes, days int64) config.ScheduleSettings {
	return config.ScheduleSettings{Enabled: enabled, IncEveryMinutes: minutes, FullEveryDays: days}
}

func TestDueFullThenIncremental(t *testing.T) {
	dir := t.TempDir()
	s := New(filepath.Join(dir, "schedule.json"))
	now := time.Unix(1_800_000_000, 0)
	block := settings(true, 15, 1)

	// No backup yet: the full interval has passed (last_full is 0).
	if due := s.Due(block, now); due != "full" {
		t.Errorf("due = %q, want full on a fresh state", due)
	}

	if err := s.Mark("full", now); err != nil {
		t.Fatalf("mark: %v", err)
	}
	if due := s.Due(block, now.Add(time.Minute)); due != "" {
		t.Errorf("due = %q, want nothing a minute after a full", due)
	}
	if due := s.Due(block, now.Add(16*time.Minute)); due != "inc" {
		t.Errorf("due = %q, want inc after the interval", due)
	}

	if err := s.Mark("inc", now.Add(16*time.Minute)); err != nil {
		t.Fatalf("mark: %v", err)
	}
	if due := s.Due(block, now.Add(20*time.Minute)); due != "" {
		t.Errorf("due = %q, want nothing right after an increment", due)
	}
	if due := s.Due(block, now.Add(24*time.Hour)); due != "full" {
		t.Errorf("due = %q, want full after a day", due)
	}
}

func TestRetryBacksOff(t *testing.T) {
	dir := t.TempDir()
	s := New(filepath.Join(dir, "schedule.json"))
	now := time.Unix(1_800_000_000, 0)
	block := settings(true, 15, 1)

	_ = s.Mark("full", now)
	_ = s.MarkFailed("inc", now)

	if due := s.Due(block, now.Add(time.Minute)); due != "" {
		t.Errorf("due = %q, want nothing while a failure is backing off", due)
	}
	if due := s.Due(block, now.Add(16*time.Minute)); due != "inc" {
		t.Errorf("due = %q, want inc once the backoff is over", due)
	}
}

func TestRestoreRequiresFull(t *testing.T) {
	dir := t.TempDir()
	s := New(filepath.Join(dir, "schedule.json"))
	now := time.Unix(1_800_000_000, 0)
	block := settings(true, 15, 7)

	_ = s.Mark("full", now)
	_ = s.Mark("inc", now)

	if err := s.RequireFull("restored 20260101-000000-full at some time"); err != nil {
		t.Fatalf("require_full: %v", err)
	}
	if why := s.FullRequired(); why == "" {
		t.Fatal("full_required must report the reason")
	}
	if due := s.Due(block, now.Add(time.Minute)); due != "full" {
		t.Errorf("due = %q, want full after a restore reset the chain", due)
	}

	// The marker sits beside schedule.json, mode 0600.
	marker := filepath.Join(dir, "full-required")
	info, err := os.Stat(marker)
	if err != nil {
		t.Fatalf("the marker must exist: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("marker mode = %o, want 0600", info.Mode().Perm())
	}

	if err := s.Mark("full", now.Add(2*time.Minute)); err != nil {
		t.Fatalf("mark: %v", err)
	}
	if why := s.FullRequired(); why != "" {
		t.Errorf("a full backup must clear the marker, got %q", why)
	}
}

func TestNextTimes(t *testing.T) {
	dir := t.TempDir()
	s := New(filepath.Join(dir, "schedule.json"))
	now := time.Unix(1_800_000_000, 0)
	block := settings(true, 15, 1)

	if got := s.NextIncAt(block); got != 0 {
		t.Errorf("NextIncAt = %d, want 0 without a backup", got)
	}
	_ = s.Mark("full", now)

	if got, want := s.NextIncAt(block), now.Unix()+15*60; got != want {
		t.Errorf("NextIncAt = %d, want %d", got, want)
	}
	if got, want := s.NextFullAt(block), now.Unix()+86400; got != want {
		t.Errorf("NextFullAt = %d, want %d", got, want)
	}
}

// TestFullAfterThreeFailedIncrements: three failed increments in a row make
// the scheduler ask for a full backup after the retry backoff.
func TestFullAfterThreeFailedIncrements(t *testing.T) {
	dir := t.TempDir()
	s := New(filepath.Join(dir, "schedule.json"))
	now := time.Unix(1_800_000_000, 0)
	block := settings(true, 15, 7)

	_ = s.Mark("full", now)
	_ = s.Mark("inc", now.Add(time.Minute))

	failAt := now.Add(20 * time.Minute)
	for i := 0; i < 2; i++ {
		at := failAt.Add(time.Duration(i) * time.Minute)
		if err := s.Started("inc", at); err != nil {
			t.Fatalf("started: %v", err)
		}
		if err := s.MarkFailed("inc", at); err != nil {
			t.Fatalf("mark failed: %v", err)
		}
		if why := s.FullRequired(); why != "" {
			t.Fatalf("after %d failed increments FullRequired = %q, want empty", i+1, why)
		}
		if due := s.Due(block, at.Add(time.Minute)); due != "" {
			t.Errorf("due during backoff = %q, want nothing", due)
		}
	}

	third := failAt.Add(2 * time.Minute)
	if err := s.Started("inc", third); err != nil {
		t.Fatalf("started: %v", err)
	}
	if got := s.IncFailures(); got != 2 {
		t.Fatalf("starting a retry reset the failure count to %d, want 2", got)
	}
	if err := s.MarkFailed("inc", third); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	if got := s.IncFailures(); got != 3 {
		t.Fatalf("IncFailures = %d, want 3", got)
	}
	if why := s.FullRequired(); why == "" {
		t.Fatal("three failed increments must require a full backup")
	}
	if due := s.Due(block, third.Add(time.Minute)); due != "" {
		t.Errorf("due during backoff = %q, want nothing", due)
	}
	if due := s.Due(block, third.Add(6*time.Minute)); due != "full" {
		t.Errorf("due after three failures = %q, want full", due)
	}

	// A failed full backup keeps the demand for a full backup.
	fullAt := third.Add(6 * time.Minute)
	_ = s.Started("full", fullAt)
	_ = s.MarkFailed("full", fullAt)
	if due := s.Due(block, fullAt.Add(time.Minute)); due != "" {
		t.Errorf("due during backoff after a failed full = %q, want nothing", due)
	}
	if due := s.Due(block, fullAt.Add(6*time.Minute)); due != "full" {
		t.Errorf("due after a failed full = %q, want full", due)
	}

	// A successful full backup clears the count.
	if err := s.Mark("full", fullAt.Add(7*time.Minute)); err != nil {
		t.Fatalf("mark full: %v", err)
	}
	if got := s.IncFailures(); got != 0 {
		t.Errorf("IncFailures after a successful full = %d, want 0", got)
	}
	if why := s.FullRequired(); why != "" {
		t.Errorf("FullRequired after a successful full = %q, want empty", why)
	}

	// A successful incremental backup also clears the count.
	_ = s.MarkFailed("inc", fullAt.Add(8*time.Minute))
	_ = s.MarkFailed("inc", fullAt.Add(9*time.Minute))
	if err := s.Mark("inc", fullAt.Add(10*time.Minute)); err != nil {
		t.Fatalf("mark inc: %v", err)
	}
	if got := s.IncFailures(); got != 0 {
		t.Errorf("IncFailures after a successful inc = %d, want 0", got)
	}
}

func TestSeedIncFailures(t *testing.T) {
	dir := t.TempDir()
	s := New(filepath.Join(dir, "schedule.json"))
	if err := s.SeedIncFailures(5); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if got := s.IncFailures(); got != 5 {
		t.Fatalf("IncFailures = %d, want 5", got)
	}
	if s.FullRequired() == "" {
		t.Fatal("a seeded failure count must require a full backup")
	}
	if err := s.SeedIncFailures(2); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	if got := s.IncFailures(); got != 5 {
		t.Errorf("a second seed changed the count to %d, want 5", got)
	}
	_ = s.Mark("full", time.Unix(1_800_000_000, 0))
	if got := s.IncFailures(); got != 0 {
		t.Errorf("IncFailures after full = %d, want 0", got)
	}
}

// TestStateSurvivesRestart: the state file is read back on the next start.
func TestStateSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "schedule.json")
	first := New(file)
	when := time.Unix(1_800_000_000, 0)
	if err := first.Mark("full", when); err != nil {
		t.Fatalf("mark: %v", err)
	}

	second := New(file)
	if second.Data["last_full"] == nil {
		t.Fatal("the state file must be read back")
	}
	if due := second.Due(settings(true, 15, 7), when.Add(time.Minute)); due != "" {
		t.Errorf("due = %q, want nothing a minute after the recorded full", due)
	}
}
