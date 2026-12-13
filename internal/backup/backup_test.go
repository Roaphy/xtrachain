package backup_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	bk "github.com/Roaphy/xtrachain/internal/backup"
	"github.com/Roaphy/xtrachain/internal/crypto"
	"github.com/Roaphy/xtrachain/internal/log"
	"github.com/Roaphy/xtrachain/internal/run"
	"github.com/Roaphy/xtrachain/internal/testutil"
)

func devNull(t *testing.T) *os.File {
	t.Helper()
	handle, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("cannot open %s: %v", os.DevNull, err)
	}
	return handle
}

func newBackup(t *testing.T, dir string, overrides map[string]any, force, yes bool) *bk.Backup {
	t.Helper()

	cfg := testutil.NewConfig(t, dir, overrides)
	logger := log.New(cfg.LogFile(), false)
	null := devNull(t)
	logger.SetOutput(null, null)

	worker := bk.New(cfg, logger, run.New(logger, false))
	worker.Force = force
	worker.Yes = yes
	return worker
}

func requireUnix(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the mock xtrabackup is a shell script")
	}
}

func mustEntries(t *testing.T, worker *bk.Backup) []*bk.Entry {
	t.Helper()
	entries, err := worker.Entries()
	if err != nil {
		t.Fatalf("entries: %v", err)
	}
	return entries
}

// TestFullAndIncrementalChain is t/20: a full backup, two increments that
// continue each other, and the chain metadata the UI reads.
func TestFullAndIncrementalChain(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("take full = %d, %v", rc, err)
	}

	entries := mustEntries(t, worker)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	full := entries[0]
	if full.Type != "full" {
		t.Errorf("type = %q, want full", full.Type)
	}
	if status, _ := full.Meta["status"].(string); status != "ok" {
		t.Errorf("status = %v, want ok", full.Meta["status"])
	}
	for _, name := range []string{"manager.json", "xtrabackup_checkpoints"} {
		if _, err := os.Stat(filepath.Join(full.Dir, name)); err != nil {
			t.Errorf("%s should exist: %v", name, err)
		}
	}
	if !strings.Contains(testutil.Slurp(t, filepath.Join(full.Dir, "xtrabackup_checkpoints")), "backup_type = full") {
		t.Error("the checkpoints should say full")
	}
	if bytes, _ := full.Meta["bytes"].(float64); bytes <= 0 {
		t.Errorf("bytes = %v, want the size recorded", full.Meta["bytes"])
	}
	if full.Checkpoints["to_lsn"] == "" {
		t.Error("the full should have a to_lsn")
	}
	if _, ok := worker.EntryTime(full); !ok {
		t.Error("the backup should have a timestamp for the UI")
	}

	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("take incremental = %d, %v", rc, err)
	}

	entries = mustEntries(t, worker)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	inc := entries[1]
	if inc.Type != "inc" {
		t.Errorf("type = %q, want inc", inc.Type)
	}
	if inc.Checkpoints["from_lsn"] != full.Checkpoints["to_lsn"] {
		t.Errorf("from_lsn = %q, want the full's to_lsn %q", inc.Checkpoints["from_lsn"], full.Checkpoints["to_lsn"])
	}
	if basedir, _ := inc.Meta["basedir"].(string); basedir != full.Name {
		t.Errorf("basedir = %v, want %q", inc.Meta["basedir"], full.Name)
	}

	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("second incremental = %d, %v", rc, err)
	}
	entries = mustEntries(t, worker)
	inc2 := entries[2]
	if inc2.Checkpoints["from_lsn"] != inc.Checkpoints["to_lsn"] {
		t.Error("the second increment should continue the first")
	}
	if basedir, _ := inc2.Meta["basedir"].(string); basedir != inc.Name {
		t.Errorf("basedir = %q, want %q", basedir, inc.Name)
	}

	if !worker.Restorable(inc2) || !worker.Usable(inc2) {
		t.Error("the newest backup should be restorable and usable")
	}
	if tip := worker.ChainTip(); tip == nil || tip.Name != inc2.Name {
		t.Errorf("chain tip = %v, want %q", tip, inc2.Name)
	}
	if rc, err := worker.Verify(inc2.Name); err != nil || rc != 0 {
		t.Errorf("verify = %d, %v", rc, err)
	}
	if chain, err := worker.ChainFor(inc2.Name); err != nil || len(chain) != 3 {
		t.Errorf("chain = %d, %v, want 3", len(chain), err)
	}
	if found := worker.Find(inc.Name); found == nil || found.Name != inc.Name {
		t.Error("find() should locate a backup by name")
	}

	// The option file that carries the MySQL password must be short-lived and
	// stay in the temp directory, and the password never reaches argv.
	calls := testutil.MockCalls(t)
	if len(calls) < 3 {
		t.Errorf("the mock was called %d times, want at least 3", len(calls))
	}
	for _, call := range calls {
		if strings.Contains(call, "password=") {
			t.Errorf("a password reached a command line: %s", call)
		}
	}
	defaultsLog := filepath.Join(os.Getenv("XTRACHAIN_MOCK_STATE"), "defaults.log")
	used := testutil.Slurp(t, defaultsLog)
	if used == "" {
		t.Fatal("every backup should be handed a --defaults-file")
	}
	tmp := os.Getenv("TMPDIR")
	for _, line := range strings.Split(strings.TrimRight(used, "\n"), "\n") {
		if !strings.HasPrefix(line, tmp) {
			t.Errorf("the option file %q is outside the temp directory", line)
		}
		if _, err := os.Stat(line); err == nil {
			t.Errorf("the option file %q was left behind", line)
		}
	}
	leftovers, _ := filepath.Glob(filepath.Join(tmp, "xtrachain-*"))
	if len(leftovers) != 0 {
		t.Errorf("temporary defaults files left: %v", leftovers)
	}

	meta := testutil.ReadJSON(t, filepath.Join(inc2.Dir, "manager.json"))
	if meta["name"] != inc2.Name || meta["type"] != "inc" {
		t.Errorf("manager.json = %v", meta)
	}
}

