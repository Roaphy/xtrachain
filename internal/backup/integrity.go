package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Files that xtrabackup or this tool rewrites after the backup ends, so they
// are left out of the SHA-256 manifest.
var manifestSkip = map[string]bool{
	"manager.json":               true,
	"xtrabackup_checkpoints":     true,
	"mariadb_backup_checkpoints": true,
	"xtrabackup_info":            true,
	"mariadb_backup_info":        true,
	"xtrabackup_logfile":         true,
}

func treeFiles(dir string, skip map[string]bool) []string {
	var paths []string
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if skip != nil && skip[rel] {
			return nil
		}
		if strings.HasPrefix(filepath.Base(rel), ".") || strings.Contains(rel, ".tmp.") {
			return nil
		}
		paths = append(paths, rel)
		return nil
	})
	sort.Strings(paths)
	return paths
}

// TreeDigest is the SHA-256 over the sorted "file hash, size, path" lines of
// every file under dir.
func (b *Backup) TreeDigest(dir string, skip map[string]bool) (map[string]any, bool) {
	if !isDir(dir) {
		return nil, false
	}
	ctx := sha256.New()
	files := 0
	var bytes int64
	for _, rel := range treeFiles(dir, skip) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		fh, err := os.Open(full)
		if err != nil {
			return nil, false
		}
		h := sha256.New()
		n, cerr := io.Copy(h, fh)
		fh.Close()
		if cerr != nil {
			return nil, false
		}
		fmt.Fprintf(ctx, "%s  %d  %s\n", hex.EncodeToString(h.Sum(nil)), n, rel)
		files++
		bytes += n
	}
	return map[string]any{
		"algorithm": "sha256",
		"files":     files,
		"bytes":     bytes,
		"digest":    hex.EncodeToString(ctx.Sum(nil)),
	}, true
}

// DirManifest hashes the data files of one backup.
func (b *Backup) DirManifest(dir string) (map[string]any, bool) {
	return b.TreeDigest(dir, manifestSkip)
}

// copySkip names the files that xtrabackup --copy-back does not put in the
// datadir: its own backup records, backup-my.cnf, and the binlog index it
// writes again for the binlogs it copied. They are not database data, so the
// check after a restore leaves them out.
func copySkip(rel string) bool {
	if strings.Contains(rel, "/") {
		return false
	}
	switch rel {
	case "manager.json", "backup-my.cnf":
		return true
	}
	// mariadb-backup --copy-back leaves its checkpoints and info behind, as
	// xtrabackup does with xtrabackup_checkpoints.
	return strings.HasPrefix(rel, "xtrabackup_") || strings.HasPrefix(rel, "mariadb_backup_") ||
		strings.HasSuffix(rel, ".index")
}

// FileHashes is the SHA-256 and size of every file a restore copies into the
// datadir.
func (b *Backup) FileHashes(dir string) (map[string]string, bool) {
	if !isDir(dir) {
		return nil, false
	}
	out := map[string]string{}
	for _, rel := range treeFiles(dir, nil) {
		if copySkip(rel) {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(rel))
		fh, err := os.Open(full)
		if err != nil {
			return nil, false
		}
		h := sha256.New()
		n, cerr := io.Copy(h, fh)
		fh.Close()
		if cerr != nil {
			return nil, false
		}
		out[rel] = fmt.Sprintf("%s %d", hex.EncodeToString(h.Sum(nil)), n)
	}
	return out, true
}

// VerifyCopy checks that every data file of the prepared backup is in the
// datadir with the same SHA-256. Files that were already in the datadir are not
// part of the check.
func (b *Backup) VerifyCopy(source, datadir string) ([]string, int, bool) {
	want, ok := b.FileHashes(source)
	if !ok {
		return nil, 0, false
	}
	got, ok := b.FileHashes(datadir)
	if !ok {
		return nil, 0, false
	}
	var bad []string
	for rel, hash := range want {
		if got[rel] != hash {
			bad = append(bad, rel)
		}
	}
	sort.Strings(bad)
	return bad, len(want), true
}

