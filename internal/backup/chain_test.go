package backup_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Roaphy/xtrachain/internal/backup"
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

// TestFailedFullKeepsTheChain: a full backup that failed or was cancelled is
// not part of the chain, so the next increment still goes on from the last
// backup that finished. No new full is needed for that.
func TestFailedFullKeepsTheChain(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("first full = %d, %v", rc, err)
	}
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("first increment = %d, %v", rc, err)
	}

	t.Setenv("XTRACHAIN_MOCK_FAIL", "1")
	t.Setenv("XTRACHAIN_MOCK_FAIL_KIND", "full")
	testutil.Tick()
	if rc, _ := worker.TakeFull(); rc == 0 {
		t.Fatal("the second full was meant to fail")
	}
	if why := worker.ChainState().FullRequired(); why != "" {
		t.Fatalf("a failed full must not force a full backup: %s", why)
	}

	os.Unsetenv("XTRACHAIN_MOCK_FAIL")
	os.Unsetenv("XTRACHAIN_MOCK_FAIL_KIND")
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("an increment after a failed full = %d, %v; want it to run", rc, err)
	}

	entries, err := worker.Entries()
	if err != nil {
		t.Fatalf("entries: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4", len(entries))
	}
	newest := entries[3]
	if got, want := newest.Meta["basedir"], entries[1].Name; got != want {
		t.Fatalf("the new increment is based on %v, want the last good increment %s", got, want)
	}
	if rc, err := worker.Verify(newest.Name); err != nil || rc != 0 {
		t.Fatalf("verify = %d, %v", rc, err)
	}
}

// TestBrokenChainStopsTheIncrement: the check before an increment is what
// protects the chain, not the presence of a failed full. When the last good
// increment does not continue its base, the increment is refused.
func TestBrokenChainStopsTheIncrement(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("full = %d, %v", rc, err)
	}
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("increment = %d, %v", rc, err)
	}

	entries, err := worker.Entries()
	if err != nil {
		t.Fatalf("entries: %v", err)
	}
	tip := entries[len(entries)-1]
	broken := "backup_type = incremental\nfrom_lsn = 999\nto_lsn = 1000\n"
	if writeErr := os.WriteFile(filepath.Join(tip.Dir, "xtrabackup_checkpoints"), []byte(broken), 0o644); writeErr != nil {
		t.Fatalf("cannot break the checkpoints: %v", writeErr)
	}

	testutil.Tick()
	rc, err := worker.TakeIncremental()
	if rc == 0 || err == nil {
		t.Fatalf("an increment on a broken chain = %d, %v; want a refusal", rc, err)
	}
	if !strings.Contains(err.Error(), "is broken") || !strings.Contains(err.Error(), tip.Name) {
		t.Fatalf("the refusal must name the broken chain: %v", err)
	}
}

// fakeFull writes the directory of a finished full backup, as the mock would have
// left it.
func fakeFull(t *testing.T, root, name, toLSN string) {
	t.Helper()

	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", dir, err)
	}
	meta, err := json.Marshal(map[string]any{
		"name": name, "type": "full", "status": "ok",
		"compress": "none", "encrypt": "none",
	})
	if err != nil {
		t.Fatalf("cannot encode the metadata: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manager.json"), meta, 0o644); err != nil {
		t.Fatalf("cannot write manager.json: %v", err)
	}
	checkpoints := "backup_type = full\nfrom_lsn = 0\nto_lsn = " + toLSN + "\n"
	if err := os.WriteFile(filepath.Join(dir, "xtrabackup_checkpoints"), []byte(checkpoints), 0o644); err != nil {
		t.Fatalf("cannot write the checkpoints: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ibdata1"), []byte("pages\n"), 0o644); err != nil {
		t.Fatalf("cannot write ibdata1: %v", err)
	}
}

// TestChainFollowsBasedirNotNames: a full backup taken in the same second sorts
// in front of an increment that belongs to the older chain. The chain must keep
// following the basedir the increment recorded.
func TestChainFollowsBasedirNotNames(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("full = %d, %v", rc, err)
	}
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("increment = %d, %v", rc, err)
	}

	entries, err := worker.Entries()
	if err != nil {
		t.Fatalf("entries: %v", err)
	}
	full, inc := entries[0], entries[1]
	root, err := worker.Root()
	if err != nil {
		t.Fatalf("root: %v", err)
	}

	// Same second as the increment, so the new full sorts in front of it.
	collision := inc.Name[:len(inc.Name)-len("inc")] + "full"
	fakeFull(t, root, collision, "9000")

	chain, err := worker.ChainFor(inc.Name)
	if err != nil {
		t.Fatalf("chain: %v", err)
	}
	if len(chain) != 2 || chain[0].Name != full.Name || chain[1].Name != inc.Name {
		t.Fatalf("chain = %v, want %s then %s", names(chain), full.Name, inc.Name)
	}
	if problems, err := worker.ChainProblems(inc.Name); err != nil || len(problems) != 0 {
		t.Fatalf("problems = %v, %v; want none", problems, err)
	}
}

// TestPruneFollowsBasedirNotNames: a full taken in the same second as an
// increment sorts in front of it, so grouping by names would put the increment
// under the wrong full. Prune must group it under the full it was taken from.
func TestPruneFollowsBasedirNotNames(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, true)
	root := worker.Config.BackupRoot()

	older := "20260101-100000-full"
	inc := "20260101-100001-inc"
	newer := "20260101-100001-full" // same second as the increment, sorts first
	fakeFull(t, root, older, "10")
	fakeInc(t, root, inc, older)
	fakeFull(t, root, newer, "20")

	if rc, err := worker.Prune(1, true); err != nil || rc != 0 {
		t.Fatalf("prune = %d, %v", rc, err)
	}
	for _, name := range []string{older, inc} {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			t.Errorf("%s should be pruned with its own chain", name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, newer)); err != nil {
		t.Errorf("the newest chain should stay: %v", err)
	}
}

// names is the names of the chain, for a failure message.
func names(chain []*backup.Entry) []string {
	out := make([]string, 0, len(chain))
	for _, entry := range chain {
		out = append(out, entry.Name)
	}
	return out
}

// TestValidateAfterAFailedFull: validate proves the last good chain restores
// after a full backup failed, and it refuses the failed backup itself.
func TestValidateAfterAFailedFull(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("full = %d, %v", rc, err)
	}
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("increment = %d, %v", rc, err)
	}

	t.Setenv("XTRACHAIN_MOCK_FAIL", "1")
	t.Setenv("XTRACHAIN_MOCK_FAIL_KIND", "full")
	testutil.Tick()
	if rc, _ := worker.TakeFull(); rc == 0 {
		t.Fatal("the second full was meant to fail")
	}
	os.Unsetenv("XTRACHAIN_MOCK_FAIL")
	os.Unsetenv("XTRACHAIN_MOCK_FAIL_KIND")

	entries, err := worker.Entries()
	if err != nil {
		t.Fatalf("entries: %v", err)
	}
	good, failed := entries[1], entries[2]

	if rc, err := worker.Validate(good.Name); err != nil || rc != 0 {
		t.Fatalf("validate of %s = %d, %v; want it to pass", good.Name, rc, err)
	}
	if rc, _ := worker.Validate(failed.Name); rc == 0 {
		t.Fatalf("validate of the failed full %s passed; want a refusal", failed.Name)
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
