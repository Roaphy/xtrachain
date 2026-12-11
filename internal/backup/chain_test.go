package backup_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Roaphy/xtrachain/internal/testutil"
)

// fakeInc writes the directory and manager.json of an increment that points at
// base. It is a backup as the tool would have left it, without running the mock.
func fakeInc(t *testing.T, root, name, base string) {
	t.Helper()

	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", dir, err)
	}
	meta, err := json.Marshal(map[string]any{
		"name": name, "type": "inc", "status": "ok", "basedir": base,
		"compress": "none", "encrypt": "none",
	})
	if err != nil {
		t.Fatalf("cannot encode the metadata: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manager.json"), meta, 0o644); err != nil {
		t.Fatalf("cannot write manager.json: %v", err)
	}
	checkpoints := "backup_type = incremental\nfrom_lsn = 2\nto_lsn = 3\n"
	if err := os.WriteFile(filepath.Join(dir, "xtrabackup_checkpoints"), []byte(checkpoints), 0o644); err != nil {
		t.Fatalf("cannot write the checkpoints: %v", err)
	}
}

// TestFailedFullNeedsANewFull: a full backup that did not finish is never the
// base of the next increment. The next run must be a full, and an increment is
// refused until one has finished.
func TestFailedFullNeedsANewFull(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("first full = %d, %v", rc, err)
	}

	t.Setenv("XTRACHAIN_MOCK_FAIL", "1")
	t.Setenv("XTRACHAIN_MOCK_FAIL_KIND", "full")
	testutil.Tick()
	if rc, _ := worker.TakeFull(); rc == 0 {
		t.Fatal("the second full was meant to fail")
	}

	why := worker.ChainState().FullRequired()
	if why == "" {
		t.Fatal("a failed full must mark that a full backup is needed")
	}
	if rc, err := worker.TakeIncremental(); rc == 0 || err == nil {
		t.Fatalf("an increment after a failed full = %d, %v; want a refusal", rc, err)
	}

	// A full that finishes clears the mark, and increments work again.
	os.Unsetenv("XTRACHAIN_MOCK_FAIL")
	os.Unsetenv("XTRACHAIN_MOCK_FAIL_KIND")
	testutil.Tick()
	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("the recovery full = %d, %v", rc, err)
	}
	if why := worker.ChainState().FullRequired(); why != "" {
		t.Fatalf("a finished full left the marker: %s", why)
	}
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("the increment after the recovery full = %d, %v", rc, err)
	}
}

// TestDeleteGuardFollowsTheChain: the refused delete names the backups whose
// chain really starts at this one. A failed full has no chain, so it can go even
// when increments taken after it are still in the list.
func TestDeleteGuardFollowsTheChain(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, err := worker.TakeFull(); rc != 0 || err != nil {
		t.Fatalf("the base full = %d, %v", rc, err)
	}
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); rc != 0 || err != nil {
		t.Fatalf("the increment = %d, %v", rc, err)
	}

	t.Setenv("XTRACHAIN_MOCK_FAIL", "1")
	t.Setenv("XTRACHAIN_MOCK_FAIL_KIND", "full")
	testutil.Tick()
	if rc, _ := worker.TakeFull(); rc == 0 {
		t.Fatal("the second full was meant to fail")
	}
	os.Unsetenv("XTRACHAIN_MOCK_FAIL")
	os.Unsetenv("XTRACHAIN_MOCK_FAIL_KIND")

	entries := mustEntries(t, worker)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	base, failed := entries[0], entries[2]
	if failed.Type != "full" || failed.Name == base.Name {
		t.Fatalf("entries = %v, want the failed full last", entries)
	}

	// An increment that belongs to the first full but sorts after the failed
	// full: the case where the name order says one thing and the chain another.
	fakeInc(t, worker.Config.BackupRoot(), "20991231-235959-inc", base.Name)
	if again := mustEntries(t, worker); len(again) != 4 {
		t.Fatalf("entries = %d, want 4 with the added increment", len(again))
	}

	if rc, err := worker.DeleteBackup(failed.Name); err != nil || rc != 0 {
		t.Fatalf("deleting the failed full = %d, %v; it is not the base of anything", rc, err)
	}

	// The real base is still refused, and the message names its increments.
	if rc, _ := worker.DeleteBackup(base.Name); rc == 0 {
		t.Fatal("deleting a base with increments must be refused")
	}
}
