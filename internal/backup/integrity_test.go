package backup_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	bk "github.com/Roaphy/xtrachain/internal/backup"
	"github.com/Roaphy/xtrachain/internal/jobs"
	"github.com/Roaphy/xtrachain/internal/log"
	"github.com/Roaphy/xtrachain/internal/testutil"
)

// wrapper writes a shell script that runs the mock xtrabackup with extra steps
// around it.
func wrapper(t *testing.T, dir, name, body string) string {
	t.Helper()
	mock := testutil.MockPath(t, dir)
	path := filepath.Join(dir, "bin", name)
	script := "#!/bin/sh\nmock='" + mock + "'\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
	return path
}

// TestManifestAndRestoreRoundTrip is t/97: the backup records a SHA-256
// manifest, verify checks it, and the chain restores to the requested point.
func TestManifestAndRestoreRoundTrip(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)

	if rc, err := worker.TakeFull(); rc != 0 || err != nil {
		t.Fatalf("take full: rc=%d err=%v", rc, err)
	}
	entries := mustEntries(t, worker)
	full := entries[0]
	manifest, ok := full.Meta["manifest"].(map[string]any)
	if !ok {
		t.Fatalf("the backup records no manifest: %v", full.Meta)
	}
	if manifest["algorithm"] != "sha256" {
		t.Errorf("manifest algorithm = %v, want sha256", manifest["algorithm"])
	}
	digest, _ := manifest["digest"].(string)
	if len(digest) != 64 {
		t.Errorf("manifest digest = %q, want 64 hex characters", digest)
	}
	switch files := manifest["files"].(type) {
	case int:
		if files <= 0 {
			t.Errorf("manifest files = %v, want more than 0", files)
		}
	case float64:
		if files <= 0 {
			t.Errorf("manifest files = %v, want more than 0", files)
		}
	default:
		t.Errorf("manifest files = %v, want a number", manifest["files"])
	}
	if rc, err := worker.Verify(full.Name); rc != 0 || err != nil {
		t.Fatalf("verify: rc=%d err=%v", rc, err)
	}

	time.Sleep(1100 * time.Millisecond)
	if rc, err := worker.TakeIncremental(); rc != 0 || err != nil {
		t.Fatalf("take incremental: rc=%d err=%v", rc, err)
	}
	entries = mustEntries(t, worker)
	inc := entries[1]
	if rc, err := worker.Verify(inc.Name); rc != 0 || err != nil {
		t.Fatalf("verify chain: rc=%d err=%v", rc, err)
	}

	target := filepath.Join(dir, "restored")
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: inc.Name, Datadir: target}); rc != 0 || err != nil {
		t.Fatalf("restore: rc=%d err=%v", rc, err)
	}
	raw, err := os.ReadFile(filepath.Join(target, "mock-data.txt"))
	if err != nil {
		t.Fatalf("read restored data: %v", err)
	}
	if want := "to_lsn=" + inc.Checkpoints["to_lsn"]; !strings.Contains(string(raw), want) {
		t.Errorf("restored data = %q, want it to contain %q", raw, want)
	}
}

// TestTamperedBackupRefused checks that a changed or missing backup file is
// refused before anything is restored.
func TestTamperedBackupRefused(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)
	if rc, err := worker.TakeFull(); rc != 0 || err != nil {
		t.Fatalf("take full: rc=%d err=%v", rc, err)
	}
	entry := mustEntries(t, worker)[0]

	data := filepath.Join(entry.Dir, "mock-data.txt")
	if err := os.WriteFile(data, []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, err := worker.Verify(entry.Name); rc == 0 && err == nil {
		t.Error("verify passed on a backup whose file changed")
	}
	target := filepath.Join(dir, "restored")
	if rc, err := worker.Restore(bk.RestoreOptions{Backup: entry.Name, Datadir: target}); rc == 0 && err == nil {
		t.Error("restore succeeded on a backup whose checksum does not match")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Error("the refused restore created the target datadir")
	}

	if err := os.Remove(data); err != nil {
		t.Fatal(err)
	}
	if rc, err := worker.Verify(entry.Name); rc == 0 && err == nil {
		t.Error("verify passed with a missing backup file")
	}
}

// TestBackupLockRefusesConcurrentRun checks that a held lock stops a second
// backup, and that the refused run left nothing behind.
func TestBackupLockRefusesConcurrentRun(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)
	root, err := worker.Root()
	if err != nil {
		t.Fatal(err)
	}

	lock, err := os.OpenFile(filepath.Join(root, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if flockErr := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); flockErr != nil {
		t.Fatalf("cannot hold the lock: %v", flockErr)
	}

	rc, err := worker.TakeFull()
	if rc == 0 && err == nil {
		t.Error("a backup ran while the lock was held")
	}
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("error = %v, want it to say another job is running", err)
	}
	if entries := mustEntries(t, worker); len(entries) != 0 {
		t.Errorf("the refused backup left %d directories", len(entries))
	}

	_ = lock.Close()
	if rc, err := worker.TakeFull(); rc != 0 || err != nil {
		t.Errorf("a backup after the lock was freed failed: rc=%d err=%v", rc, err)
	}
}