// TestFailedBackupIsNotRestorable is t/30: a failed run leaves a directory that
// nothing may be built on, and the chain skips it.
func TestFailedBackupIsNotRestorable(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	t.Setenv("XTRACHAIN_MOCK_FAIL", "1")
	if rc, err := worker.TakeFull(); err != nil || rc != 1 {
		t.Fatalf("a failing full backup = %d, %v, want 1", rc, err)
	}
	entries := mustEntries(t, worker)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want the failed directory", len(entries))
	}
	if worker.Restorable(entries[0]) {
		t.Error("a failed backup must not be restorable")
	}
	if tip := worker.ChainTip(); tip != nil {
		t.Errorf("chain tip = %v, want none", tip.Name)
	}
	if rc, _ := worker.Verify(entries[0].Name); rc == 0 {
		t.Error("a failed backup must not verify")
	}

	// Backup names have second resolution, so the next run needs a new second.
	testutil.Tick()
	t.Setenv("XTRACHAIN_MOCK_FAIL", "")
	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("a good full backup = %d, %v", rc, err)
	}
	entries = mustEntries(t, worker)
	good := entries[len(entries)-1]

	t.Setenv("XTRACHAIN_MOCK_FAIL", "1")
	t.Setenv("XTRACHAIN_MOCK_FAIL_KIND", "inc")
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 1 {
		t.Fatalf("a failing incremental = %d, %v", rc, err)
	}
	tip := worker.ChainTip()
	if tip == nil || tip.Name != good.Name {
		t.Errorf("chain tip = %v, want the last good full %q", tip, good.Name)
	}
}

// TestValidateAndRestore is t/40's core: the chain stages, prepares, checks the
// LSN and copies back into a restore root.
func TestValidateAndRestore(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	entries := mustEntries(t, worker)
	inc := entries[1]

	if rc, err := worker.Validate(inc.Name); err != nil || rc != 0 {
		t.Fatalf("validate = %d, %v", rc, err)
	}

	target := filepath.Join(dir, "restored")
	preserve := false
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: inc.Name, Datadir: target, Preserve: &preserve}); err != nil || rc != 0 {
		t.Fatalf("restore = %d, %v", rc, err)
	}

	if _, err := os.Stat(filepath.Join(target, "ibdata1")); err != nil {
		t.Errorf("the system tablespace should be restored: %v", err)
	}
	data := testutil.Slurp(t, filepath.Join(target, "mock-data.txt"))
	if !strings.Contains(data, "to_lsn="+inc.Checkpoints["to_lsn"]) {
		t.Errorf("restored data = %q, want the increment's to_lsn %q", data, inc.Checkpoints["to_lsn"])
	}

	// A restore ends the chain: the next backup must be a full one.
	if _, err := worker.TakeIncremental(); err == nil {
		t.Error("an increment after a restore must be refused")
	} else if !strings.Contains(err.Error(), "chain was reset") {
		t.Errorf("error = %q, want it to mention the reset chain", err)
	}
}

