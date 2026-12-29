package backup

import (
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Roaphy/xtrachain/internal/config"
)

// AutoBinName reports whether a value of xtrabackup_bin means "choose the
// tool for this host". A path or any other name is taken literally.
func AutoBinName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "auto", "xtrabackup", "mariadb-backup", "mariabackup", "mariadb_backup":
		return true
	}
	return false
}

// ServerIsMariaDB says whether the configured datadir belongs to MariaDB.
// MariaDB creates aria_log_control there; MySQL does not.
func ServerIsMariaDB(cfg *config.Config) bool {
	return serverIsMariaDB(cfg.Datadir())
}

func (b *Backup) ServerIsMariaDB() bool { return serverIsMariaDB(b.Datadir()) }

func serverIsMariaDB(datadir string) bool {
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
	return ResolveBinWithDatadir(cfg, cfg.Datadir())
}

// ResolveBinWithDatadir is ResolveBin with a datadir detected from the server.
func ResolveBinWithDatadir(cfg *config.Config, datadir string) string {
	configured := cfg.XtrabackupBin()
	if !AutoBinName(configured) {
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
	if serverIsMariaDB(datadir) {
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

// ResolveBin picks the backup binary for this host, using the detected datadir
// when the config leaves it on auto.
func (b *Backup) ResolveBin() string { return ResolveBinWithDatadir(b.Config, b.Datadir()) }

// ToolBin is the backup binary for new work on this host.
func (b *Backup) ToolBin() string { return b.ResolveBin() }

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

// backupToolFamily names the backup tool that wrote an entry. A backup from
// before the bin field was recorded takes its tool from the checkpoint format
// it holds, so an old xtrabackup backup is not mistaken for a MariaDB one.
func backupToolFamily(entry *Entry) string {
	if entry == nil {
		return ""
	}
	if entry.Meta != nil {
		if bin, ok := metaString(entry.Meta, "bin"); ok && strings.TrimSpace(bin) != "" {
			if isMariaDBBin(bin) {
				return "mariadb-backup"
			}
			return "xtrabackup"
		}
	}
	return backupFormatFamily(entry.Dir)
}

// backupFormatFamily names the checkpoint file format in a backup directory.
// A directory that holds both checkpoint files mixes the two formats.
func backupFormatFamily(dir string) string {
	hasXtrabackup := isFile(filepath.Join(dir, "xtrabackup_checkpoints"))
	hasMariaDB := isFile(filepath.Join(dir, "mariadb_backup_checkpoints"))
	switch {
	case hasXtrabackup && hasMariaDB:
		return "mixed"
	case hasMariaDB:
		return "mariadb-backup"
	case hasXtrabackup:
		return "xtrabackup"
	default:
		return ""
	}
}

// checkpointPrepared says whether a checkpoints map shows a prepared backup.
// xtrabackup writes "full-prepared"; mariadb-backup writes "log-applied".
func checkpointPrepared(checkpoints map[string]string) bool {
	kind := checkpoints["backup_type"]
	return strings.Contains(kind, "prepared") || strings.Contains(kind, "log-applied")
}
