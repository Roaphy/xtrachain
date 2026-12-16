package backup

import (
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Roaphy/xtrachain/internal/config"
)

// autoBinNames are the values of xtrabackup_bin that still mean "choose the
// tool for this host". A path or any other name is taken literally.
func autoBinNames(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "auto", "xtrabackup", "mariadb-backup", "mariabackup", "mariadb_backup":
		return true
	}
	return false
}

// ServerIsMariaDB says whether the configured datadir belongs to MariaDB.
// MariaDB creates aria_log_control there; MySQL does not.
func ServerIsMariaDB(cfg *config.Config) bool {
	datadir := cfg.Datadir()
	if datadir != "" && isDir(datadir) {
		if exists(filepath.Join(datadir, "aria_log_control")) ||
			exists(filepath.Join(datadir, "mariadb_upgrade_info")) {
			return true
		}
		if exists(filepath.Join(datadir, "ibdata1")) || exists(filepath.Join(datadir, "mysql.ibd")) ||
			isDir(filepath.Join(datadir, "mysql")) {
			return false
		}
	}
	// No usable datadir marker: pick MariaDB only when only its tool is there.
	_, merr := exec.LookPath("mariadb-backup")
	_, xerr := exec.LookPath("xtrabackup")
	return merr == nil && xerr != nil
}

// ResolveBin picks the backup binary to run. An explicit path or custom name
// in xtrabackup_bin wins. Otherwise the tool follows the server on this host:
// mariadb-backup for MariaDB, xtrabackup for MySQL. If the tool for the server
// is not installed, the other one is left alone and the run fails with the
// normal not-found error.
func ResolveBin(cfg *config.Config) string {
	configured := cfg.XtrabackupBin()
	if !autoBinNames(configured) {
		return configured
	}
	look := func(names ...string) (string, bool) {
		for _, name := range names {
			if path, err := exec.LookPath(name); err == nil {
				return path, true
			}
		}
		return "", false
	}
	if ServerIsMariaDB(cfg) {
		if path, ok := look("mariadb-backup", "mariabackup"); ok {
			return path
		}
		return "mariadb-backup"
	}
	if path, ok := look("xtrabackup"); ok {
		return path
	}
	return "xtrabackup"
}

// isMariaDBBin says whether a binary name or path belongs to mariadb-backup.
func isMariaDBBin(bin string) bool {
	name := strings.ToLower(filepath.Base(strings.ReplaceAll(bin, "\\", "/")))
	return strings.Contains(name, "mariadb") || strings.Contains(name, "mariabackup")
}

// ToolBin is the backup binary for new work on this host.
func (b *Backup) ToolBin() string { return ResolveBin(b.Config) }

// ToolForEntry is the binary that wrote a backup. Old backups did not record
// it, so they follow the auto choice on this host.
func (b *Backup) ToolForEntry(entry *Entry) string {
	if entry != nil && entry.Meta != nil {
		if bin, ok := metaString(entry.Meta, "bin"); ok && bin != "" {
			return bin
		}
	}
	return b.ToolBin()
}

// checkpointPrepared says whether a checkpoints map shows a prepared backup.
// xtrabackup writes "full-prepared"; mariadb-backup writes "log-applied".
func checkpointPrepared(checkpoints map[string]string) bool {
	kind := checkpoints["backup_type"]
	return strings.Contains(kind, "prepared") || strings.Contains(kind, "log-applied")
}
