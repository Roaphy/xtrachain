// Package jobs runs one background operation at a time, with its output
// captured to a log file, so the web UI stays responsive and an hour-long
// restore cannot block it.
package jobs

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/Roaphy/xtrachain/internal/log"
)

const keepHistory = 40

var idPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Manager owns the state directory's job history and the running job.
type Manager struct {
	Dir string
	Log *log.Logger

	mu      sync.Mutex
	current map[string]any
	history []map[string]any
	cancel  context.CancelFunc
	owned   bool // the current job runs in this process, not a previous one
}

// New loads the state directory, creating the logs directory.
func New(dir string, logger *log.Logger) *Manager {
	m := &Manager{Dir: dir, Log: logger, history: []map[string]any{}}

	logs := filepath.Join(dir, "logs")
	_ = os.MkdirAll(logs, 0o700)
	// Job logs carry paths, LSNs and xtrabackup output: the service user's alone.
	_ = os.Chmod(dir, 0o700)
	_ = os.Chmod(logs, 0o700)

	m.load()
	return m
}

func (m *Manager) file(name string) string { return filepath.Join(m.Dir, name) }

func (m *Manager) decode(path string) any {
	if !isFile(path) {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil
	}
	return data
}

func (m *Manager) encode(path string, data any) error {
	body, err := json.MarshalIndent(data, "", "   ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	// A temporary file renamed into place, so a crash or a full disk never
	// leaves half-written job state behind.
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return fmt.Errorf("cannot write %s: %w", tmp, err)
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot write %s: %w", path, err)
	}
	return nil
}

func (m *Manager) load() {
	if history, ok := m.decode(m.file("jobs.json")).([]any); ok {
		for _, item := range history {
			if entry, ok := item.(map[string]any); ok {
				m.history = append(m.history, entry)
			}
		}
	}
	if current, ok := m.decode(m.file("current.json")).(map[string]any); ok {
		m.current = current
	}
}

func (m *Manager) saveHistory() {
	_ = m.encode(m.file("jobs.json"), m.history)
}

// saveCurrent writes the running job, and removes the file when none is left,
// so a finished job never looks running after a restart.
func (m *Manager) saveCurrent() {
	path := m.file("current.json")
	if m.current != nil {
		_ = m.encode(path, m.current)
		return
	}
	if isFile(path) {
		_ = os.Remove(path)
	}
}

// CurrentJob is the running job, or nil.
func (m *Manager) CurrentJob() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

// HistoryList is the finished jobs, oldest first.
func (m *Manager) HistoryList() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.history
}

// LastHistory is the newest finished job, or nil.
func (m *Manager) LastHistory() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.history) == 0 {
		return nil
	}
	return m.history[len(m.history)-1]
}

// Alive reports whether a pid exists.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Signal 0 asks the kernel whether the process exists, without touching it.
	err = process.Signal(syscall.Signal(0))
	return err == nil
}

// Start runs code in the background. The job's output belongs in out, which is
// its own log file, so the UI can tail it. Returns the job id.
func (m *Manager) Start(kind, label string, code func(ctx context.Context, out *os.File) int) (string, error) {
	if code == nil {
		return "", fmt.Errorf("no job code given")
	}

	m.mu.Lock()
	// A job recorded as current may be left over from a previous process: it
	// cannot block every new job for good.
	if m.current != nil && !m.owned {
		m.current = nil
		m.saveCurrent()
	}
	if m.current != nil {
		id, _ := m.current["id"].(string)
		runningKind, _ := m.current["kind"].(string)
		m.mu.Unlock()
		return "", fmt.Errorf("a job is already running: %s (%s)", runningKind, id)
	}
	if kind == "" {
		kind = "job"
	}

	id := time.Now().Format("20060102-150405") + "-" + kind
	logPath := filepath.Join(m.Dir, "logs", id+".log")
	handle, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		m.mu.Unlock()
		return "", fmt.Errorf("could not fork: %w", err)
	}
	_ = os.Chmod(logPath, 0o600)

	ctx, cancel := context.WithCancel(context.Background())
	if label == "" {
		label = kind
	}
	m.current = map[string]any{
		"id":      id,
		"kind":    kind,
		"label":   label,
		"pid":     os.Getpid(),
		"started": time.Now().Unix(),
		"log":     logPath,
	}
	m.cancel = cancel
	m.owned = true
	m.saveCurrent()
	// A backup names its directory after this id, so the UI row and its log
	// share one name, exactly as the forked child's environment did.
	_ = os.Setenv("XTRACHAIN_JOB_ID", id)
	m.mu.Unlock()

	m.Log.Infof("started job %s (pid %d)", id, os.Getpid())

	go m.execute(ctx, cancel, handle, code, id)
	return id, nil
}

