// Package activity keeps a short, human-readable log of the actions taken in
// the web UI, so an operator can see who deleted, restored or validated what,
// and how each action ended.
//
// The log is one JSON file in the state directory. Every read and write goes to
// that file, so a CLI process and the UI process never see a stale copy.
package activity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FileName is the log's file inside the state directory.
const FileName = "activity.json"

// keep is how many entries are kept; the oldest ones fall off the front.
const keep = 500

// Entry is one action.
type Entry struct {
	Time   int64  `json:"time"`
	User   string `json:"user"`
	Action string `json:"action"`
	Detail string `json:"detail"`
	Status string `json:"status"`
	Job    string `json:"job,omitempty"`
}

// mu serializes every read and write in this process: several request handlers
// may touch the log at once.
var mu sync.Mutex

// File is the log's path inside a state directory.
func File(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, FileName)
}

func read(dir string) []Entry {
	path := File(dir)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var entries []Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	return entries
}

func write(dir string, entries []Entry) {
	path := File(dir)
	if path == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	body, err := json.MarshalIndent(entries, "", "   ")
	if err != nil {
		return
	}
	body = append(body, '\n')

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

// Add appends one action, filling the time and a "started" status when unset.
func Add(dir string, entry Entry) {
	if dir == "" {
		return
	}
	if entry.Time == 0 {
		entry.Time = time.Now().Unix()
	}
	if entry.Status == "" {
		entry.Status = "started"
	}

	mu.Lock()
	defer mu.Unlock()
	entries := read(dir)
	entries = append(entries, entry)
	if len(entries) > keep {
		entries = entries[len(entries)-keep:]
	}
	write(dir, entries)
}

// Finish records the outcome of a job's action, if one is still "started".
func Finish(dir, job, status string) {
	if dir == "" || job == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	entries := read(dir)
	changed := false
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Job == job && entries[i].Status == "started" {
			entries[i].Status = status
			changed = true
			break
		}
	}
	if changed {
		write(dir, entries)
	}
}

// List returns up to limit entries, newest first.
func List(dir string, limit int) []Entry {
	mu.Lock()
	defer mu.Unlock()
	entries := read(dir)
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	out := make([]Entry, len(entries))
	for i := range entries {
		out[i] = entries[len(entries)-1-i]
	}
	return out
}

// Clear removes the log.
func Clear(dir string) error {
	if dir == "" {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	err := os.Remove(File(dir))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
