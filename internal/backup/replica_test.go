package backup_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Roaphy/xtrachain/internal/testutil"
)

// TestReplicaAddsSlaveInfo is the whole point of the setting: a host that is a
// replica must hand xtrabackup --slave-info, and one that is not must not. The
// flag is recorded in manager.json, so the backup says what it holds.
func TestReplicaAddsSlaveInfo(t *testing.T) {
	requireUnix(t)

	for _, tc := range []struct {
		mode string
		want bool
	}{
		{"on", true},
		{"off", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := testutil.Workspace(t)
			worker := newBackup(t, dir, map[string]any{"replica": tc.mode}, false, false)

			if got := worker.ReplicaInfo().On; got != tc.want {
				t.Fatalf("ReplicaInfo().On = %v, want %v", got, tc.want)
			}
			if rc, err := worker.TakeFull(); err != nil || rc != 0 {
				t.Fatalf("take full = %d, %v", rc, err)
			}

			entries := mustEntries(t, worker)
			if len(entries) != 1 {
				t.Fatalf("entries = %d, want 1", len(entries))
			}
			_, used := entries[0].Meta["slave_info"]
			if used != tc.want {
				t.Fatalf("manager.json has slave_info = %v, want %v", used, tc.want)
			}
		})
	}
}

// TestReplicaAutoDetectsFromTheDatadir covers the check that needs no MySQL
// client: the relay log of a replica is enough to turn the flag on, and a plain
// datadir keeps it off.
func TestReplicaAutoDetectsFromTheDatadir(t *testing.T) {
	requireUnix(t)
	// No MySQL client on PATH: the test must not reach a server on this host.
	t.Setenv("PATH", t.TempDir())

	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)
	if info := worker.ReplicaInfo(); info.On {
		t.Fatalf("an empty datadir was read as a replica: %s", info.Why)
	}

	// No MySQL client is installed in a bare test workspace, so the detection
	// falls through to the relay log.
	index := filepath.Join(worker.Config.Datadir(), "xbm-db-test-relay-bin.index")
	if err := os.WriteFile(index, []byte("./xbm-db-test-relay-bin.000002\n"), 0o644); err != nil {
		t.Fatalf("cannot write the relay log index: %v", err)
	}
	info := worker.ReplicaInfo()
	if !info.On {
		t.Fatal("a relay log index was not read as a replica")
	}
	if !strings.Contains(info.Why, "relay log") {
		t.Fatalf("why = %q, want the relay log named", info.Why)
	}
}