// TestVerifyAcceptsAPreparedChain: preparing a chain in place moves the base's
// to_lsn past the from_lsn the increment recorded. The chain still restores, so
// verify must not call it broken; the live drill reported exactly that.
func TestVerifyAcceptsAPreparedChain(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}

	entries := mustEntries(t, worker)
	inc := entries[1]
	if rc, err := worker.Verify(inc.Name); err != nil || rc != 0 {
		t.Fatalf("verify before prepare = %d, %v, want 0", rc, err)
	}

	if rc, err := worker.Prepare(inc.Name); err != nil || rc != 0 {
		t.Fatalf("prepare = %d, %v", rc, err)
	}

	entries = mustEntries(t, worker)
	full := entries[0]
	if full.Checkpoints["to_lsn"] != inc.Checkpoints["to_lsn"] {
		t.Fatalf("prepared base ends at %q, want the increment's %q",
			full.Checkpoints["to_lsn"], inc.Checkpoints["to_lsn"])
	}
	if full.Checkpoints["to_lsn"] == inc.Checkpoints["from_lsn"] {
		t.Fatal("the prepared base should have moved past the increment's from_lsn")
	}

	if rc, err := worker.Verify(inc.Name); err != nil || rc != 0 {
		t.Fatalf("verify after prepare = %d, %v, want 0 on a chain that still restores", rc, err)
	}
}