// TestNotEnoughSpaceRefused checks that a backup does not start when the target
// has less room than the source needs.
func TestNotEnoughSpaceRefused(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	if err := os.WriteFile(filepath.Join(dir, "datadir", "ibdata1"),
		[]byte(strings.Repeat("some data that needs room", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	// A fake df reports 1 KiB free in every filesystem.
	df := "#!/bin/sh\nprintf 'Filesystem 1024-blocks Used Available Capacity Mounted on\\n'\nprintf '/dev/fake 999999 1 1 1%% /\\n'\n"
	dfPath := filepath.Join(dir, "bin", "df")
	if err := os.WriteFile(dfPath, []byte(df), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))

	worker := newBackup(t, dir, nil, false, false)
	rc, err := worker.TakeFull()
	if rc == 0 && err == nil {
		t.Fatal("the backup started with too little space")
	}
	if err == nil || !strings.Contains(err.Error(), "not enough space") {
		t.Errorf("error = %v, want it to say not enough space", err)
	}
	if entries := mustEntries(t, worker); len(entries) != 0 {
		t.Errorf("the refused backup started %d directories", len(entries))
	}
}

// TestMissingCheckpointsMarkedFailed checks that a backup which exits 0 but
// leaves no checkpoints is failed, not ok.
func TestMissingCheckpointsMarkedFailed(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	noCP := wrapper(t, dir, "xtrabackup-nocp", `
rc=0
"$mock" "$@"
rc=$?
t=""
for a in "$@"; do
    case "$a" in --target-dir=*) t="${a#--target-dir=}" ;; esac
done
[ -n "$t" ] && rm -f "$t/xtrabackup_checkpoints"
exit $rc
`)
	worker := newBackup(t, dir, map[string]any{"xtrabackup_bin": noCP}, false, false)
	rc, err := worker.TakeFull()
	if rc == 0 && err == nil {
		t.Error("a backup without checkpoints reported success")
	}
	entries := mustEntries(t, worker)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	if status, _ := entries[0].Meta["status"].(string); status != "failed" {
		t.Errorf("status = %q, want failed", status)
	}
	if reason, _ := entries[0].Meta["reason"].(string); reason != "no-checkpoints" {
		t.Errorf("reason = %q, want no-checkpoints", reason)
	}
	if worker.Restorable(entries[0]) {
		t.Error("a backup without checkpoints is restorable")
	}
}

// TestFailedCopyBackRollsBack checks that a failed copy-back puts the original
// datadir back in place.
func TestFailedCopyBackRollsBack(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	failCopy := wrapper(t, dir, "xtrabackup-failcopy", `
for a in "$@"; do
    case "$a" in --copy-back) echo 'mock copy-back failure' >&2; exit 1 ;; esac
done
exec "$mock" "$@"
`)
	worker := newBackup(t, dir, map[string]any{"xtrabackup_bin": failCopy}, true, false)
	if rc, err := worker.TakeFull(); rc != 0 || err != nil {
		t.Fatalf("take full: rc=%d err=%v", rc, err)
	}
	entry := mustEntries(t, worker)[0]
	datadir := filepath.Join(dir, "datadir")
	if err := os.WriteFile(filepath.Join(datadir, "old.txt"), []byte("original data\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if rc, err := worker.Restore(bk.RestoreOptions{Backup: entry.Name, Datadir: datadir}); rc == 0 && err == nil {
		t.Error("a failed copy-back reported success")
	}
	raw, err := os.ReadFile(filepath.Join(datadir, "old.txt"))
	if err != nil || string(raw) != "original data\n" {
		t.Errorf("original datadir not restored: %q err=%v", raw, err)
	}
	left, _ := filepath.Glob(datadir + ".pre-restore-*")
	if len(left) != 0 {
		t.Errorf("preserved copies left behind: %v", left)
	}
}

// TestPartialCopyFailsAndRollsBack checks that a copy-back which copies only
// part of the backup is a failed restore, and the old datadir comes back.
func TestPartialCopyFailsAndRollsBack(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	shortCopy := wrapper(t, dir, "xtrabackup-shortcopy", `
"$mock" "$@"
rc=$?
d=""
for a in "$@"; do
    case "$a" in --datadir=*) d="${a#--datadir=}" ;; esac
done
if [ $rc -eq 0 ] && [ -n "$d" ] && [ -f "$d/ibdata1" ]; then
    rm -f "$d/ibdata1"
fi
exit $rc
`)
	worker := newBackup(t, dir, map[string]any{"xtrabackup_bin": shortCopy}, true, false)
	if rc, err := worker.TakeFull(); rc != 0 || err != nil {
		t.Fatalf("take full: rc=%d err=%v", rc, err)
	}
	entry := mustEntries(t, worker)[0]
	datadir := filepath.Join(dir, "datadir")
	if err := os.WriteFile(filepath.Join(datadir, "old.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if rc, err := worker.Restore(bk.RestoreOptions{Backup: entry.Name, Datadir: datadir}); rc == 0 && err == nil {
		t.Error("a partial copy reported success")
	}
	raw, err := os.ReadFile(filepath.Join(datadir, "old.txt"))
	if err != nil || string(raw) != "keep me\n" {
		t.Errorf("original datadir not restored: %q err=%v", raw, err)
	}
	if left, _ := filepath.Glob(datadir + ".pre-restore-*"); len(left) != 0 {
		t.Errorf("preserved copies left behind: %v", left)
	}
}

// TestNoTemporaryFilesLeft checks the atomic writes leave nothing behind.
func TestNoTemporaryFilesLeft(t *testing.T) {
	requireUnix(t)
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)
	if rc, err := worker.TakeFull(); rc != 0 || err != nil {
		t.Fatalf("take full: rc=%d err=%v", rc, err)
	}
	root, err := worker.Root()
	if err != nil {
		t.Fatal(err)
	}
	entry := mustEntries(t, worker)[0]
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		if strings.Contains(filepath.Base(path), ".tmp.") {
			t.Errorf("temporary file left behind: %s", path)
		}
		return nil
	})
	if worker.ChainState().RequireFull("test") != nil {
		t.Fatal("cannot write the marker")
	}
	marker := worker.ChainState().MarkerFile()
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("marker not written: %v", err)
	}
	_ = entry
}

