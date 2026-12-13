package server

import (
	"testing"

	"github.com/Roaphy/xtrachain/internal/activity"
)

func TestFinishActivitiesMarksAStaleStartedLine(t *testing.T) {
	dir := t.TempDir()
	activity.Add(dir, activity.Entry{
		User:   "admin",
		Action: "inc",
		Detail: "incremental backup",
		Job:    "20261213-222505-inc",
	})

	finishActivities(dir, []map[string]any{
		{"id": "20261213-222505-inc", "status": "failed"},
	})

	entries := activity.List(dir, 10)
	if len(entries) != 1 {
		t.Fatalf("activity = %d entries, want 1", len(entries))
	}
	if entries[0].Status != "failed" {
		t.Errorf("status = %q, want failed", entries[0].Status)
	}
}

func TestFinishActivitiesLeavesARunningJobAlone(t *testing.T) {
	dir := t.TempDir()
	activity.Add(dir, activity.Entry{Action: "inc", Job: "job-1"})

	finishActivities(dir, []map[string]any{
		{"id": "job-1", "status": "running"},
	})

	entries := activity.List(dir, 10)
	if entries[0].Status != "started" {
		t.Errorf("status = %q, want started", entries[0].Status)
	}
}