// TestVerifyReportsAnUnappliedIncrement: a prepared base that does not end
// where the newest increment ends is a real problem, and must still be found.
func TestVerifyReportsAnUnappliedIncrement(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	entries := mustEntries(t, worker)
	inc := entries[1]
	if rc, err := worker.Prepare(inc.Name); err != nil || rc != 0 {
		t.Fatalf("prepare = %d, %v", rc, err)
	}

	// Rewind the prepared base, as a half-applied chain would leave it.
	entries = mustEntries(t, worker)
	full := entries[0]
	checkpointFile := filepath.Join(full.Dir, "xtrabackup_checkpoints")
	body := testutil.Slurp(t, checkpointFile)
	body = strings.ReplaceAll(body, "to_lsn = "+inc.Checkpoints["to_lsn"], "to_lsn = "+inc.Checkpoints["from_lsn"])
	if err := os.WriteFile(checkpointFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	if rc, _ := worker.Verify(inc.Name); rc == 0 {
		t.Error("a prepared base that stopped short of the increment must not verify")
	}
}

// stagedDirs lists the staging copies left under the stage root.
func stagedDirs(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(filepath.Join(dir, "backups", ".stage"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("the stage root should be readable: %v", err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// TestValidateProvesThePreparedCopyEndsAtTheTip: the staged copy must end where
// the newest backup of the chain ends, so a chain that leaves an increment out
// cannot pass as restorable. This is the check the restore makes before it
// touches the live datadir, moved to the place where nothing is at risk.
func TestValidateProvesThePreparedCopyEndsAtTheTip(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("second incremental failed")
	}
	entries := mustEntries(t, worker)
	full, inc := entries[0], entries[2]

	worker.KeepStage = true
	if rc, err := worker.Validate(inc.Name); err != nil || rc != 0 {
		t.Fatalf("validate = %d, %v", rc, err)
	}

	staged := stagedDirs(t, dir)
	if len(staged) != 1 {
		t.Fatalf("staged copies = %v, want one kept copy", staged)
	}
	base := filepath.Join(dir, "backups", ".stage", staged[0], full.Name)
	body := testutil.Slurp(t, filepath.Join(base, "xtrabackup_checkpoints"))
	if !strings.Contains(body, "to_lsn = "+inc.Checkpoints["to_lsn"]) {
		t.Errorf("the prepared copy ends at the wrong LSN:\n%s", body)
	}
	if !strings.Contains(body, "full-prepared") {
		t.Errorf("the prepared copy should say full-prepared:\n%s", body)
	}
}

// TestValidateAcceptsAnAlreadyPreparedChain: a prepare in place leaves the base
// prepared, and xtrabackup refuses a second prepare. The chain is still
// restorable, so validate must prove it without preparing it again.
func TestValidateAcceptsAnAlreadyPreparedChain(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	inc := mustEntries(t, worker)[1]

	if rc, err := worker.Prepare(inc.Name); err != nil || rc != 0 {
		t.Fatalf("prepare = %d, %v", rc, err)
	}

	if rc, err := worker.Validate(inc.Name); err != nil || rc != 0 {
		t.Fatalf("validate of a prepared chain = %d, %v, want 0", rc, err)
	}
	if staged := stagedDirs(t, dir); len(staged) != 0 {
		t.Errorf("staged copies = %v, want none after a pass", staged)
	}
}

// TestValidateFailsWhenAnIncrementIsNotApplied: a staged prepare that skips an
// increment must fail the validation and keep the copy for inspection.
func TestValidateFailsWhenAnIncrementIsNotApplied(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	inc := mustEntries(t, worker)[1]

	t.Setenv("XTRACHAIN_MOCK_SKIP_INC", "1")
	if rc, err := worker.Validate(inc.Name); err != nil || rc == 0 {
		t.Fatalf("validate = %d, %v, want 1 for a chain with an unapplied increment", rc, err)
	}
	if staged := stagedDirs(t, dir); len(staged) != 1 {
		t.Errorf("staged copies = %v, want the failed copy kept for inspection", staged)
	}

	// The live chain is untouched, so it still verifies once the mock behaves.
	t.Setenv("XTRACHAIN_MOCK_SKIP_INC", "")
	if rc, err := worker.Verify(inc.Name); err != nil || rc != 0 {
		t.Fatalf("verify = %d, %v, want 0", rc, err)
	}
}

// TestRestoreLeavesTheLiveChainUnprepared: a restore prepares a copy, so the
// live full and increment keep the types their next increment depends on, and
// the staged copy is gone when the restore returns.
func TestRestoreLeavesTheLiveChainUnprepared(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	entries := mustEntries(t, worker)
	full, inc := entries[0], entries[1]

	target := filepath.Join(dir, "restored")
	preserve := false
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: inc.Name, Datadir: target, Preserve: &preserve}); err != nil || rc != 0 {
		t.Fatalf("restore = %d, %v", rc, err)
	}

	if body := testutil.Slurp(t, filepath.Join(full.Dir, "xtrabackup_checkpoints")); !strings.Contains(body, "backup_type = full\n") {
		t.Errorf("the live full backup should still be unprepared:\n%s", body)
	}
	if body := testutil.Slurp(t, filepath.Join(inc.Dir, "xtrabackup_checkpoints")); !strings.Contains(body, "backup_type = incremental") {
		t.Errorf("the live increment should still be an increment:\n%s", body)
	}
	if staged := stagedDirs(t, dir); len(staged) != 0 {
		t.Errorf("staged copies = %v, want none after a restore", staged)
	}

	body := testutil.Slurp(t, filepath.Join(target, "xtrabackup_checkpoints"))
	if !strings.Contains(body, "to_lsn = "+inc.Checkpoints["to_lsn"]) {
		t.Errorf("the restored datadir should end at the increment's to_lsn:\n%s", body)
	}
	if data := testutil.Slurp(t, filepath.Join(target, "mock-data.txt")); !strings.Contains(data, inc.Checkpoints["to_lsn"]) {
		t.Errorf("restored data = %q, want the increment applied", data)
	}
}

// TestRestoreFromAPreparedBaseUsesTheLiveCopy: once prepare ran in place, a
// restore copies from the live base and must still land on the requested LSN.
func TestRestoreFromAPreparedBaseUsesTheLiveCopy(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	inc := mustEntries(t, worker)[1]

	if rc, err := worker.Prepare(inc.Name); err != nil || rc != 0 {
		t.Fatalf("prepare = %d, %v", rc, err)
	}

	target := filepath.Join(dir, "restored")
	preserve := false
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: inc.Name, Datadir: target, Preserve: &preserve}); err != nil || rc != 0 {
		t.Fatalf("restore from a prepared base = %d, %v", rc, err)
	}

	body := testutil.Slurp(t, filepath.Join(target, "xtrabackup_checkpoints"))
	if !strings.Contains(body, "to_lsn = "+inc.Checkpoints["to_lsn"]) {
		t.Errorf("the restored datadir should end at the increment's to_lsn:\n%s", body)
	}
	if staged := stagedDirs(t, dir); len(staged) != 0 {
		t.Errorf("staged copies = %v, want none, because the live copy was used", staged)
	}
}