// TestStaleJobDoesNotBlock checks that a job record left by a previous process
// does not stop a new job from starting.
func TestStaleJobDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	jdir := filepath.Join(dir, "jobs")
	if err := os.MkdirAll(jdir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := `{"id":"20000101-000000-full","kind":"full","label":"stale","pid":999999,"started":1,"log":""}`
	if err := os.WriteFile(filepath.Join(jdir, "current.json"), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := log.New(filepath.Join(dir, "test.log"), false)
	mgr := jobs.New(jdir, logger)
	id, err := mgr.Start("full", "test", func(ctx context.Context, out *os.File) int { return 0 })
	if err != nil || id == "" {
		t.Fatalf("a stale job record blocked a new job: %v", err)
	}
	// Wait for the job to finish before the test ends: the test folder cleanup
	// removes the jobs folder, and a job still writing its final state races it.
	deadline := time.Now().Add(2 * time.Second)
	for mgr.Poll() != nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

// TestVerifyCopyIgnoresBackupRecords: real xtrabackup --copy-back does not
// copy manager.json, backup-my.cnf and the xtrabackup_* records, and writes
// binlog.index again. The copy check compares the data files only.
func TestVerifyCopyIgnoresBackupRecords(t *testing.T) {
	dir := testutil.Workspace(t)
	worker := newBackup(t, dir, nil, false, false)
	src := filepath.Join(dir, "prepared")
	dst := filepath.Join(dir, "datadir")
	for _, d := range []string{src, dst} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"manager.json", "backup-my.cnf", "binlog.index",
		"xtrabackup_binlog_info", "xtrabackup_checkpoints", "xtrabackup_info",
		"xtrabackup_logfile", "xtrabackup_tablespaces"} {
		put(filepath.Join(src, name), "source "+name+"\n")
	}
	for _, name := range []string{"ibdata1", "users.ibd"} {
		put(filepath.Join(src, name), "data "+name+"\n")
		put(filepath.Join(dst, name), "data "+name+"\n")
	}
	put(filepath.Join(dst, "binlog.index"), "written again\n")

	bad, checked, ok := worker.VerifyCopy(src, dst)
	if !ok || len(bad) != 0 || checked != 2 {
		t.Fatalf("copy check: bad=%v checked=%d ok=%v, want no bad file and 2 files checked", bad, checked, ok)
	}
	put(filepath.Join(dst, "ibdata1"), "changed\n")
	bad, _, _ = worker.VerifyCopy(src, dst)
	if len(bad) != 1 || bad[0] != "ibdata1" {
		t.Fatalf("copy check on a changed file = %v, want [ibdata1]", bad)
	}
}
