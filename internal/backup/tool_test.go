package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Roaphy/xtrachain/internal/config"
)

func TestReadCheckpointsMariaDB(t *testing.T) {
	dir := t.TempDir()
	body := "backup_type = full-backuped\nfrom_lsn = 0\nto_lsn = 45552\nlast_lsn = 48878\n"
	if err := os.WriteFile(filepath.Join(dir, "mariadb_backup_checkpoints"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	b := &Backup{}
	got := b.ReadCheckpoints(dir)
	if got["backup_type"] != "full" {
		t.Errorf("backup_type = %q, want full", got["backup_type"])
	}
	if got["to_lsn"] != "45552" || got["from_lsn"] != "0" {
		t.Errorf("lsn = %q..%q, want 0..45552", got["from_lsn"], got["to_lsn"])
	}

	// xtrabackup_checkpoints wins when both files are there.
	if err := os.WriteFile(filepath.Join(dir, "xtrabackup_checkpoints"), []byte("backup_type = full\nto_lsn = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := b.ReadCheckpoints(dir)["to_lsn"]; got != "1" {
		t.Errorf("to_lsn = %q, want the xtrabackup value", got)
	}
}

func TestCheckpointPreparedMariaDB(t *testing.T) {
	if !checkpointPrepared(map[string]string{"backup_type": "log-applied"}) {
		t.Error("mariadb-backup log-applied must count as prepared")
	}
	if !checkpointPrepared(map[string]string{"backup_type": "full-prepared"}) {
		t.Error("xtrabackup full-prepared must count as prepared")
	}
	if checkpointPrepared(map[string]string{"backup_type": "full"}) {
		t.Error("an unprepared full must not count as prepared")
	}
}

func TestResolveBinAutoDetect(t *testing.T) {
	binDir := t.TempDir()
	for _, name := range []string{"xtrabackup", "mariadb-backup"} {
		path := filepath.Join(binDir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	mariaRoot := t.TempDir()
	mariaDir := filepath.Join(mariaRoot, "data")
	if err := os.MkdirAll(mariaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mariaDir, "aria_log_control"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mariaCfg, err := config.New(map[string]any{"backup_root": mariaRoot, "datadir": mariaDir}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := ResolveBin(mariaCfg); !strings.HasSuffix(filepath.ToSlash(got), "/mariadb-backup") {
		t.Errorf("MariaDB datadir picked %q, want mariadb-backup", got)
	}

	mysqlRoot := t.TempDir()
	mysqlDir := filepath.Join(mysqlRoot, "data")
	if mkdirErr := os.MkdirAll(mysqlDir, 0o755); mkdirErr != nil {
		t.Fatal(mkdirErr)
	}
	if writeErr := os.WriteFile(filepath.Join(mysqlDir, "ibdata1"), []byte("x"), 0o644); writeErr != nil {
		t.Fatal(writeErr)
	}
	mysqlCfg, err := config.New(map[string]any{"backup_root": mysqlRoot, "datadir": mysqlDir}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := ResolveBin(mysqlCfg); !strings.HasSuffix(filepath.ToSlash(got), "/xtrabackup") {
		t.Errorf("MySQL datadir picked %q, want xtrabackup", got)
	}

	// An explicit path is taken as written, even on a MariaDB datadir.
	explicit := filepath.Join(binDir, "custom-backup")
	if explicitErr := os.WriteFile(explicit, []byte("#!/bin/sh\nexit 0\n"), 0o755); explicitErr != nil {
		t.Fatal(explicitErr)
	}
	explicitCfg, err := config.New(map[string]any{"backup_root": mariaRoot, "datadir": mariaDir, "xtrabackup_bin": explicit}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := ResolveBin(explicitCfg); got != explicit {
		t.Errorf("explicit binary picked %q, want %q", got, explicit)
	}
}