// TestRestoreRefusesAnExistingDatadir: --force is needed to overwrite data.
func TestRestoreRefusesAnExistingDatadir(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)
	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	entry := mustEntries(t, worker)[0]

	target := filepath.Join(dir, "busy")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep.txt"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}

	preserve := false
	if _, err := worker.Restore(bk.RestoreOptions{Backup: entry.Name, Datadir: target, Preserve: &preserve}); err == nil {
		t.Fatal("a non-empty datadir must be refused without --force")
	} else if !strings.Contains(err.Error(), "--force") {
		t.Errorf("error = %q, want it to name --force", err)
	}

	// The configured datadir is the other allowed target.
	worker.Force = true
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: entry.Name, Datadir: target, Preserve: &preserve}); err != nil || rc != 0 {
		t.Fatalf("restore with force = %d, %v", rc, err)
	}
}

// TestRestoreTargetBounds: a target outside the datadir and restore_roots is
// refused, so a stray API call cannot copy a backup over /etc.
func TestRestoreTargetBounds(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	for _, target := range []string{"/etc", "relative/path", "/var/lib/../etc"} {
		if err := worker.CheckRestoreTarget(target); err == nil {
			t.Errorf("CheckRestoreTarget(%q) should be refused", target)
		}
	}
	if err := worker.CheckRestoreTarget(filepath.Join(dir, "datadir")); err != nil {
		t.Errorf("the configured datadir should be allowed: %v", err)
	}
	if err := worker.CheckRestoreTarget(filepath.Join(dir, "restored")); err != nil {
		t.Errorf("a directory under restore_roots should be allowed: %v", err)
	}
	if err := worker.CheckRestoreTarget("/tmp/not-configured"); err == nil {
		t.Error("an unrelated absolute path should be refused")
	}
}

// TestEncryptionRoundTrip is t/45: every algorithm writes a key of its own
// length, hides the data, and restores in clear.
func TestEncryptionRoundTrip(t *testing.T) {
	requireUnix(t)

	lengths := map[string]int{"AES128": 16, "AES192": 24, "AES256": 32}
	for algorithm, want := range lengths {
		t.Run(algorithm, func(t *testing.T) {
			dir := testutil.Workspace(t)
			worker := newBackup(t, dir, map[string]any{"encrypt": algorithm}, false, false)

			if rc, err := worker.TakeFull(); err != nil || rc != 0 {
				t.Fatalf("take full = %d, %v", rc, err)
			}
			entry := mustEntries(t, worker)[0]
			if meta, _ := entry.Meta["encrypt"].(string); meta != algorithm {
				t.Errorf("the backup records encrypt=%v", entry.Meta["encrypt"])
			}

			keyFile, _ := entry.Meta["encrypt_key_file"].(string)
			if keyFile == "" {
				t.Fatal("the backup should record its key file")
			}
			key := strings.TrimRight(testutil.Slurp(t, keyFile), "\n")
			if len(key) != want {
				t.Errorf("key length = %d, want %d", len(key), want)
			}
			if info, err := os.Stat(keyFile); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("the key file should be mode 0600: %v", err)
			}
			id, _ := entry.Meta["encrypt_key_id"].(string)
			if id == "" {
				t.Error("the backup should record its key id")
			} else if stored := worker.Config.StoredEncryptKey(id); stored == "" {
				t.Error("the key should be in the key store")
			}

			if _, err := os.Stat(filepath.Join(entry.Dir, "ibdata1.xbcrypt")); err != nil {
				t.Error("the backup should hold ciphertext")
			}
			if _, err := os.Stat(filepath.Join(entry.Dir, "ibdata1")); err == nil {
				t.Error("and not the plain file")
			}

			if rc, err := worker.Validate(entry.Name); err != nil || rc != 0 {
				t.Fatalf("validate = %d, %v", rc, err)
			}
			if _, err := os.Stat(filepath.Join(entry.Dir, "ibdata1.xbcrypt")); err != nil {
				t.Error("validate must not decrypt the live chain")
			}

			target := filepath.Join(dir, "restored")
			preserve := false
			if rc, err := worker.Restore(bk.RestoreOptions{Backup: entry.Name, Datadir: target, Preserve: &preserve}); err != nil || rc != 0 {
				t.Fatalf("restore = %d, %v", rc, err)
			}
			if _, err := os.Stat(filepath.Join(target, "ibdata1")); err != nil {
				t.Error("the system tablespace should come back in clear")
			}
			left, _ := filepath.Glob(filepath.Join(target, "*.xbcrypt"))
			if len(left) != 0 {
				t.Errorf("ciphertext left in the restored datadir: %v", left)
			}
		})
	}
}

