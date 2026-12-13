package activity

import (
	"testing"
)

// TestAddFinishListClear drives the whole life of the log: an action is added
// as started, then marked done, listed newest first, and finally cleared.
func TestAddFinishListClear(t *testing.T) {
	dir := t.TempDir()

	Add(dir, Entry{User: "admin", Action: "delete", Detail: "delete one", Job: "job-1"})
	Add(dir, Entry{User: "admin", Action: "validate", Detail: "validate newest", Job: "job-2"})

	list := List(dir, 10)
	if len(list) != 2 {
		t.Fatalf("len = %d, want 2", len(list))
	}
	if list[0].Action != "validate" {
		t.Errorf("newest first: got %q", list[0].Action)
	}
	if list[0].Status != "started" {
		t.Errorf("a job action starts as started, got %q", list[0].Status)
	}

	Finish(dir, "job-1", "ok")
	list = List(dir, 10)
	var got string
	for _, entry := range list {
		if entry.Job == "job-1" {
			got = entry.Status
		}
	}
	if got != "ok" {
		t.Errorf("finish should set ok, got %q", got)
	}

	// The log survives a reload, because it lives in a file.
	if again := List(dir, 10); len(again) != 2 {
		t.Errorf("a reload should keep 2 entries, got %d", len(again))
	}

	if limited := List(dir, 1); len(limited) != 1 || limited[0].Action != "validate" {
		t.Errorf("limit = %v, want only the newest", limited)
	}

	if err := Clear(dir); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if left := List(dir, 10); len(left) != 0 {
		t.Errorf("after clear = %d entries, want 0", len(left))
	}
}

// TestFinishUnknownJobDoesNothing keeps a miss from rewriting the file.
func TestFinishUnknownJobDoesNothing(t *testing.T) {
	dir := t.TempDir()
	Add(dir, Entry{User: "admin", Action: "restore", Detail: "restore one", Job: "job-1"})
	Finish(dir, "not-a-job", "failed")
	list := List(dir, 10)
	if len(list) != 1 || list[0].Status != "started" {
		t.Errorf("an unknown job must not change the log: %v", list)
	}
}
