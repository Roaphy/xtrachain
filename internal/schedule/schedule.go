// Package schedule remembers when the last full and incremental backups ran,
// and decides what the scheduler should start next. State survives restarts.
package schedule

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Roaphy/xtrachain/internal/config"
)

// MaxIncFailures is the number of failed incremental backups in a row that
// makes the scheduler run a full backup.
const MaxIncFailures = 3

// Schedule is the scheduler state file plus the marker a restore leaves behind.
type Schedule struct {
	File string
	Data map[string]any
}

// New loads the state file; a missing or broken file starts from empty state.
func New(file string) *Schedule {
	s := &Schedule{File: file, Data: map[string]any{}}
	s.load()
	return s
}

// MarkerFile is the file that says a full backup has to come next.
func (s *Schedule) MarkerFile() string {
	if s.File == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.File), "full-required")
}

// RequireFull records that the chain was reset, so the next backup is a full.
func (s *Schedule) RequireFull(reason string) error {
	path := s.MarkerFile()
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)

	if reason == "" {
		reason = "chain reset"
	}
	return writeAtomic(path, []byte(reason+"\n"))
}

// writeAtomic writes a temporary file and renames it into place, so an
// interrupted write keeps the old file instead of half a one.
func writeAtomic(path string, body []byte) error {
	tmp := path + ".tmp." + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// FullRequired returns why a full backup is needed, or "" when none is.
func (s *Schedule) FullRequired() string {
	path := s.MarkerFile()
	if path != "" {
		raw, err := os.ReadFile(path)
		if err == nil {
			why := trimSpace(string(raw))
			if why == "" {
				why = "chain reset"
			}
			return why
		}
	}
	if failures := s.IncFailures(); failures >= MaxIncFailures {
		return strconv.FormatInt(failures, 10) + " incremental backups failed in a row"
	}
	return ""
}

// ClearFullRequired drops the marker after a full backup has run.
func (s *Schedule) ClearFullRequired() {
	if path := s.MarkerFile(); path != "" {
		_ = os.Remove(path)
	}
}

func (s *Schedule) load() {
	if s.File == "" {
		return
	}
	raw, err := os.ReadFile(s.File)
	if err != nil {
		return
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err == nil {
		s.Data = data
	}
}

// Save writes the state file, keeping it readable only by this account.
func (s *Schedule) Save() error {
	if s.File == "" {
		return nil
	}
	dir := filepath.Dir(s.File)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)

	raw, err := canonicalJSON(s.Data)
	if err != nil {
		return err
	}
	return writeAtomic(s.File, raw)
}

// Mark records that a backup of this kind finished successfully.
func (s *Schedule) Mark(kind string, when time.Time) error {
	if when.IsZero() {
		when = time.Now()
	}
	s.Data["last_"+kind] = when.Unix()
	s.Data["last_kind"] = kind
	delete(s.Data, "failed_at")
	delete(s.Data, "inc_failures")
	if err := s.Save(); err != nil {
		return err
	}
	if kind == "full" {
		s.ClearFullRequired()
	}
	return nil
}

// Started records that a backup of this kind is being attempted now, so the
// next attempt waits for the interval. A failure is counted by MarkFailed when
// the job finishes.
func (s *Schedule) Started(kind string, when time.Time) error {
	if when.IsZero() {
		when = time.Now()
	}
	s.Data["last_"+kind] = when.Unix()
	s.Data["last_kind"] = kind
	delete(s.Data, "failed_at")
	return s.Save()
}

// MarkFailed records a failed run, so the scheduler backs off. A failed
// incremental increments the consecutive failure count; a failed full leaves
// it in place so the scheduler keeps asking for a full backup.
func (s *Schedule) MarkFailed(kind string, when time.Time) error {
	if when.IsZero() {
		when = time.Now()
	}
	s.Data["failed_at"] = when.Unix()
	if kind == "inc" {
		s.Data["inc_failures"] = s.number("inc_failures") + 1
	}
	return s.Save()
}

// IncFailures is the number of failed incremental backups in a row.
func (s *Schedule) IncFailures() int64 {
	return s.number("inc_failures")
}

// SeedIncFailures sets the failure count from older job history when the state
// file has no counter yet, so an upgrade sees a chain that is already broken.
func (s *Schedule) SeedIncFailures(count int64) error {
	if _, ok := s.Data["inc_failures"]; ok || count <= 0 {
		return nil
	}
	s.Data["inc_failures"] = count
	return s.Save()
}

// ClearIncFailures resets the consecutive failure count after a full backup.
func (s *Schedule) ClearIncFailures() {
	if _, ok := s.Data["inc_failures"]; !ok {
		return
	}
	delete(s.Data, "inc_failures")
	_ = s.Save()
}

// RetryBlocked is true for five minutes after a failure, instead of retrying
// every tick.
func (s *Schedule) RetryBlocked(now time.Time) bool {
	failed := s.number("failed_at")
	if failed == 0 {
		return false
	}
	return now.Unix() < failed+300
}

// Due returns "full", "inc" or "" for the current tick.
func (s *Schedule) Due(settings config.ScheduleSettings, now time.Time) string {
	if !settings.Enabled || s.RetryBlocked(now) {
		return ""
	}

	// A restore reset the chain, or incremental backups keep failing: a full
	// backup comes first, whatever the intervals say.
	if s.FullRequired() != "" {
		return "full"
	}

	lastFull := s.number("last_full")
	lastInc := s.number("last_inc")
	if lastInc == 0 {
		lastInc = lastFull
	}

	if settings.FullEveryDays > 0 && now.Unix() >= lastFull+settings.FullEveryDays*86400 {
		return "full"
	}
	if settings.IncEveryMinutes > 0 && now.Unix() >= lastInc+settings.IncEveryMinutes*60 {
		return "inc"
	}
	return ""
}

// NextIncAt is when the next incremental is expected, for the UI (0 = unknown).
func (s *Schedule) NextIncAt(settings config.ScheduleSettings) int64 {
	if settings.IncEveryMinutes <= 0 {
		return 0
	}
	last := s.number("last_inc")
	if last == 0 {
		last = s.number("last_full")
	}
	if last == 0 {
		return 0
	}
	return last + settings.IncEveryMinutes*60
}

// NextFullAt is when the next full backup is expected, for the UI.
func (s *Schedule) NextFullAt(settings config.ScheduleSettings) int64 {
	if settings.FullEveryDays <= 0 {
		return 0
	}
	last := s.number("last_full")
	if last == 0 {
		return 0
	}
	return last + settings.FullEveryDays*86400
}

// canonicalJSON is the state file format both versions write: sorted keys,
// three-space indent, one trailing newline.
func canonicalJSON(data map[string]any) ([]byte, error) {
	body, err := json.MarshalIndent(data, "", "   ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func trimSpace(text string) string {
	return strings.TrimRight(text, " \t\r\n")
}

func (s *Schedule) number(key string) int64 {
	switch value := s.Data[key].(type) {
	case float64:
		return int64(value)
	case int64:
		return value
	case int:
		return int64(value)
	case json.Number:
		number, _ := value.Int64()
		return number
	}
	return 0
}