// TestCompressedAndEncryptedChain: compress first, encrypt second, and undo both
// in the opposite order.
func TestCompressedAndEncryptedChain(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, map[string]any{"encrypt": "AES256", "compress": "zstd"}, false, false)

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("take full = %d, %v", rc, err)
	}
	testutil.Tick()
	if rc, err := worker.TakeIncremental(); err != nil || rc != 0 {
		t.Fatalf("take incremental = %d, %v", rc, err)
	}

	entries := mustEntries(t, worker)
	full, inc := entries[0], entries[1]
	if meta, _ := full.Meta["compress"].(string); meta != "zstd" {
		t.Errorf("compress = %v", full.Meta["compress"])
	}
	if _, err := os.Stat(filepath.Join(full.Dir, "ibdata1.zst.xbcrypt")); err != nil {
		t.Error("the full should hold a compressed file wrapped by the key")
	}
	if _, err := os.Stat(filepath.Join(inc.Dir, "mock-data.txt.zst.xbcrypt")); err != nil {
		t.Error("the increment should be compressed and encrypted too")
	}

	if rc, err := worker.Validate(inc.Name); err != nil || rc != 0 {
		t.Fatalf("validate = %d, %v", rc, err)
	}

	calls := testutil.MockCalls(t)
	var decrypt, decompress bool
	for _, call := range calls {
		if strings.Contains(call, "mode=decrypt") && strings.Contains(call, "encrypt=AES256") {
			decrypt = true
		}
		if strings.Contains(call, "mode=decompress") {
			decompress = true
		}
	}
	if !decrypt || !decompress {
		t.Errorf("the chain should be decrypted then decompressed (decrypt=%v decompress=%v)", decrypt, decompress)
	}

	target := filepath.Join(dir, "restored-both")
	preserve := false
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: inc.Name, Datadir: target, Preserve: &preserve}); err != nil || rc != 0 {
		t.Fatalf("restore = %d, %v", rc, err)
	}
	if data := testutil.Slurp(t, filepath.Join(target, "mock-data.txt")); !strings.Contains(data, "to_lsn="+inc.Checkpoints["to_lsn"]) {
		t.Errorf("restored data = %q, want the increment's own", data)
	}
	for _, pattern := range []string{"*.xbcrypt", "*.zst"} {
		left, _ := filepath.Glob(filepath.Join(target, pattern))
		if len(left) != 0 {
			t.Errorf("%s left in the restored datadir: %v", pattern, left)
		}
	}
}

// TestWrongKeyFailsValidation: a key file of a valid length that is not the one
// the backup was written with must stop the chain.
func TestWrongKeyFailsValidation(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, map[string]any{"encrypt": "AES256"}, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	entry := mustEntries(t, worker)[0]

	// Remove the stored copy, so the replaced key file is the only one left:
	// the chain must notice that it is wrong.
	id, _ := entry.Meta["encrypt_key_id"].(string)
	if id == "" {
		t.Fatal("the backup should record its key id")
	}
	if stored := worker.Config.StoredEncryptKey(id); stored != "" {
		if err := os.Remove(stored); err != nil {
			t.Fatal(err)
		}
	}

	keyFile := worker.Config.EncryptKeyFile()
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("x", 32)), 0o600); err != nil {
		t.Fatal(err)
	}

	if rc, _ := worker.Validate(entry.Name); rc == 0 {
		t.Error("validate must fail when the key no longer matches the backup")
	}
}

