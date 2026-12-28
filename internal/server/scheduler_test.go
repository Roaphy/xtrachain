package server_test

import (
	"os"
	"testing"
	"time"

	"github.com/Roaphy/xtrachain/internal/testutil"
)

// TestScheduledBackupPrunesOldChains: a scheduled backup applies the retention
// policy when it succeeds, so old chains are removed without a manual prune.
func TestScheduledBackupPrunesOldChains(t *testing.T) {
	t.Setenv("MYSQL_PWD", "test-password")
	f := newFixtureWith(t, true, map[string]any{
		"retention": map[string]any{"full_backups": 1},
		"health":    map[string]any{"enabled": false},
	})
	worker := backupWorker(t, f)
	if worker == nil {
		return
	}

	// Two chains exist before the scheduled backup, more than the one kept.
	for i := 0; i < 2; i++ {
		if rc, err := worker.TakeFull(); err != nil || rc != 0 {
			t.Fatalf("take full = %d, %v", rc, err)
		}
		testutil.Tick()
	}
	before, err := worker.Entries()
	if err != nil || len(before) != 2 {
		t.Fatalf("entries before = %d, %v, want 2", len(before), err)
	}
	oldest := before[0].Name

	// The schedule has no runs yet, so a full backup is due now.
	f.server.Tick()

	deadline := time.Now().Add(30 * time.Second)
	for f.server.Jobs().CurrentJob() != nil || len(f.server.Jobs().HistoryList()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the scheduled backup did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}

	last := f.server.Jobs().LastHistory()
	if status, _ := last["status"].(string); status != "ok" {
		id, _ := last["id"].(string)
		logText, _ := f.server.Jobs().LogText(id)
		t.Fatalf("scheduled backup status = %v, want ok:\n%s", last["status"], logText)
	}

	after, err := worker.Entries()
	if err != nil || len(after) != 1 {
		t.Fatalf("entries after = %d, %v, want 1", len(after), err)
	}
	if after[0].Name == oldest {
		t.Errorf("the old chain %s was not removed", oldest)
	}
	if _, err := os.Stat(before[0].Dir); err == nil {
		t.Errorf("the old chain directory %s still exists", before[0].Dir)
	}
}