func intValue(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), true
	}
	return 0, false
}

func isHexDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, char := range value {
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f') {
			return false
		}
	}
	return true
}

// ChecksumProblems compares the SHA-256 manifest each backup recorded with the
// files on disk. A backup from before manifests existed has none and is not
// failed for that; a prepared base had its data rewritten on purpose.
func (b *Backup) ChecksumProblems(name string) []string {
	chain, err := b.ChainFor(name)
	if err != nil || len(chain) == 0 {
		return nil
	}
	var problems []string
	for _, item := range chain {
		if item.Meta == nil {
			continue
		}
		manifest, ok := item.Meta["manifest"].(map[string]any)
		if !ok {
			continue
		}
		digest, _ := manifest["digest"].(string)
		if !isHexDigest(digest) || isPrepared(item) {
			continue
		}
		now, ok := b.DirManifest(item.Dir)
		if !ok {
			problems = append(problems, item.Name+": cannot read the backup files to check the checksum")
			continue
		}
		got, _ := now["digest"].(string)
		wantFiles, hasFiles := intValue(manifest["files"])
		gotFiles, _ := intValue(now["files"])
		if got != digest || (hasFiles && wantFiles != gotFiles) {
			problems = append(problems, item.Name+": checksum mismatch (the backup is corrupt or was changed)")
		}
	}
	return problems
}

// WithLock takes the one lock of the backup root: two backups or a backup and a
// restore must never work on the same chain at the same time.
func (b *Backup) WithLock(what string, fn func() (int, error)) (int, error) {
	if b.Run.DryRun {
		return fn()
	}
	root, err := b.Root()
	if err != nil {
		return 1, err
	}
	path := filepath.Join(root, ".lock")
	fh, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return 1, fmt.Errorf("cannot open the lock file %s: %v", path, err)
	}
	if err := syscall.Flock(int(fh.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = fh.Close()
		return 1, errors.New("another backup or restore is already running; wait for it to finish")
	}
	_, _ = fh.WriteString(fmt.Sprintf("%d\n", os.Getpid()))
	rc, runErr := fn()
	_ = syscall.Flock(int(fh.Fd()), syscall.LOCK_UN)
	if closeErr := fh.Close(); runErr == nil && closeErr != nil {
		runErr = fmt.Errorf("cannot close the lock file %s: %v", path, closeErr)
	}
	return rc, runErr
}

// CheckFreeSpace refuses to start a backup when the target filesystem has less
// room than the source needs, instead of failing half way with a full disk.
func (b *Backup) CheckFreeSpace(dest, source, what string) error {
	if b.Run.DryRun || !isDir(dest) || !isDir(source) {
		return nil
	}
	needed := b.DirSize(source)
	if needed <= 0 {
		return nil
	}
	free, ok := b.FreeBytes(dest)
	if !ok {
		return nil
	}
	if free < needed {
		return fmt.Errorf("not enough space for the %s: %s holds %s, only %s is free in %s",
			what, source, HumanSize(needed), HumanSize(free), dest)
	}
	return nil
}

// RollbackRestore puts the preserved datadir back after a failed restore.
func (b *Backup) RollbackRestore(datadir, kept string) bool {
	if b.Run.DryRun || kept == "" {
		return false
	}
	b.Log.Warnf("rolling back: putting back %s from %s", datadir, kept)
	if err := os.RemoveAll(datadir); err != nil {
		b.Log.Errorf("could not remove %s: %v", datadir, err)
		b.Log.Errorf("rollback failed: the original datadir is still at %s", kept)
		return false
	}
	if err := os.Rename(kept, datadir); err != nil {
		b.Log.Errorf("rollback failed: move '%s' back to '%s' by hand", kept, datadir)
		return false
	}
	b.Log.Info("rollback done: the original datadir is back in place")
	return true
}