// TestKeyRotationKeepsOldBackupsReadable: after the key file is replaced, an
// old chain still validates and restores with the key kept under its id.
func TestKeyRotationKeepsOldBackupsReadable(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, map[string]any{"encrypt": "AES256"}, false, false)

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("take full = %d, %v", rc, err)
	}
	entry := mustEntries(t, worker)[0]
	oldID, _ := entry.Meta["encrypt_key_id"].(string)
	if oldID == "" {
		t.Fatal("the backup should record its key id")
	}
	if worker.Config.StoredEncryptKey(oldID) == "" {
		t.Fatal("the old key should be in the key store")
	}

	oldBefore, err := os.ReadFile(worker.Config.EncryptKeyFile())
	if err != nil {
		t.Fatal(err)
	}
	gotOld, newID, err := worker.Config.RotateEncryptKey()
	if err != nil {
		t.Fatal(err)
	}
	if gotOld != oldID {
		t.Errorf("rotation old id = %q, want %q", gotOld, oldID)
	}
	if newID == oldID {
		t.Fatal("rotation kept the same key")
	}
	newAfter, err := os.ReadFile(worker.Config.EncryptKeyFile())
	if err != nil {
		t.Fatal(err)
	}
	if string(newAfter) == string(oldBefore) {
		t.Error("the key file was not replaced")
	}

	if rc, err := worker.Validate(entry.Name); err != nil || rc != 0 {
		t.Fatalf("validate after rotation = %d, %v", rc, err)
	}
	target := filepath.Join(dir, "restored-rotated")
	preserve := false
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: entry.Name, Datadir: target, Preserve: &preserve}); err != nil || rc != 0 {
		t.Fatalf("restore after rotation = %d, %v", rc, err)
	}
	if _, err := os.Stat(filepath.Join(target, "ibdata1")); err != nil {
		t.Error("the old backup should come back in clear")
	}

	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("a new full backup = %d, %v", rc, err)
	}
	entries := mustEntries(t, worker)
	newest := entries[len(entries)-1]
	if got, _ := newest.Meta["encrypt_key_id"].(string); got != newID {
		t.Errorf("the new backup key id = %q, want %q", got, newID)
	}
}

// TestAgeWrappedKey: the per-backup key is encrypted to an age recipient, so
// the host keeps no key that can read the backup. The private identity is
// needed only to validate or restore.
func TestAgeWrappedKey(t *testing.T) {
	requireUnix(t)
	if !crypto.AgeAvailable() {
		t.Skip("age is not installed")
	}

	keyDir := t.TempDir()
	identity := filepath.Join(keyDir, "identity.txt")
	out, err := exec.Command("age-keygen", "-o", identity).CombinedOutput()
	if err != nil {
		t.Fatalf("age-keygen: %v (%s)", err, out)
	}
	public := ""
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "Public key: ") {
			public = strings.TrimSpace(strings.TrimPrefix(line, "Public key: "))
		}
	}
	if public == "" {
		t.Fatalf("no public key in age-keygen output: %s", out)
	}

	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, map[string]any{
		"encrypt":       "AES256",
		"age_recipient": public,
	}, false, false)
	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("take full = %d, %v", rc, err)
	}
	entry := mustEntries(t, worker)[0]

	if got, _ := entry.Meta["encrypt_key_age"].(string); got != "key.age" {
		t.Errorf("encrypt_key_age = %q, want key.age", got)
	}
	if _, ok := entry.Meta["encrypt_key_file"]; ok {
		t.Error("an age backup should not record a plaintext key path")
	}
	if _, err := os.Stat(filepath.Join(entry.Dir, "key.age")); err != nil {
		t.Errorf("the wrapped key is missing: %v", err)
	}
	left, _ := filepath.Glob(filepath.Join(worker.Config.StateDir(), "backup-key-*"))
	if len(left) != 0 {
		t.Errorf("a plaintext backup key was left behind: %v", left)
	}

	t.Setenv("XTRACHAIN_AGE_IDENTITY", "")
	if rc, err := worker.Validate(entry.Name); rc == 0 {
		t.Errorf("validate without the identity = %d, %v; want a failure", rc, err)
	}
	// The failed attempt leaves its staged copy; clear it before trying again.
	leftovers, _ := filepath.Glob(filepath.Join(worker.Config.StageRoot(), entry.Name+"-*"))
	for _, path := range leftovers {
		_ = os.RemoveAll(path)
	}

	t.Setenv("XTRACHAIN_AGE_IDENTITY", identity)
	if rc, err := worker.Validate(entry.Name); err != nil || rc != 0 {
		t.Fatalf("validate with the identity = %d, %v", rc, err)
	}

	target := filepath.Join(dir, "restored-age")
	preserve := false
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: entry.Name, Datadir: target, Preserve: &preserve}); err != nil || rc != 0 {
		t.Fatalf("restore with the identity = %d, %v", rc, err)
	}
	if _, err := os.Stat(filepath.Join(target, "ibdata1")); err != nil {
		t.Error("the age-wrapped backup should restore in clear")
	}
}