func (m *Manager) execute(ctx context.Context, cancel context.CancelFunc, out *os.File, code func(context.Context, *os.File) int, id string) {
	rc := 1
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				fmt.Fprintf(out, "FATAL: %v\n", recovered)
				rc = 1
			}
		}()
		rc = code(ctx, out)
	}()
	_ = out.Close()
	cancel()

	m.mu.Lock()
	entry := m.current
	if entry == nil {
		m.mu.Unlock()
		return
	}
	for key, value := range entry {
		entry[key] = value
	}
	finished := time.Now().Unix()
	started, _ := entry["started"].(int64)
	entry["finished"] = finished
	entry["seconds"] = finished - started
	entry["exit"] = rc
	if rc != 0 {
		entry["status"] = "failed"
	} else {
		entry["status"] = "ok"
	}

	m.history = append(m.history, entry)
	for len(m.history) > keepHistory {
		m.history = m.history[1:]
	}
	m.current = nil
	m.cancel = nil
	m.owned = false
	_ = os.Unsetenv("XTRACHAIN_JOB_ID")
	m.saveCurrent()
	m.saveHistory()
	m.mu.Unlock()

	m.Log.Infof("job %s finished with exit %d", id, rc)
}

// Poll reaps a finished job. It returns the running job while it is still
// alive, and nil once it has finished or was left behind by a previous process.
func (m *Manager) Poll() map[string]any {
	m.mu.Lock()
	if m.current == nil {
		m.mu.Unlock()
		return nil
	}
	if m.owned {
		current := m.current
		m.mu.Unlock()
		return current
	}
	pid, _ := numberValue(m.current["pid"])
	m.mu.Unlock()

	if Alive(int(pid)) {
		return m.CurrentJob()
	}

	// A job written by a process that is gone will never finish: record it so
	// the UI stops showing it, exactly as the Perl version did.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == nil {
		return nil
	}
	entry := m.current
	finished := time.Now().Unix()
	entry["finished"] = finished
	started, _ := numberValue(entry["started"])
	entry["seconds"] = finished - started
	entry["exit"] = 0
	entry["status"] = "ok"
	m.history = append(m.history, entry)
	for len(m.history) > keepHistory {
		m.history = m.history[1:]
	}
	m.current = nil
	m.saveCurrent()
	m.saveHistory()
	return nil
}

// Cancel stops the running job.
func (m *Manager) Cancel() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == nil {
		return false, "nothing to cancel"
	}
	id, _ := m.current["id"].(string)
	if m.cancel != nil {
		m.cancel()
	}
	m.Log.Warnf("sent TERM to job %s", id)
	return true, ""
}

// LogPath is a job's log file, or "" for an id that is not a safe filename.
func (m *Manager) LogPath(id string) string {
	if !idPattern.MatchString(id) {
		return ""
	}
	return filepath.Join(m.Dir, "logs", id+".log")
}

// LogTail is the last max bytes of a job log, for the UI panel. A partial first
// line is dropped, so the panel never starts mid-word.
func (m *Manager) LogTail(id string, max int64) string {
	if max <= 0 {
		max = 20000
	}
	path := m.LogPath(id)
	if path == "" || !isFile(path) {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return ""
	}

	size := info.Size()
	if size > max {
		if _, seekErr := file.Seek(size-max, io.SeekStart); seekErr != nil {
			return ""
		}
		// The first line begins mid-word: drop it.
		reader := bufio.NewReader(file)
		if _, readErr := reader.ReadString('\n'); readErr != nil {
			return ""
		}
		body, readErr := io.ReadAll(reader)
		if readErr != nil {
			return ""
		}
		return string(body)
	}

	body, err := io.ReadAll(file)
	if err != nil {
		return ""
	}
	return string(body)
}

// LogText is the whole job log, for the UI's Download button. The second result
// is false when there is no such log, so the caller can answer 404.
func (m *Manager) LogText(id string) (string, bool) {
	path := m.LogPath(id)
	if path == "" || !isFile(path) {
		return "", false
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(body), true
}

func numberValue(value any) (int64, bool) {
	switch number := value.(type) {
	case float64:
		return int64(number), true
	case int64:
		return number, true
	case int:
		return int64(number), true
	case json.Number:
		parsed, err := number.Int64()
		return parsed, err == nil
	}
	return 0, false
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