// TestPruneAndDelete: retention keeps the newest chain, and a base with
// dependent increments is refused.
func TestPruneAndDelete(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	for i := 0; i < 3; i++ {
		if rc, _ := worker.TakeFull(); rc != 0 {
			t.Fatal("take full failed")
		}
		testutil.Tick()
	}
	entries := mustEntries(t, worker)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	newest := entries[2]

	if rc, err := worker.Prune(1, true); err != nil || rc != 0 {
		t.Fatalf("prune (dry run) = %d, %v", rc, err)
	}
	if len(mustEntries(t, worker)) != 3 {
		t.Error("a prune without --yes must not delete anything")
	}

	worker.Yes = true
	if rc, err := worker.Prune(1, true); err != nil || rc != 0 {
		t.Fatalf("prune = %d, %v", rc, err)
	}
	remaining := mustEntries(t, worker)
	if len(remaining) != 1 || remaining[0].Name != newest.Name {
		t.Errorf("remaining = %v, want only the newest chain", remaining)
	}

	// A base with a dependent increment is refused until the increment is gone.
	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	entries = mustEntries(t, worker)
	base := entries[len(entries)-2]
	child := entries[len(entries)-1]

	if rc, _ := worker.DeleteBackup(base.Name); rc == 0 {
		t.Error("a base with a dependent increment must be refused")
	}
	if rc, _ := worker.DeleteBackup(child.Name); rc != 0 {
		t.Error("deleting the increment should work")
	}
	if rc, _ := worker.DeleteBackup(base.Name); rc != 0 {
		t.Error("deleting the base afterwards should work")
	}
}

// TestNearestBackupIsTheRestorePoint: --at picks the closest backup, and a tie
// goes to the earlier one.
func TestNearestBackupIsTheRestorePoint(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, _ := worker.TakeFull(); rc != 0 {
		t.Fatal("take full failed")
	}
	testutil.Tick()
	if rc, _ := worker.TakeIncremental(); rc != 0 {
		t.Fatal("take incremental failed")
	}
	entries := mustEntries(t, worker)
	full, inc := entries[0], entries[1]

	fullTime, ok := worker.EntryTime(full)
	if !ok {
		t.Fatal("the full should have a timestamp")
	}
	incTime, ok := worker.EntryTime(inc)
	if !ok {
		t.Fatal("the increment should have a timestamp")
	}

	chosen, delta, found := worker.NearestTo(fullTime)
	if !found || chosen.Name != full.Name || delta != 0 {
		t.Errorf("nearest to the full = %v (%d), want the full", chosen, delta)
	}
	if chosen, _, _ := worker.NearestTo(fullTime - 60); chosen.Name != full.Name {
		t.Error("a moment before both backups should pick the earlier one")
	}
	if chosen, _, _ := worker.NearestTo(incTime + 60); chosen.Name != inc.Name {
		t.Error("a moment after both backups should pick the later one")
	}

	if got := worker.DescribeDelta(0); got != "exactly at that time" {
		t.Errorf("DescribeDelta(0) = %q", got)
	}
	if got := worker.DescribeDelta(-3700); got != "1.0 h earlier" {
		t.Errorf("DescribeDelta(-3700) = %q", got)
	}
}

// TestRootIsCreatedAndExplained: a root that cannot be created names the command
// that does it, instead of a bare permission error.
func TestRootIsCreatedAndExplained(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)

	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("a file, not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	worker := newBackup(t, dir, map[string]any{"backup_root": filepath.Join(blocked, "backups")}, false, false)
	if _, err := worker.Root(); err == nil {
		t.Fatal("a backup root that cannot be created must be refused")
	} else if !strings.Contains(err.Error(), "install -d -o xtrachain -g mysql") {
		t.Errorf("error = %q, want the command that creates it", err)
	}

	advice := worker.DatadirAccessAdvice("/mysql/data")
	for _, want := range []string{"usermod -aG mysql xtrachain", "chmod 750 '/mysql/data'", "systemctl restart xtrachain"} {
		if !strings.Contains(advice, want) {
			t.Errorf("advice is missing %q", want)
		}
	}
}
