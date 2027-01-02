// Package backup implements backup operations on top of Percona XtraBackup:
// full and incremental backups, chain preparation, verification, listing,
// retention and restore.
//
// Layout under backup_root:
//
//	<YYYYMMDD-HHMMSS>-full/
//	<YYYYMMDD-HHMMSS>-inc/
//	   manager.json            what this tool knows about the backup
//	   xtrabackup_checkpoints  written by xtrabackup (from_lsn/to_lsn)
//
// Restore and validate never prepare the live chain: they stage a copy, prepare
// the copy, and use that. That is what lets a chain keep taking increments while
// still being restorable on demand.
package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Roaphy/xtrachain/internal/config"
	"github.com/Roaphy/xtrachain/internal/log"
	"github.com/Roaphy/xtrachain/internal/run"
	"github.com/Roaphy/xtrachain/internal/schedule"
)

var namePattern = regexp.MustCompile(`^(\d{8}-\d{6})-(full|inc)$`)
var safeNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
var parentPattern = regexp.MustCompile(`(?:^|/)\.\.(?:/|$)`)

// Entry is one backup directory under the backup root.
type Entry struct {
	Name        string
	Dir         string
	Stamp       string
	Type        string
	Meta        map[string]any
	Checkpoints map[string]string
}

// Staged is a scratch copy of a whole chain.
type Staged struct {
	Root  string
	Chain []*Entry
	Bytes int64
}

// Backup carries the config, logger and runner every operation needs.
type Backup struct {
	Config *config.Config
	Log    *log.Logger
	Run    *run.Runner

	Force     bool
	Yes       bool
	KeepStage bool

	// BreakGlass is the administrator override for an unsafe node: the health
	// gate logs the reasons and lets the backup or restore run. The scheduler
	// never sets it.
	BreakGlass bool

	// JobID names the backup after the job that runs it, so the UI row and its
	// log share one name.
	JobID string

	defaultsArgv []string
	tempDefaults string

	// slaveInfo is true when this backup was given --slave-info, so manager.json
	// says what the backup holds.
	slaveInfo bool

	// encryptKeyID is the key this run used, stored before xtrabackup starts so
	// manager.json names the right key even if the file is rotated mid-run.
	encryptKeyID string

	// ServerVariables is asked once per Backup and kept here.
	varsMu     sync.Mutex
	varsLoaded bool
	vars       ServerVars
	varsOK     bool
}

// New builds a Backup.
func New(cfg *config.Config, logger *log.Logger, runner *run.Runner) *Backup {
	if runner == nil {
		runner = run.New(logger, false)
	}
	jobID := os.Getenv("XTRACHAIN_JOB_ID")
	return &Backup{Config: cfg, Log: logger, Run: runner, JobID: jobID}
}

// Root is the backup root, created when missing and proven writable.
func (b *Backup) Root() (string, error) {
	root := b.Config.BackupRoot()

	if !isDir(root) {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", fmt.Errorf("cannot create the backup root %s: %v\n"+
				"backup_root may point anywhere, but this account has to be able to write there;\n"+
				"create the directory once and give it to the service account:\n"+
				"  install -d -o xtrachain -g mysql -m 0750 '%s'", root, err, root)
		}
		_ = os.Chmod(root, 0o700) // backups hold the database itself
	}

	if !writable(root) {
		return "", fmt.Errorf("the backup root %s is not writable by %s;\n"+
			"an existing directory is never re-owned behind your back, so fix it once:\n"+
			"  chown -R xtrachain:mysql '%s'", root, accountName(), root)
	}

	return root, nil
}

// ChainState is the scheduler state, so a restore can tell the next backup that
// the chain is gone and a full one has to come first.
func (b *Backup) ChainState() *schedule.Schedule {
	return schedule.New(filepath.Join(b.Config.StateDir(), "schedule.json"))
}

// ------------------------------------------------------------------ metadata --

// ReadMeta is manager.json for a backup directory, or nil.
func (b *Backup) ReadMeta(dir string) map[string]any {
	file := filepath.Join(dir, "manager.json")
	if !isFile(file) {
		return nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	data, err := decodeObject(raw)
	if err != nil {
		return nil
	}
	return data
}

// WriteMeta records what this tool knows about a backup.
func (b *Backup) WriteMeta(dir string, meta map[string]any) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cannot write %s: %w", filepath.Join(dir, "manager.json"), err)
	}
	file := filepath.Join(dir, "manager.json")
	body, err := marshalPretty(meta)
	if err != nil {
		return err
	}
	// A temporary file renamed into place: an interrupted write keeps the old
	// record instead of leaving half a JSON file.
	tmp := fmt.Sprintf("%s.tmp.%d", file, os.Getpid())
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return fmt.Errorf("cannot write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, file); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot write %s: %w", file, err)
	}
	return nil
}

// writeFailedMeta records a backup that did not finish. It keeps the timing
// fields of a completed backup, so the UI still shows how long the failed run
// took instead of an empty duration.
func (b *Backup) writeFailedMeta(dir, name, kind string, started int64, extra map[string]any) {
	now := time.Now()
	meta := map[string]any{
		"name":        name,
		"type":        kind,
		"status":      "failed",
		"started":     time.Unix(started, 0).Format("20060102-150405"),
		"finished":    now.Format("20060102-150405"),
		"seconds":     now.Unix() - started,
		"started_at":  started,
		"finished_at": now.Unix(),
	}
	for key, value := range extra {
		meta[key] = value
	}
	_ = b.WriteMeta(dir, meta)
}

// ReadCheckpoints parses the checkpoint file a backup wrote. xtrabackup writes
// xtrabackup_checkpoints; mariadb-backup writes mariadb_backup_checkpoints.
// MariaDB also calls a full backup "full-backuped", which is stored as "full"
// so the rest of the code sees one name.
func (b *Backup) ReadCheckpoints(dir string) map[string]string {
	checkpoints := map[string]string{}
	var raw []byte
	var err error
	for _, name := range []string{"xtrabackup_checkpoints", "mariadb_backup_checkpoints"} {
		raw, err = os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			break
		}
	}
	if err != nil {
		return checkpoints
	}
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, ok := splitCheckpoint(line)
		if ok {
			checkpoints[key] = value
		}
	}
	if checkpoints["backup_type"] == "full-backuped" {
		checkpoints["backup_type"] = "full"
	}
	return checkpoints
}

func splitCheckpoint(line string) (string, string, bool) {
	line = strings.TrimRight(line, "\r")
	index := strings.Index(line, "=")
	if index < 0 {
		return "", "", false
	}
	key := strings.TrimSpace(line[:index])
	value := strings.TrimSpace(line[index+1:])
	if key == "" {
		return "", "", false
	}
	for _, char := range key {
		if (char < 'A' || char > 'Z') && (char < 'a' || char > 'z') &&
			(char < '0' || char > '9') && char != '_' {
			return "", "", false
		}
	}
	return key, value, true
}

// DirSize is the total size of the regular files below dir.
func (b *Backup) DirSize(dir string) int64 {
	var total int64
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// HumanSize renders bytes the way the UI and the CLI show them.
func HumanSize(bytes int64) string {
	if bytes < 0 {
		bytes = 0
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	value := float64(bytes)
	index := 0
	for value >= 1024 && index < len(units)-1 {
		value /= 1024
		index++
	}
	if index == 0 {
		return fmt.Sprintf("%d %s", bytes, units[index])
	}
	return fmt.Sprintf("%.1f %s", value, units[index])
}

// ---------------------------------------------------------------------- scan --

// Entries lists the finished-looking backup directories, newest last.
func (b *Backup) Entries() ([]*Entry, error) {
	root, err := b.Root()
	if err != nil {
		return nil, err
	}

	items, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("cannot read backup root %s: %w", root, err)
	}

	var names []string
	for _, item := range items {
		if !item.IsDir() || !namePattern.MatchString(item.Name()) {
			continue
		}
		names = append(names, item.Name())
	}
	sort.Strings(names)

	entries := make([]*Entry, 0, len(names))
	for _, name := range names {
		match := namePattern.FindStringSubmatch(name)
		dir := filepath.Join(root, name)
		entries = append(entries, &Entry{
			Name:        name,
			Dir:         dir,
			Stamp:       match[1],
			Type:        match[2],
			Meta:        b.ReadMeta(dir),
			Checkpoints: b.ReadCheckpoints(dir),
		})
	}
	return entries, nil
}

// Find is the entry with this name, or nil.
func (b *Backup) Find(name string) *Entry {
	if name == "" {
		return nil
	}
	entries, err := b.Entries()
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if entry.Name == name {
			return entry
		}
	}
	return nil
}

// LatestEntry is the newest backup, or nil.
func (b *Backup) LatestEntry() *Entry {
	entries, err := b.Entries()
	if err != nil || len(entries) == 0 {
		return nil
	}
	return entries[len(entries)-1]
}

// Restorable is true for a backup that finished and has checkpoints, so its data
// is complete. A failed run leaves an almost empty directory behind: nothing can
// be built on it or restored from it.
func (b *Backup) Restorable(entry *Entry) bool {
	if entry == nil {
		return false
	}
	if status, ok := metaString(entry.Meta, "status"); ok && status != "ok" {
		return false
	}
	toLSN, ok := entry.Checkpoints["to_lsn"]
	return ok && toLSN != ""
}

// Usable is true for a backup an increment may build on: complete, and not
// already prepared (a prepared base cannot take another increment).
func (b *Backup) Usable(entry *Entry) bool {
	if !b.Restorable(entry) {
		return false
	}
	if checkpointPrepared(entry.Checkpoints) {
		return false
	}
	return true
}

// ChainTip is the newest backup an increment can build on.
func (b *Backup) ChainTip() *Entry {
	entries, err := b.Entries()
	if err != nil || len(entries) == 0 {
		return nil
	}

	newest := entries[len(entries)-1]
	var usable []*Entry
	for _, entry := range entries {
		if b.Usable(entry) {
			usable = append(usable, entry)
		}
	}

	if len(usable) == 0 {
		b.Log.Warnf("no usable backup to build on; newest is %s", newest.Name)
		return nil
	}

	tip := usable[len(usable)-1]
	if tip.Name != newest.Name {
		var skipped []string
		for _, entry := range entries {
			if !b.Usable(entry) {
				skipped = append(skipped, entry.Name)
			}
		}
		b.Log.Warnf("skipping unusable backup(s): %s", strings.Join(skipped, ", "))
	}
	return tip
}

// ChainFor is the full backup and the increments up to (and including) name.
func (b *Backup) ChainFor(name string) ([]*Entry, error) {
	entries, err := b.Entries()
	if err != nil {
		return nil, err
	}

	byName := make(map[string]*Entry, len(entries))
	for _, entry := range entries {
		byName[entry.Name] = entry
	}
	start := byName[name]
	if start == nil {
		root, _ := b.Root()
		return nil, fmt.Errorf("no backup named %s under %s", name, root)
	}

	// The chain is followed through the basedir each backup recorded. The order
	// of the names is not enough: two backups can share a second, and then a new
	// full sorts in front of an increment that belongs to the older one. A backup
	// from before basedir was recorded falls back to the newest finished full in
	// front of it, which is what the names say.
	var chain []*Entry
	seen := map[string]bool{}
	for current := start; current != nil && !seen[current.Name]; {
		seen[current.Name] = true
		chain = append([]*Entry{current}, chain...)
		if current.Type == "full" {
			break
		}
		base := ""
		if current.Meta != nil {
			base, _ = metaString(current.Meta, "basedir")
		}
		if next, ok := byName[base]; ok && !seen[next.Name] && b.Restorable(next) {
			current = next
			continue
		}
		current = b.fullBefore(entries, current)
	}
	if len(chain) == 0 || chain[0].Type != "full" || !b.Restorable(chain[0]) {
		return nil, fmt.Errorf("no finished full backup before %s, so it cannot be restored", name)
	}
	return chain, nil
}

// fullBefore is the newest finished full backup in front of entry in the list.
// It is the fallback for an increment that recorded no basedir.
func (b *Backup) fullBefore(entries []*Entry, entry *Entry) *Entry {
	index := -1
	for i, item := range entries {
		if item.Name == entry.Name {
			index = i
		}
	}
	for i := index - 1; i >= 0; i-- {
		if entries[i].Type == "full" && b.Restorable(entries[i]) {
			return entries[i]
		}
	}
	return nil
}

// ------------------------------------------------------------------ commands --

// backupName is the directory the next backup takes. A job carries its id, so a
// backup started from the UI or the scheduler is named after the job that made
// it: the row in the table and its log then share one name.
func (b *Backup) backupName(kind string) string {
	job := b.JobID
	if job == "" {
		job = os.Getenv("XTRACHAIN_JOB_ID")
	}
	if matched, _ := regexp.MatchString(`^[0-9]{8}-[0-9]{6}-`+kind+`$`, job); matched {
		return job
	}
	return time.Now().Format("20060102-150405") + "-" + kind
}

// TakeFull runs a full backup. The result is the exit code the CLI returns.
func (b *Backup) TakeFull() (int, error) {
	return b.WithLock("full backup", b.takeFull)
}

func (b *Backup) takeFull() (int, error) {
	b.ApplyPasswordEnv()
	if err := b.CheckNodeHealth("full backup", b.Config.BackupRoot()); err != nil {
		return 1, err
	}
	if err := b.Preflight(); err != nil {
		return 1, err
	}
	if err := b.CheckDatadirAccess(); err != nil {
		return 1, err
	}

	name := b.backupName("full")
	root, err := b.Root()
	if err != nil {
		return 1, err
	}
	if spaceErr := b.CheckFreeSpace(root, b.Datadir(), "full backup"); spaceErr != nil {
		return 1, spaceErr
	}
	dir := filepath.Join(root, name)

	if exists(dir) {
		return 1, fmt.Errorf("backup directory already exists: %s", dir)
	}

	b.Log.Infof("full backup %s -> %s", name, dir)
	started := time.Now().Unix()

	bin := b.ToolBin()
	b.Log.Infof("using %s", bin)
	defaults, err := b.DefaultsArgs()
	if err != nil {
		return 1, err
	}
	argv := append([]string{bin}, defaults...)
	argv = append(argv, "--backup", "--target-dir="+dir)
	argv = append(argv, b.SlaveInfoArgs()...)
	tuning, err := b.TuningArgs(bin)
	if err != nil {
		b.CleanupDefaults()
		return 1, err
	}
	argv = append(argv, tuning...)

	rc := b.Run.Run(argv...)
	b.CleanupDefaults()

	if b.Run.DryRun {
		return 0, nil
	}

	if rc != 0 {
		b.writeFailedMeta(dir, name, "full", started, map[string]any{"exit": rc})
		b.Log.Errorf("xtrabackup exited %d; partial backup left in %s", rc, dir)
		// A full backup that did not finish is never a base, and it is not part
		// of the chain either: the chain still ends at the last backup that
		// finished, so increments can go on from there. TakeIncremental checks
		// that chain before it starts.
		b.Log.Warnf("%s failed and is skipped; the chain still ends at the last finished backup", name)
		return 1, nil
	}

	if err := b.encryptForMariaDB(dir, bin); err != nil {
		b.writeFailedMeta(dir, name, "full", started, map[string]any{"reason": "encrypt-failed"})
		b.Log.Errorf("could not encrypt %s: %v", name, err)
		return 1, nil
	}

	meta := b.Record(name, dir, "full", started, "")
	b.noteSlaveInfo(dir, meta)
	if status, _ := metaString(meta, "status"); status != "ok" {
		b.Log.Errorf("full backup %s did not leave a complete backup; marked failed", name)
		return 1, nil
	}
	state := b.ChainState()
	state.ClearFullRequired() // a full backup starts a new chain
	state.ClearIncFailures()
	return 0, nil
}

// TakeIncremental runs an incremental backup on the newest usable base.
func (b *Backup) TakeIncremental() (int, error) {
	return b.WithLock("incremental backup", b.takeIncremental)
}

func (b *Backup) takeIncremental() (int, error) {
	b.ApplyPasswordEnv()
	if err := b.CheckNodeHealth("incremental backup", b.Config.BackupRoot()); err != nil {
		return 1, err
	}
	if err := b.Preflight(); err != nil {
		return 1, err
	}
	if err := b.CheckDatadirAccess(); err != nil {
		return 1, err
	}

	if err := b.CheckFreeSpace(b.Config.BackupRoot(), b.Datadir(), "incremental backup"); err != nil {
		return 1, err
	}

	if why := b.ChainState().FullRequired(); why != "" {
		return 1, fmt.Errorf("a full backup must come first (%s); the chain was reset or the incremental backups keep failing — run `xtrachain full`", why)
	}

	tip := b.ChainTip()
	if tip == nil {
		return 1, errors.New("no full backup found; run `xtrachain full` first")
	}
	if checkpointPrepared(tip.Checkpoints) {
		return 1, fmt.Errorf("%s is already prepared and cannot take more increments", tip.Name)
	}
	// The chain, not the list, decides: a failed full is skipped above, so an
	// increment still goes on from the last backup that finished. The check
	// reads the recorded checkpoints only and costs nothing.
	problems, err := b.ChainProblems(tip.Name)
	if err != nil {
		return 1, err
	}
	if len(problems) > 0 {
		return 1, fmt.Errorf("the chain ending at %s is broken (%s); run `xtrachain full`", tip.Name, problems[0])
	}

	name := b.backupName("inc")
	root, err := b.Root()
	if err != nil {
		return 1, err
	}
	dir := filepath.Join(root, name)
	if exists(dir) {
		return 1, fmt.Errorf("backup directory already exists: %s", dir)
	}

	b.Log.Infof("incremental backup %s based on %s", name, tip.Name)
	started := time.Now().Unix()

	bin := b.ToolBin()
	b.Log.Infof("using %s", bin)
	defaults, err := b.DefaultsArgs()
	if err != nil {
		return 1, err
	}
	argv := append([]string{bin}, defaults...)
	argv = append(argv, "--backup", "--target-dir="+dir, "--incremental-basedir="+tip.Dir)
	argv = append(argv, b.SlaveInfoArgs()...)
	tuning, err := b.TuningArgs(bin)
	if err != nil {
		b.CleanupDefaults()
		return 1, err
	}
	argv = append(argv, tuning...)

	rc := b.Run.Run(argv...)
	b.CleanupDefaults()

	if b.Run.DryRun {
		return 0, nil
	}

	if rc != 0 {
		b.writeFailedMeta(dir, name, "inc", started, map[string]any{"exit": rc, "basedir": tip.Name})
		b.Log.Errorf("xtrabackup exited %d; partial backup left in %s", rc, dir)
		return 1, nil
	}

	// The increment must continue the chain it was built on. A mismatch means
	// another backup ran in between or the data is not what was asked for: such
	// an increment cannot be applied, so it is failed here.
	expected := tip.Checkpoints["to_lsn"]
	checkpoints := b.ReadCheckpoints(dir)
	actual := checkpoints["from_lsn"]
	if expected != "" && actual != "" && expected != actual {
		b.writeFailedMeta(dir, name, "inc", started, map[string]any{
			"reason": "lsn-mismatch", "basedir": tip.Name,
			"from_lsn": actual, "to_lsn": checkpoints["to_lsn"],
		})
		b.Log.Errorf("LSN mismatch: %s ends at %s but %s starts at %s; marked failed, the chain still ends at the last good backup",
			tip.Name, expected, name, actual)
		return 1, nil
	}

	if err := b.encryptForMariaDB(dir, bin); err != nil {
		b.writeFailedMeta(dir, name, "inc", started, map[string]any{"reason": "encrypt-failed", "basedir": tip.Name})
		b.Log.Errorf("could not encrypt %s: %v", name, err)
		return 1, nil
	}

	meta := b.Record(name, dir, "inc", started, tip.Name)
	b.noteSlaveInfo(dir, meta)
	if status, _ := metaString(meta, "status"); status != "ok" {
		b.Log.Errorf("incremental %s did not leave a complete backup; marked failed", name)
		return 1, nil
	}

	return 0, nil
}

// Record writes manager.json for a backup that finished.
func (b *Backup) Record(name, dir, kind string, started int64, basedir string) map[string]any {
	checkpoints := b.ReadCheckpoints(dir)
	now := time.Now()
	seconds := now.Unix() - started

	meta := map[string]any{
		"name":        name,
		"type":        kind,
		"status":      "ok",
		"started":     time.Unix(started, 0).Format("20060102-150405"),
		"finished":    now.Format("20060102-150405"),
		"seconds":     seconds,
		"started_at":  started,
		"finished_at": now.Unix(),
		"bytes":       b.DirSize(dir),
		"from_lsn":    optional(checkpoints, "from_lsn"),
		"to_lsn":      optional(checkpoints, "to_lsn"),
		"backup_type": optional(checkpoints, "backup_type"),
		"bin":         b.ToolBin(),
		"basedir":     nilIfEmpty(basedir),
		"prepared":    false,
		// What this backup was written with. A restore decrypts and unpacks it
		// with these, not with whatever the config says by then: an operator may
		// turn encryption or compression on or off between a full and its
		// increments, and an old chain still has to open.
		"compress": storedCompress(b.Config, b.ToolBin()),
		"encrypt":  b.Config.Encrypt(),
	}
	if b.Config.Encrypt() != "none" {
		meta["encrypt_key_file"] = b.Config.EncryptKeyFile()
		id := b.encryptKeyID
		if id == "" {
			if got, err := b.Config.EncryptKeyID(); err == nil {
				id = got
			} else {
				b.Log.Warnf("cannot record the backup key id: %v", err)
			}
		}
		if id != "" {
			meta["encrypt_key_id"] = id
		}
	}
	// A backup is only ok when the tool can prove what it wrote: the
	// checkpoints must name an end LSN, a full must hold its system tablespace,
	// and every data file goes into the SHA-256 manifest.
	manifest, hasManifest := b.DirManifest(dir)
	if hasManifest {
		meta["manifest"] = manifest
	}
	if toLSN, _ := optional(checkpoints, "to_lsn").(string); toLSN == "" {
		meta["status"] = "failed"
		meta["reason"] = "no-checkpoints"
	} else if kind == "full" && !b.HasSystemTablespace(dir) {
		meta["status"] = "failed"
		meta["reason"] = "missing-system-tablespace"
	} else if !hasManifest {
		meta["status"] = "failed"
		meta["reason"] = "unreadable-backup"
	}
	_ = b.WriteMeta(dir, meta)

	toLSN, _ := meta["to_lsn"].(string)
	if toLSN == "" {
		toLSN = "?"
	}
	bytes, _ := meta["bytes"].(int64)
	b.Log.Infof("%s finished in %ds, %s, to_lsn %s", name, seconds, HumanSize(bytes), toLSN)
	return meta
}

// PrepareDirs applies the log of a chain. base is the full backup entry, chain
// the full plus increments. Works on any directory pair, so it serves both the
// in-place prepare command and the staged copy used by validate/restore.
func (b *Backup) PrepareDirs(base *Entry, chain []*Entry) (int, error) {
	rc, err := b.prepareDirs(base, chain)
	b.CleanupDefaults()
	return rc, err
}

func (b *Backup) prepareDirs(base *Entry, chain []*Entry) (int, error) {
	b.ApplyPasswordEnv()

	// Decrypt first, then decompress: xtrabackup compresses a file and encrypts
	// the result, so the compressed name is what the encrypted file holds.
	for _, entry := range chain {
		if rc, err := b.DecryptEntry(entry); err != nil || rc != 0 {
			return 1, err
		}
		if rc, err := b.DecompressEntry(entry); err != nil || rc != 0 {
			return 1, err
		}
	}

	bin := b.ToolForEntry(base)
	prepare, err := b.prepareArgsFor(bin)
	if err != nil {
		return 1, err
	}

	if len(chain) == 1 {
		argv := append(append([]string{}, prepare...), "--target-dir="+base.Dir)
		if rc := b.Run.Run(argv...); rc != 0 {
			return 1, nil
		}
		return 0, nil
	}

	if isMariaDBBin(bin) {
		// mariadb-backup has no --apply-log-only. It prepares the full copy,
		// then each increment is applied to that prepared copy in chain order.
		argv := append(append([]string{}, prepare...), "--target-dir="+base.Dir)
		if rc := b.Run.Run(argv...); rc != 0 {
			return 1, nil
		}
		for i := 1; i < len(chain); i++ {
			entry := chain[i]
			argv := append([]string{}, prepare...)
			argv = append(argv, "--target-dir="+base.Dir, "--incremental-dir="+entry.Dir)
			if rc := b.Run.Run(argv...); rc != 0 {
				return 1, nil
			}
		}
		return 0, nil
	}

	argv := append(append([]string{}, prepare...), "--apply-log-only", "--target-dir="+base.Dir)
	if rc := b.Run.Run(argv...); rc != 0 {
		return 1, nil
	}

	for i := 1; i < len(chain); i++ {
		entry := chain[i]
		last := i == len(chain)-1
		argv := append([]string{}, prepare...)
		if !last {
			argv = append(argv, "--apply-log-only")
		}
		argv = append(argv, "--target-dir="+base.Dir, "--incremental-dir="+entry.Dir)
		if rc := b.Run.Run(argv...); rc != 0 {
			return 1, nil
		}
	}
	return 0, nil
}

func (b *Backup) prepareArgsFor(bin string) ([]string, error) {
	defaults, err := b.DefaultsArgs()
	if err != nil {
		return nil, err
	}
	argv := append([]string{bin}, defaults...)
	argv = append(argv, "--prepare")
	return argv, nil
}

// Prepare applies the log of a chain in place. Without a name it takes the
// newest backup, as the command's help says.
func (b *Backup) Prepare(name string) (int, error) {
	return b.WithLock("prepare", func() (int, error) { return b.prepare(name) })
}

func (b *Backup) prepare(name string) (int, error) {
	if name == "" {
		latest := b.LatestEntry()
		if latest == nil {
			return 1, errors.New("no backups to prepare")
		}
		name = latest.Name
	}

	entry := b.Find(name)
	if !b.Restorable(entry) {
		return 1, fmt.Errorf("%s did not finish, so it has nothing to prepare", name)
	}

	chain, err := b.ChainFor(name)
	if err != nil {
		return 1, err
	}
	base := chain[0]

	if base.Type != "full" {
		return 1, fmt.Errorf("the chain for %s does not start with a full backup", name)
	}
	if checkpointPrepared(base.Checkpoints) {
		return 1, fmt.Errorf("%s is already prepared", base.Name)
	}

	names := make([]string, len(chain))
	for i, item := range chain {
		names[i] = item.Name
	}
	b.Log.Infof("preparing chain: %s", strings.Join(names, " -> "))
	if rc, err := b.PrepareDirs(base, chain); err != nil || rc != 0 {
		return rc, err
	}

	if !b.Run.DryRun {
		meta := b.ReadMeta(base.Dir)
		if meta == nil {
			meta = map[string]any{"name": base.Name, "type": base.Type, "status": "ok"}
		}
		meta["prepared"] = true
		meta["prepared_at"] = time.Now().Format("20060102-150405")
		meta["prepared_chain"] = len(chain)
		_ = b.WriteMeta(base.Dir, meta)
	}

	if b.Run.DryRun {
		b.Log.Infof("dry run: chain for %s would be prepared", base.Name)
		return 0, nil
	}

	b.Log.Infof("chain prepared; restore from %s", base.Name)
	return 0, nil
}

// ListBackups prints the table the `list` command shows.
func (b *Backup) ListBackups() (int, error) {
	entries, err := b.Entries()
	if err != nil {
		return 1, err
	}
	if len(entries) == 0 {
		root, _ := b.Root()
		b.Log.Infof("no backups under %s", root)
		return 0, nil
	}

	fmt.Printf("%-22s %-5s %-8s %10s %-14s %s\n", "NAME", "TYPE", "STATUS", "SIZE", "TO_LSN", "PREPARED")
	for _, entry := range entries {
		size := b.DirSize(entry.Dir)
		if value, ok := metaNumber(entry.Meta, "bytes"); ok {
			size = value
		}
		status, ok := metaString(entry.Meta, "status")
		if !ok {
			status = "incomplete"
		}
		toLSN := entry.Checkpoints["to_lsn"]
		if toLSN == "" {
			toLSN = "-"
		}
		prepared := "no"
		if value, ok := entry.Meta["prepared"].(bool); ok && value {
			prepared = "yes"
		}
		fmt.Printf("%-22s %-5s %-8s %10s %-14s %s\n",
			entry.Name, entry.Type, status, HumanSize(size), toLSN, prepared)
	}
	return 0, nil
}

// Status logs the newest backup.
func (b *Backup) Status() (int, error) {
	entries, err := b.Entries()
	if err != nil {
		return 1, err
	}
	root, _ := b.Root()
	b.Log.Infof("backup root: %s", root)

	fulls, incs := 0, 0
	for _, entry := range entries {
		if entry.Type == "full" {
			fulls++
		} else {
			incs++
		}
	}
	b.Log.Infof("backups: %d (%d full, %d incremental)", len(entries), fulls, incs)

	if len(entries) == 0 {
		b.Log.Info("no backups yet")
		return 0, nil
	}

	latest := entries[len(entries)-1]
	status, ok := metaString(latest.Meta, "status")
	if !ok {
		status = "incomplete"
	}
	toLSN := latest.Checkpoints["to_lsn"]
	if toLSN == "" {
		toLSN = "-"
	}
	b.Log.Infof("newest: %s (%s, %s, to_lsn %s)", latest.Name, latest.Type, status, toLSN)
	prepared := "no"
	if value, ok := latest.Meta["prepared"].(bool); ok && value {
		prepared = "yes"
	}
	b.Log.Infof("prepared: %s", prepared)
	return 0, nil
}

// HasSystemTablespace checks for ibdata1 (compressed or encrypted names too) or
// the redo log, so a complete backup is not called broken.
func (b *Backup) HasSystemTablespace(dir string) bool {
	if !isDir(dir) {
		return false
	}
	if exists(filepath.Join(dir, "xtrabackup_logfile")) {
		return true
	}

	items, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, item := range items {
		name := item.Name()
		if name == "ibdata1" || strings.HasPrefix(name, "ibdata1.") {
			return true
		}
	}
	return false
}

// isPrepared says whether this entry already absorbed its increments, by the
// flag this tool records and by the marker xtrabackup writes.
func isPrepared(entry *Entry) bool {
	if entry == nil {
		return false
	}
	if value, ok := entry.Meta["prepared"].(bool); ok && value {
		return true
	}
	return checkpointPrepared(entry.Checkpoints)
}

// parseChainLSN reads one numeric LSN from a checkpoint file.
func parseChainLSN(value string) (uint64, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	number, err := strconv.ParseUint(value, 10, 64)
	return number, err == nil
}

// ChainProblems is what stops the chain that ends at name from being trusted.
// It reads the recorded checkpoints, metadata and checkpoint file names only,
// so it costs little and is safe to run before every increment.
func (b *Backup) ChainProblems(name string) ([]string, error) {
	chain, err := b.ChainFor(name)
	if err != nil {
		return nil, err
	}
	if len(chain) == 0 {
		return []string{"no full backup before " + name}, nil
	}

	var problems []string
	base := chain[0]
	// A prepared base has already absorbed its increments, so its to_lsn moved
	// past the from_lsn they recorded. Comparing the two would call a chain that
	// restores fine broken, so a prepared base is checked against the newest
	// increment instead.
	prepared := isPrepared(base)
	last := base.Checkpoints["to_lsn"]

	baseTool := backupToolFamily(base)
	baseFormat := backupFormatFamily(base.Dir)
	if baseFormat == "mixed" {
		problems = append(problems, fmt.Sprintf(
			"%s has both xtrabackup_checkpoints and mariadb_backup_checkpoints (mixed backup formats)", base.Name))
	}

	// The LSN must not move backwards. A prepared base carries the final
	// to_lsn of the chain, so its to_lsn is not compared with the increments.
	var prevTo string
	var prevToLSN uint64
	havePrevTo := false

	for index, item := range chain {
		checkpoints := item.Checkpoints
		if len(checkpoints) == 0 {
			problems = append(problems, fmt.Sprintf("%s: checkpoints are missing", item.Name))
			continue
		}
		for _, key := range []string{"backup_type", "from_lsn", "to_lsn"} {
			if checkpoints[key] == "" {
				problems = append(problems, fmt.Sprintf("%s: checkpoints have no %s", item.Name, key))
			}
		}

		fromLSN, fromOK := parseChainLSN(checkpoints["from_lsn"])
		if checkpoints["from_lsn"] != "" && !fromOK {
			problems = append(problems, fmt.Sprintf("%s: from_lsn %q is not a number", item.Name, checkpoints["from_lsn"]))
		}
		toLSN, toOK := parseChainLSN(checkpoints["to_lsn"])
		if checkpoints["to_lsn"] != "" && !toOK {
			problems = append(problems, fmt.Sprintf("%s: to_lsn %q is not a number", item.Name, checkpoints["to_lsn"]))
		}
		if fromOK && toOK && toLSN < fromLSN {
			problems = append(problems, fmt.Sprintf(
				"%s: to_lsn %s is lower than from_lsn %s (decreasing LSN)",
				item.Name, checkpoints["to_lsn"], checkpoints["from_lsn"]))
		}
		if !prepared && item.Type == "inc" && last != "" && checkpoints["from_lsn"] != "" &&
			checkpoints["from_lsn"] != last {
			problems = append(problems, fmt.Sprintf(
				"%s: from_lsn %s does not continue the previous to_lsn %s",
				item.Name, checkpoints["from_lsn"], last))
		}
		if checkpoints["to_lsn"] != "" {
			last = checkpoints["to_lsn"]
		}

		tool := backupToolFamily(item)
		format := backupFormatFamily(item.Dir)
		if format == "mixed" && index > 0 {
			problems = append(problems, fmt.Sprintf(
				"%s has both xtrabackup_checkpoints and mariadb_backup_checkpoints (mixed backup formats)", item.Name))
		}
		if tool != "" && tool != "mixed" && format != "" && format != "mixed" && tool != format {
			problems = append(problems, fmt.Sprintf(
				"%s records backup tool %s but its checkpoints use the %s format (mixed backup tool and format)",
				item.Name, tool, format))
		}
		if index > 0 {
			if format != "" && baseFormat != "" && format != "mixed" && baseFormat != "mixed" && format != baseFormat {
				problems = append(problems, fmt.Sprintf(
					"%s uses backup format %s, but the chain base %s uses %s (mixed backup formats)",
					item.Name, format, base.Name, baseFormat))
			}
			if tool != "" && baseTool != "" && tool != "mixed" && baseTool != "mixed" && tool != baseTool {
				problems = append(problems, fmt.Sprintf(
					"%s uses backup tool %s, but the chain base %s uses %s (mixed backup tools)",
					item.Name, tool, base.Name, baseTool))
			}
		}

		if index != 0 || !prepared {
			if havePrevTo {
				if toOK && toLSN < prevToLSN {
					problems = append(problems, fmt.Sprintf(
						"%s: to_lsn %s is lower than the previous to_lsn %s (decreasing LSN)",
						item.Name, checkpoints["to_lsn"], prevTo))
				}
				if prepared && fromOK && fromLSN < prevToLSN {
					problems = append(problems, fmt.Sprintf(
						"%s: from_lsn %s is lower than the previous to_lsn %s (decreasing LSN)",
						item.Name, checkpoints["from_lsn"], prevTo))
				}
			}
			if toOK {
				prevTo = checkpoints["to_lsn"]
				prevToLSN = toLSN
				havePrevTo = true
			}
		}

		if item.Meta == nil {
			problems = append(problems, fmt.Sprintf("%s: manager.json is missing", item.Name))
		} else if status, ok := metaString(item.Meta, "status"); ok && status != "ok" {
			problems = append(problems, fmt.Sprintf("%s: recorded status is '%s'", item.Name, status))
		}
		if item.Type == "full" && !b.HasSystemTablespace(item.Dir) {
			problems = append(problems, fmt.Sprintf("%s: ibdata1 is missing (incomplete full backup)", item.Name))
		}
	}

	// The other half of the check: when the base is prepared, its to_lsn must be
	// the end of the chain, or an increment was prepared somewhere else.
	if prepared && len(chain) > 1 {
		newest := chain[len(chain)-1]
		if got, want := base.Checkpoints["to_lsn"], newest.Checkpoints["to_lsn"]; got != "" && want != "" && got != want {
			problems = append(problems, fmt.Sprintf(
				"%s is prepared to %s but %s ends at %s: an increment was not applied",
				base.Name, got, newest.Name, want))
		}
	}

	return problems, nil
}

// Verify checks a backup and the chain it depends on.
func (b *Backup) Verify(name string) (int, error) {
	if name == "" {
		latest := b.LatestEntry()
		if latest == nil {
			b.Log.Error("no backups to verify")
			return 1, nil
		}
		name = latest.Name
	}

	entry := b.Find(name)
	if entry == nil {
		b.Log.Errorf("no backup named %s", name)
		return 1, nil
	}

	chain, err := b.ChainFor(name)
	if err != nil {
		b.Log.Error(err.Error())
		return 1, nil
	}

	problems, err := b.ChainProblems(name)
	if err != nil {
		b.Log.Error(err.Error())
		return 1, nil
	}
	if len(problems) == 0 {
		problems = append(problems, b.ChecksumProblems(name)...)
	}
	prepared := isPrepared(chain[0])

	if len(problems) == 0 {
		b.Log.Infof("%s and its chain look consistent (%d backups)", name, len(chain))
		shown := "no"
		if prepared {
			shown = "yes"
		}
		b.Log.Infof("prepared: %s", shown)
		return 0, nil
	}

	b.Log.Errorf("%s has %d problem(s):", name, len(problems))
	for _, problem := range problems {
		b.Log.Errorf("  - %s", problem)
	}
	return 1, nil
}

// Prune deletes chains beyond the retention policy.
func (b *Backup) Prune(keep int64, hasKeep bool) (int, error) {
	return b.WithLock("prune", func() (int, error) { return b.prune(keep, hasKeep) })
}

func (b *Backup) prune(keep int64, hasKeep bool) (int, error) {
	entries, err := b.Entries()
	if err != nil {
		return 1, err
	}
	if len(entries) == 0 {
		b.Log.Info("no backups to prune")
		return 0, nil
	}

	chains := b.pruneChains(entries)

	if !hasKeep {
		keep = b.Config.KeepFull()
	}
	apply := b.Yes && !b.Run.DryRun
	cutoff := time.Now().Unix() - b.Config.MaxAgeDays()*86400

	var doomed [][]*Entry
	total := len(chains)
	for i, chain := range chains {
		newest := chain[len(chain)-1]
		fromNewest := total - 1 - i

		if chain[0].Type != "full" {
			b.Log.Warnf("%s: incremental without a full backup, left alone", newest.Name)
			continue
		}

		// The newest chain is always kept: it is the only one guaranteed restorable.
		if fromNewest < 1 {
			continue
		}

		tooOld := false
		if info, err := os.Stat(newest.Dir); err == nil {
			if info.ModTime().Unix() > 0 && info.ModTime().Unix() < cutoff {
				tooOld = true
			}
		}

		// The newest chain is kept; every older chain beyond the count goes, and
		// an old one goes whatever the count says.
		if int64(fromNewest) >= keep || tooOld {
			doomed = append(doomed, chain)
		}
	}

	if len(doomed) == 0 {
		b.Log.Infof("nothing to prune (keeping %d chain(s))", keep)
		return 0, nil
	}

	for _, chain := range doomed {
		for _, entry := range chain {
			if apply {
				if err := os.RemoveAll(entry.Dir); err != nil {
					b.Log.Errorf("could not remove %s: %v", entry.Dir, err)
					return 1, nil
				}
				b.Log.Infof("removed %s", entry.Name)
			} else {
				b.Log.Infof("would remove %s", entry.Name)
			}
		}
	}

	if !apply {
		b.Log.Info("pass --yes to delete these backups")
	}
	return 0, nil
}

// pruneChains groups the entries into retention chains. Each increment joins
// the chain of the full backup it recorded in basedir, as ChainFor follows it:
// the order of the names is not enough, because a full taken in the same second
// sorts in front of an increment that belongs to an older chain. An increment
// with no finished full of its own is a chain of one, and prune leaves it alone.
func (b *Backup) pruneChains(entries []*Entry) [][]*Entry {
	attached := make(map[string][]*Entry)
	inChain := make(map[string]bool)
	for _, entry := range entries {
		if entry.Type == "full" {
			continue
		}
		chain, err := b.ChainFor(entry.Name)
		if err != nil || len(chain) == 0 {
			continue
		}
		base := chain[0].Name
		attached[base] = append(attached[base], entry)
		inChain[entry.Name] = true
	}

	var chains [][]*Entry
	for _, entry := range entries {
		if entry.Type == "full" {
			chains = append(chains, append([]*Entry{entry}, attached[entry.Name]...))
			continue
		}
		if inChain[entry.Name] {
			continue
		}
		chains = append(chains, []*Entry{entry})
	}
	return chains
}

// DeleteBackup deletes one backup directory. A backup a later incremental was
// taken from is refused: removing it would leave those increments with no base.
func (b *Backup) DeleteBackup(name string) (int, error) {
	return b.WithLock("delete", func() (int, error) { return b.deleteBackup(name) })
}

func (b *Backup) deleteBackup(name string) (int, error) {
	if name == "" || !safeNamePattern.MatchString(name) {
		b.Log.Error("delete needs one backup name")
		return 1, nil
	}

	entry := b.Find(name)
	if entry == nil {
		b.Log.Errorf("no backup named %s", name)
		return 1, nil
	}

	entries, err := b.Entries()
	if err != nil {
		return 1, err
	}

	if dependent := dependentsOf(name, entries); len(dependent) > 0 {
		b.Log.Errorf("%s is the base of %s; delete those backups first, or the chain has no base",
			name, strings.Join(dependent, ", "))
		return 1, nil
	}

	if err := os.RemoveAll(entry.Dir); err != nil {
		b.Log.Errorf("could not remove %s: %v", entry.Dir, err)
		return 1, nil
	}

	b.Log.Infof("deleted %s", name)
	return 0, nil
}

// dependentsOf lists the backups that cannot open without name: the ones whose
// chain link leads back to it. The link is basedir in manager.json; an increment
// from before that field was recorded is tied to the full in front of it, which
// is what the name order says.
//
// A failed full backup has no links, so it is not the base of anything and can
// be deleted even when increments taken later sit in the list.
func dependentsOf(name string, entries []*Entry) []string {
	byName := make(map[string]*Entry, len(entries))
	order := make([]string, 0, len(entries))
	for _, entry := range entries {
		byName[entry.Name] = entry
		order = append(order, entry.Name)
	}

	children := map[string][]string{}
	currentFull := ""
	for _, item := range order {
		entry := byName[item]
		base, _ := entry.Meta["basedir"].(string)
		if base == "" && entry.Type == "inc" {
			base = currentFull
		}
		if base != "" {
			children[base] = append(children[base], item)
		}
		if entry.Type == "full" {
			currentFull = item
		}
	}

	var out []string
	seen := map[string]bool{name: true}
	queue := []string{name}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, child := range children[current] {
			if seen[child] {
				continue
			}
			seen[child] = true
			out = append(out, child)
			queue = append(queue, child)
		}
	}
	sort.Strings(out)
	return out
}

// --------------------------------------------------------- staging & restore --

// StageRoot is the directory chains are copied into for validate and restore.
func (b *Backup) StageRoot() (string, error) {
	dir := b.Config.StageRoot()
	if !isDir(dir) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		_ = os.Chmod(dir, 0o700)
	}
	return dir, nil
}

// FreeBytes is the free space on the filesystem holding path.
func (b *Backup) FreeBytes(path string) (int64, bool) {
	dir := path
	for !isDir(dir) && dir != "" && filepath.Dir(dir) != dir {
		dir = filepath.Dir(dir)
	}

	lines, rc := b.Run.Capture("df", "-Pk", dir)
	if rc != 0 || len(lines) == 0 {
		return 0, false
	}
	if len(lines) < 2 {
		return 0, false
	}
	fields := strings.Fields(lines[1])
	if len(fields) < 4 {
		return 0, false
	}
	value, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return 0, false
	}
	return value * 1024, true
}

// CopyTree copies a backup directory with cp -a, the way the Perl version did.
func (b *Backup) CopyTree(from, to string) error {
	if b.Run.DryRun {
		return nil
	}

	// cp creates the target itself. Creating it first would make cp copy the
	// source *inside* the destination, one level too deep.
	if exists(to) {
		return fmt.Errorf("copy target already exists: %s", to)
	}
	parent := filepath.Dir(to)
	if !isDir(parent) {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return err
		}
	}

	if rc := b.Run.Run("cp", "-a", from, to); rc != 0 {
		return fmt.Errorf("could not copy %s to %s (cp exited %d)", from, to, rc)
	}
	return nil
}

// StageChain copies the whole chain somewhere scratch so prepare can run without
// touching the live backup.
func (b *Backup) StageChain(name string) (*Staged, error) {
	chain, err := b.ChainFor(name)
	if err != nil {
		return nil, err
	}

	var needed int64
	for _, entry := range chain {
		if bytes, ok := metaNumber(entry.Meta, "bytes"); ok {
			needed += bytes
		} else {
			needed += b.DirSize(entry.Dir)
		}
	}

	stageRoot, err := b.StageRoot()
	if err != nil {
		return nil, err
	}
	if free, ok := b.FreeBytes(stageRoot); ok && needed > free {
		return nil, fmt.Errorf("not enough space to stage %s: need %s, %s free in %s",
			name, HumanSize(needed), HumanSize(free), stageRoot)
	}

	stamp := time.Now().Format("20060102-150405")
	root := filepath.Join(stageRoot, name+"-"+stamp)
	if !isDir(root) {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return nil, err
		}
	}

	var staged []*Entry
	for _, entry := range chain {
		target := filepath.Join(root, entry.Name)
		bytes, _ := metaNumber(entry.Meta, "bytes")
		b.Log.Infof("staging %s (%s)", entry.Name, HumanSize(bytes))
		if err := b.CopyTree(entry.Dir, target); err != nil {
			return nil, err
		}
		copied := *entry
		copied.Dir = target
		staged = append(staged, &copied)
	}
	b.Log.Infof("staged copy ready in %s", root)
	return &Staged{Root: root, Chain: staged, Bytes: needed}, nil
}

// Validate prepares a staged copy and proves it applies cleanly.
func (b *Backup) Validate(name string) (int, error) {
	return b.WithLock("validate", func() (int, error) { return b.validate(name) })
}

func (b *Backup) validate(name string) (int, error) {
	if name == "" {
		latest := b.LatestEntry()
		if latest == nil {
			return 1, errors.New("no backups to validate")
		}
		name = latest.Name
	}

	b.Log.Infof("validating %s", name)
	if rc, err := b.Verify(name); err != nil || rc != 0 {
		return rc, err
	}

	staged, err := b.StageChain(name)
	if err != nil {
		return 1, err
	}

	base := staged.Chain[0]
	checkpoints := b.ReadCheckpoints(base.Dir)
	// A base that prepare already touched cannot be prepared again: xtrabackup
	// refuses it, and a chain that was prepared in place is exactly what the
	// operator wants to check after a prepare or a restore. Its marker and LSN
	// still prove the chain.
	if checkpointPrepared(checkpoints) {
		b.Log.Infof("%s is already prepared; the staged copy needs no prepare", base.Name)
	} else {
		if rc, err := b.PrepareDirs(base, staged.Chain); err != nil || rc != 0 {
			b.Log.Error("validation FAILED: the chain did not prepare")
			b.Log.Errorf("staged copy kept for inspection: %s", staged.Root)
			return 1, err
		}
		checkpoints = b.ReadCheckpoints(base.Dir)
	}

	if !checkpointPrepared(checkpoints) {
		b.Log.Error("validation FAILED: after prepare the base is not marked prepared")
		b.Log.Errorf("staged copy kept for inspection: %s", staged.Root)
		return 1, nil
	}

	// The prepared copy must end where the newest backup of the chain ends. A
	// chain that prepares but leaves an increment out passes every other check,
	// and the restore would find out with the live data already gone.
	tip := staged.Chain[len(staged.Chain)-1]
	wantLSN := tip.Checkpoints["to_lsn"]
	gotLSN := checkpoints["to_lsn"]
	if wantLSN != "" && gotLSN != "" && wantLSN != gotLSN {
		b.Log.Errorf("validation FAILED: the prepared copy ends at %s but %s should end at %s",
			gotLSN, tip.Name, wantLSN)
		b.Log.Errorf("staged copy kept for inspection: %s", staged.Root)
		return 1, nil
	}

	toLSN := checkpoints["to_lsn"]
	if toLSN == "" {
		toLSN = "?"
	}
	b.Log.Infof("validation PASSED: %d backup(s) prepared cleanly, to_lsn %s",
		len(staged.Chain), toLSN)
	b.Log.Info("this chain is restorable")
	// A chain that prepares but leaves the live datadir unmovable is only half
	// restorable, and finding that out during the restore is too late.
	b.CheckDatadirSwap("")

	if b.KeepStage || b.Run.DryRun {
		b.Log.Infof("staged copy kept in %s", staged.Root)
	} else {
		_ = os.RemoveAll(staged.Root)
		b.Log.Info("staged copy removed")
	}
	return 0, nil
}

// RestoreOptions are the choices the `restore` command and the API pass in.
type RestoreOptions struct {
	Backup  string
	Datadir string

	At    int64
	HasAt bool

	Verify bool

	Preserve *bool
	Restart  *bool
}

// Restore copies a prepared chain back into a datadir.
func (b *Backup) Restore(opts RestoreOptions) (int, error) {
	return b.WithLock("restore", func() (int, error) { return b.restore(opts) })
}

func (b *Backup) restore(opts RestoreOptions) (int, error) {
	b.ApplyPasswordEnv()

	name := opts.Backup

	// Restore point in time: pick the closest backup, ties go to the earlier one.
	if opts.HasAt {
		chosen, delta, ok := b.NearestTo(opts.At)
		if !ok || chosen == nil {
			return 1, fmt.Errorf("no backups to choose from")
		}
		b.Log.Infof("restore point %s -> nearest backup is %s (%s)",
			time.Unix(opts.At, 0).Format("2006-01-02 15:04:05"), chosen.Name, b.DescribeDelta(delta))
		name = chosen.Name
	}

	if name == "" {
		latest := b.LatestEntry()
		if latest == nil {
			return 1, fmt.Errorf("no backups to restore")
		}
		name = latest.Name
	}

	entry := b.Find(name)
	if entry == nil {
		return 1, fmt.Errorf("no backup named %s", name)
	}
	if !b.Restorable(entry) {
		status, _ := metaString(entry.Meta, "status")
		return 1, fmt.Errorf("%s did not finish (status %s), so it cannot be restored", name, status)
	}

	chain, err := b.ChainFor(name)
	if err != nil {
		return 1, err
	}
	base := chain[0]

	names := make([]string, len(chain))
	for i, item := range chain {
		names[i] = item.Name
	}
	b.Log.Infof("restore chain: %s", strings.Join(names, " -> "))
	wantLSN := chain[len(chain)-1].Checkpoints["to_lsn"]
	startLSN := base.Checkpoints["from_lsn"]
	if startLSN == "" {
		startLSN = "?"
	}
	targetLSN := wantLSN
	if targetLSN == "" {
		targetLSN = "?"
	}
	b.Log.Infof("chain start %s -> target LSN %s", startLSN, targetLSN)

	datadir := opts.Datadir
	if datadir == "" {
		datadir = b.Datadir()
	}
	if datadir == "" {
		return 1, fmt.Errorf("a target datadir is required (--datadir or datadir in the config)")
	}

	if targetErr := b.CheckRestoreTarget(datadir); targetErr != nil {
		return 1, targetErr
	}

	if healthErr := b.CheckNodeHealth("restore", datadir); healthErr != nil {
		return 1, healthErr
	}

	if !b.Force && !b.Run.DryRun && b.DirNotEmpty(datadir) > 0 {
		return 1, fmt.Errorf("restore would overwrite existing files in %s; pass --force to continue", datadir)
	}

	if opts.Verify {
		if rc, verifyErr := b.Verify(name); verifyErr != nil || rc != 0 {
			return rc, verifyErr
		}
	}

	// The files on disk must match the SHA-256 manifest the backup recorded
	// before any of them is used.
	if bad := b.ChecksumProblems(name); len(bad) > 0 {
		for _, problem := range bad {
			b.Log.Errorf("  - %s", problem)
		}
		b.Log.Error("the backup is damaged or was changed; nothing was restored")
		return 1, nil
	}

	checkpoints := b.ReadCheckpoints(base.Dir)
	alreadyPrepared := checkpointPrepared(checkpoints)

	var source string
	var staged *Staged

	if alreadyPrepared {
		source = base.Dir
		b.Log.Infof("%s is already prepared; restoring from the live copy", base.Name)
	} else {
		staged, err = b.StageChain(name)
		if err != nil {
			return 1, err
		}
		if rc, err := b.PrepareDirs(staged.Chain[0], staged.Chain); err != nil || rc != 0 {
			b.Log.Error("could not prepare the staged chain; nothing was restored")
			b.Log.Errorf("staged copy kept for inspection: %s", staged.Root)
			return 1, err
		}
		source = staged.Chain[0].Dir
	}

	// Prove the prepared base really ends where the requested backup ends, so an
	// out-of-order or unapplied increment cannot be restored silently.
	gotLSN := b.ReadCheckpoints(source)["to_lsn"]
	if wantLSN != "" && gotLSN != "" && wantLSN != gotLSN {
		b.Log.Errorf("LSN check failed: the prepared base ends at %s but %s should end at %s", gotLSN, name, wantLSN)
		b.Log.Error("nothing was restored")
		if staged != nil {
			b.Log.Errorf("staged copy kept for inspection: %s", staged.Root)
		}
		return 1, nil
	}
	if wantLSN != "" && gotLSN != "" {
		b.Log.Infof("LSN check passed: prepared data ends at %s", gotLSN)
	}

	preserve := b.Config.RestoreBackup()
	if opts.Preserve != nil {
		preserve = *opts.Preserve
	}
	kept := ""
	if preserve && !b.Run.DryRun {
		moved, err := b.PreserveDatadir(datadir)
		if err != nil {
			return 1, err
		}
		kept = moved
	}

	b.Log.Warnf("restoring %s into %s", base.Name, datadir)
	if !b.Run.DryRun && !isDir(datadir) {
		if err := os.MkdirAll(datadir, 0o755); err != nil {
			return 1, err
		}
	}
	rc := b.Run.Run(
		b.ToolForEntry(base),
		"--copy-back",
		"--target-dir="+source,
		"--datadir="+datadir,
	)

	if rc == 0 && !b.Run.DryRun {
		// The copy is only trusted when every file of the prepared backup is in
		// the datadir with the same SHA-256. A short or partial copy is a failed
		// restore, not a success.
		bad, checked, ok := b.VerifyCopy(source, datadir)
		if !ok {
			b.Log.Error("could not read the restored files to verify the copy")
			rc = 1
		} else if len(bad) > 0 {
			shown := bad
			if len(shown) > 5 {
				shown = shown[:5]
			}
			b.Log.Error("the copied datadir does not match the prepared backup")
			b.Log.Errorf("SHA-256 does not match for %d of %d file(s): %s", len(bad), checked, strings.Join(shown, ", "))
			rc = 1
		} else {
			b.Log.Infof("copy verified: %d file(s) match the prepared backup (SHA-256)", checked)
		}
	}

	if rc != 0 {
		b.Log.Errorf("copy-back failed (exit %d)", rc)
		if staged != nil {
			b.Log.Errorf("staged copy kept: %s", staged.Root)
		}
		if kept != "" {
			b.RollbackRestore(datadir, kept)
		}
		return 1, nil
	}

	b.Log.Infof("files copied to %s", datadir)
	if kept != "" {
		b.Log.Infof("previous datadir kept as %s", kept)
	}

	// The restored data replaces everything the chain was built from, so the
	// increments can never be applied again: the next backup must be a full one.
	if !b.Run.DryRun {
		if err := b.ChainState().RequireFull(fmt.Sprintf("restored %s at %s", name,
			time.Now().Format("2006-01-02 15:04:05"))); err != nil {
			b.Log.Warnf("could not mark that the next backup must be full: %v", err)
		}
		b.Log.Warn("the chain starts over after a restore: the next backup will be a full one")
	}

	owner := b.Config.DatadirOwner()
	if owner != "" && !b.Run.DryRun {
		chown := b.Run.Run("chown", "-R", owner, datadir)
		// The files are the service account's now. Handing them to another user
		// needs root, and the datadir is not always /var/lib/mysql, so the same
		// packaged helper does this change too.
		if chown != 0 && os.Geteuid() != 0 {
			if argv := b.DatadirChownCommand(datadir, owner); len(argv) > 0 {
				b.Log.Infof("the restored files belong to this account; handing them to %s with %s",
					owner, run.Display(argv))
				chown = b.Run.Run(argv...)
			}
		}
		if chown != 0 {
			b.Log.Errorf("could not give %s to %s (chown exited %d); fix it before MySQL starts", datadir, owner, chown)
			b.Log.Error("allow it with a sudoers rule, e.g. /etc/sudoers.d/xtrachain:")
			b.Log.Errorf("  xtrachain ALL=(root) NOPASSWD: %s *", b.DatadirHelper())
		}
	}

	// The data is back, so a staging copy that will not go away is a warning and
	// never a failed restore.
	if staged != nil && !b.KeepStage && !b.Run.DryRun {
		if err := os.RemoveAll(staged.Root); err != nil {
			b.Log.Warnf("the staged copy at %s could not be removed: %v", staged.Root, err)
		} else {
			b.Log.Info("staged copy removed")
		}
	}

	// Starting the database again is the last step of a restore: the datadir it
	// serves has just been replaced under it.
	restartCommand := b.Config.MysqlRestartCommand()
	restart := len(restartCommand) > 0
	if opts.Restart != nil {
		restart = *opts.Restart
	}

	switch {
	case !restart:
		b.Log.Info("MySQL was not restarted (restart turned off for this restore)")
		b.Log.Info("start it before writing new data")
	case len(restartCommand) == 0:
		b.Log.Warn("MySQL was not restarted: no mysql_restart_command configured")
		b.Log.Warn("set one in Config (e.g. /usr/bin/systemctl, restart, mysqld) and start it by hand now")
	default:
		b.Log.Infof("restarting MySQL: %s", run.Display(restartCommand))
		if rc := b.Run.Run(restartCommand...); rc != 0 {
			b.Log.Errorf("the data was restored, but MySQL could not be restarted (exit %d)", rc)
			b.Log.Errorf("the account running xtrachain is not allowed to run: %s", run.Display(restartCommand))
			b.Log.Error("grant it with a sudoers rule, e.g. /etc/sudoers.d/xtrachain:")
			b.Log.Errorf("  xtrachain ALL=(root) NOPASSWD: %s", run.Display(restartCommand))
			var plain []string
			for _, arg := range restartCommand {
				if arg != "-n" {
					plain = append(plain, arg)
				}
			}
			b.Log.Errorf("then start MySQL by hand: %s", run.Display(plain))
			return 1, nil
		}
		b.Log.Info("MySQL restarted")
	}

	return 0, nil
}

// ------------------------------------------------------------------- helpers --

// CheckRestoreTarget refuses a target outside the configured datadir and
// restore_roots, so a mistyped target cannot copy a backup over /etc.
func (b *Backup) CheckRestoreTarget(dir string) error {
	clean := filepath.Clean(dir)
	if clean == "" || !filepath.IsAbs(clean) {
		return fmt.Errorf("a restore target must be an absolute path, not '%s'", dir)
	}
	if parentPattern.MatchString(filepath.ToSlash(clean)) {
		return fmt.Errorf("a restore target must not contain '..': %s", dir)
	}

	datadir := b.Datadir()
	if datadir != "" && filepath.Clean(datadir) == clean {
		return nil
	}

	roots := b.Config.RestoreRoots()
	if len(roots) == 0 && datadir != "" {
		parent := filepath.Dir(datadir)
		if parent != "" && parent != datadir && parent != "/" {
			roots = []string{parent}
		}
	}
	for _, root := range roots {
		base := filepath.Clean(root)
		if base != "/" {
			base = strings.TrimRight(base, "/")
		}
		if base == "" {
			continue
		}
		if clean == base || strings.HasPrefix(clean, base+"/") {
			return nil
		}
	}

	explanation := ""
	if len(roots) > 0 {
		explanation = " and not under " + strings.Join(roots, ", ")
	}
	return fmt.Errorf("restoring into %s is refused: it is not the configured datadir%s; add it to restore_roots in the config if this is intended",
		dir, explanation)
}

// ApplyPasswordEnv hands xtrabackup the decrypted password through MYSQL_PWD.
func (b *Backup) ApplyPasswordEnv() {
	password, ok := b.Config.Password()
	if ok && password != "" {
		_ = os.Setenv("MYSQL_PWD", password)
	}
}

// DefaultsArgs are the connection arguments every invocation shares.
//
// xtrabackup requires --defaults-file to be the FIRST option on the command
// line, and the MySQL password must never appear in argv (ps would show it). So
// a short-lived 0600 option file is written, and CleanupDefaults removes it.
func (b *Backup) DefaultsArgs() ([]string, error) {
	if b.defaultsArgv != nil {
		return b.defaultsArgv, nil
	}

	cfg := b.Config
	real := cfg.DefaultsFile()
	password, hasPassword := cfg.Password()
	withPassword := hasPassword && password != ""

	var args []string
	if real != "" && isFile(real) && !withPassword {
		// The host's own option file already has what xtrabackup needs.
		args = append(args, "--defaults-file="+real)
	} else {
		include := ""
		if real != "" && isFile(real) {
			include = real
		}
		path, err := b.writeDefaults(include, password)
		if err != nil {
			return nil, err
		}
		args = append(args, "--defaults-file="+path)
	}

	if socket := b.Socket(); socket != "" {
		args = append(args, "--socket="+socket)
	}
	if user := cfg.User(); user != "" {
		args = append(args, "--user="+user)
	}
	b.defaultsArgv = args
	return args, nil
}

func (b *Backup) writeDefaults(include, password string) (string, error) {
	cfg := b.Config

	handle, err := os.CreateTemp("", "xtrachain-*.cnf")
	if err != nil {
		return "", err
	}
	path := handle.Name()

	var body strings.Builder
	if include != "" {
		fmt.Fprintf(&body, "!include %s\n\n", include)
	}
	body.WriteString("[mysqld]\n")
	if datadir := b.Datadir(); datadir != "" {
		fmt.Fprintf(&body, "datadir=%s\n", datadir)
	}
	if socket := b.Socket(); socket != "" {
		fmt.Fprintf(&body, "socket=%s\n", socket)
	}
	if password != "" {
		body.WriteString("\n[client]\n")
		if user := cfg.User(); user != "" {
			fmt.Fprintf(&body, "user=%s\n", user)
		}
		value := password
		if strings.ContainsAny(value, " \t\r\n\"'\\#;") {
			value = `"` + value + `"`
		}
		fmt.Fprintf(&body, "password=%s\n", value)
	}

	if _, err := handle.WriteString(body.String()); err != nil {
		handle.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := handle.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	_ = os.Chmod(path, 0o600)

	b.tempDefaults = path
	return path, nil
}

// CleanupDefaults drops the short-lived option file and the cached argv.
func (b *Backup) CleanupDefaults() {
	b.defaultsArgv = nil
	path := b.tempDefaults
	b.tempDefaults = ""
	if path != "" && isFile(path) {
		_ = os.Remove(path)
	}
}

// EntryTime is when a backup was taken: recorded epoch, else parsed from its name.
func (b *Backup) EntryTime(entry *Entry) (int64, bool) {
	if value, ok := metaNumber(entry.Meta, "finished_at"); ok {
		return value, true
	}
	if value, ok := metaNumber(entry.Meta, "started_at"); ok {
		return value, true
	}

	return parseStamp(entry.Name)
}

func parseStamp(name string) (int64, bool) {
	if len(name) < 15 {
		return 0, false
	}
	when, err := time.ParseInLocation("20060102-150405", name[:15], time.Local)
	if err != nil {
		return 0, false
	}
	return when.Unix(), true
}

// NearestTo is the backup closest to target. A tie goes to the EARLIER backup:
// never hand back a state from after the moment the user asked for if both are
// equally far.
func (b *Backup) NearestTo(target int64) (*Entry, int64, bool) {
	entries, err := b.Entries()
	if err != nil {
		return nil, 0, false
	}

	type candidate struct {
		when  int64
		entry *Entry
	}
	var candidates []candidate
	for _, entry := range entries {
		if !b.Restorable(entry) { // a failed run is not a restore point
			continue
		}
		when, ok := b.EntryTime(entry)
		if !ok {
			continue
		}
		candidates = append(candidates, candidate{when, entry})
	}
	if len(candidates) == 0 {
		return nil, 0, false
	}

	var earlier, later *candidate
	for i := range candidates {
		item := &candidates[i]
		if item.when <= target {
			if earlier == nil || item.when > earlier.when {
				earlier = item
			}
		} else if later == nil || item.when < later.when {
			later = item
		}
	}

	switch {
	case earlier == nil && later == nil:
		return nil, 0, false
	case earlier == nil:
		return later.entry, later.when - target, true
	case later == nil:
		return earlier.entry, earlier.when - target, true
	}

	gapBefore := target - earlier.when
	gapAfter := later.when - target
	if gapAfter < gapBefore {
		return later.entry, later.when - target, true
	}
	return earlier.entry, earlier.when - target, true
}

// DescribeDelta renders how far a backup is from the requested moment.
func (b *Backup) DescribeDelta(delta int64) string {
	if delta == 0 {
		return "exactly at that time"
	}
	absolute := delta
	if absolute < 0 {
		absolute = -absolute
	}
	when := "later"
	if delta < 0 {
		when = "earlier"
	}
	var text string
	switch {
	case absolute >= 3600:
		text = fmt.Sprintf("%.1f h", float64(absolute)/3600)
	case absolute >= 60:
		text = fmt.Sprintf("%d min", absolute/60)
	default:
		text = fmt.Sprintf("%d s", absolute)
	}
	return text + " " + when
}

// DatadirHelper is the packaged helper for the one step a restore cannot do itself.
func (b *Backup) DatadirHelper() string {
	if path := os.Getenv("XTRACHAIN_DATADIR_HELPER"); path != "" {
		return path
	}
	return "/usr/libexec/xtrachain-datadir"
}

// SudoPrefix is the sudo prefix, and empty under test, so nothing here needs
// root in a test.
func (b *Backup) SudoPrefix() []string {
	sudo, present := os.LookupEnv("XTRACHAIN_SUDO")
	if !present {
		sudo = "/usr/bin/sudo"
	}
	if sudo == "" {
		return nil
	}
	var parts []string
	for _, part := range strings.Fields(sudo) {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

// DatadirSwapCommand is the helper invocation that moves a datadir aside.
func (b *Backup) DatadirSwapCommand(dir string) []string {
	helper := b.DatadirHelper()
	if !executable(helper) {
		return nil
	}
	argv := []string{helper, "move-aside", dir}
	if sudo := b.SudoPrefix(); len(sudo) > 0 {
		return append(append(append([]string{}, sudo...), "-n"), argv...)
	}
	return argv
}

// DatadirChownCommand is the ownership change after a restore, through the same
// helper: the datadir and the owner both come from the config.
func (b *Backup) DatadirChownCommand(dir, owner string) []string {
	helper := b.DatadirHelper()
	if !executable(helper) {
		return nil
	}
	argv := []string{helper, "chown", dir, owner}
	if sudo := b.SudoPrefix(); len(sudo) > 0 {
		return append(append(append([]string{}, sudo...), "-n"), argv...)
	}
	return argv
}

// CheckDatadirSwap reports whether a restore could actually replace dir here:
// either this account owns the directory above it, or it may run the helper.
func (b *Backup) CheckDatadirSwap(datadir string) bool {
	if datadir == "" {
		datadir = b.Datadir()
	}
	if datadir == "" {
		return true
	}

	// Two privileged steps: the swap, and the ownership change afterwards. Both
	// are checked, because a restore that fails at the second one has already
	// replaced the datadir.
	ok := b.checkDatadirOwner(datadir)

	parent := filepath.Dir(datadir)
	if writable(parent) || os.Geteuid() == 0 {
		b.Log.Infof("restore check: %s can be replaced by this account", datadir)
		return ok
	}

	helper := b.DatadirHelper()
	if !executable(helper) {
		b.Log.Warnf("restore check: %s cannot be moved aside later: %s is missing", datadir, helper)
		b.Log.Warn("reinstall the package, or set XTRACHAIN_DATADIR_HELPER to a helper that can do it")
		return false
	}

	sudo := b.SudoPrefix()
	if len(sudo) == 0 {
		b.Log.Infof("restore check: %s will move %s aside", helper, datadir)
		return ok
	}

	argv := append(append(append([]string{}, sudo...), "-n", "-l", helper, "move-aside"), datadir)
	if _, rc := b.Run.Capture(argv...); rc == 0 {
		b.Log.Infof("restore check: %s is allowed to move %s aside", helper, datadir)
		return ok
	}

	b.Log.Warnf("restore check: this account may not run %s, so a restore would fail at the swap",
		run.Display([]string{helper, "move-aside", datadir}))
	b.Log.Warn("allow it in /etc/sudoers.d/xtrachain, e.g.")
	b.Log.Warnf("  xtrachain ALL=(root) NOPASSWD: %s *", helper)
	return false
}

func (b *Backup) checkDatadirOwner(datadir string) bool {
	owner := b.Config.DatadirOwner()
	if owner == "" {
		return true
	}
	if os.Geteuid() == 0 {
		return true
	}

	helper := b.DatadirHelper()
	if !executable(helper) {
		b.Log.Warnf("restore check: %s could not be given to %s later: %s is missing", datadir, owner, helper)
		return false
	}

	sudo := b.SudoPrefix()
	if len(sudo) == 0 {
		b.Log.Infof("restore check: %s will give %s to %s", helper, datadir, owner)
		return true
	}

	argv := append(append(append([]string{}, sudo...), "-n", "-l", helper, "chown", datadir), owner)
	if _, rc := b.Run.Capture(argv...); rc == 0 {
		b.Log.Infof("restore check: %s is allowed to give %s to %s", helper, datadir, owner)
		return true
	}

	b.Log.Warnf("restore check: this account may not run %s, so the restored files would stay owned by this account",
		run.Display([]string{helper, "chown", datadir, owner}))
	b.Log.Warn("allow it in /etc/sudoers.d/xtrachain, e.g.")
	b.Log.Warnf("  xtrachain ALL=(root) NOPASSWD: %s *", helper)
	return false
}

// PreserveDatadir moves the datadir a restore is about to overwrite out of the way.
func (b *Backup) PreserveDatadir(datadir string) (string, error) {
	if b.DirNotEmpty(datadir) == 0 {
		return "", nil
	}

	stamp := time.Now().Format("20060102-150405")
	target := datadir + ".pre-restore-" + stamp
	for n := 1; exists(target); n++ {
		target = fmt.Sprintf("%s.pre-restore-%s-%d", datadir, stamp, n)
	}

	moved := ""
	if err := os.Rename(datadir, target); err == nil {
		moved = target
	} else {
		why := err
		// The directory above the datadir belongs to root, so this account cannot
		// rename it. The packaged helper does exactly that one step.
		argv := b.DatadirSwapCommand(datadir)
		if len(argv) > 0 && !b.Run.DryRun {
			b.Log.Infof("the datadir is not ours to move; running %s", run.Display(argv))
			lines, rc := b.Run.Capture(argv...)
			if rc == 0 {
				for i := len(lines) - 1; i >= 0; i-- {
					if lines[i] != "" && isDir(lines[i]) {
						moved = lines[i]
						break
					}
				}
			}
			if moved == "" {
				b.Log.Errorf("%s exited %d", run.Display(argv), rc)
			}
		}
		if moved == "" {
			return "", fmt.Errorf("could not move %s aside to %s: %v\n"+
				"the account running xtrachain cannot rename it, and %s is missing or not allowed (see /etc/sudoers.d/xtrachain).\n"+
				"move it yourself (mv '%s' '%s') and restore again",
				datadir, target, why, b.DatadirHelper(), datadir, target)
		}
	}

	b.Log.Infof("keeping the current datadir as %s", moved)
	if !isDir(datadir) {
		if err := os.MkdirAll(datadir, 0o755); err != nil {
			return moved, err
		}
	}
	return moved, nil
}

// DirNotEmpty counts the entries in a directory (0 when it does not exist).
func (b *Backup) DirNotEmpty(dir string) int {
	if !isDir(dir) {
		return 0
	}
	items, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	return len(items)
}

// CheckDatadirRead fails before a backup when the account that runs
// xtrabackup cannot search the MySQL datadir. A wrong group or an ACL that
// allows read but not search makes InnoDB fail on the first tablespace; this
// names the path instead of leaving a partial backup.
func CheckDatadirRead(datadir, account string) error {
	if datadir == "" || os.Geteuid() == 0 || !isDir(datadir) {
		return nil
	}
	deny := func(path string, err error) error {
		return fmt.Errorf("the account %s cannot read %s: %v\n"+
			"the backup runs as %s; add it to the mysql group (SupplementaryGroups=mysql) "+
			"and remove any ACL that blocks search, then retry", account, path, err, account)
	}
	return filepath.WalkDir(datadir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return deny(path, err)
		}
		// Reading a directory with mode 0400 works, but searching it does not.
		// WalkDir only stats the directory itself, so ask for a path inside it
		// to catch a datadir without search permission before the backup starts.
		if d.IsDir() {
			if _, statErr := os.Stat(path + string(filepath.Separator) + "."); statErr != nil {
				return deny(path, statErr)
			}
		}
		return nil
	})
}

// TuningArgs are the compression and encryption flags for a backup run.
//
// mariadb-backup only has the old QuickLZ compressor (--compress=quicklz, .qp
// files, unpacked with qpress) and has no backup encryption options. So a
// MariaDB backup maps zstd/lz4 to QuickLZ, and xtrachain encrypts the files
// itself afterwards.
func (b *Backup) TuningArgs(bin string) ([]string, error) {
	cfg := b.Config
	if err := CheckDatadirRead(b.Datadir(), accountName()); err != nil {
		return nil, err
	}
	args := append([]string{}, cfg.ExtraArgs()...)
	maria := isMariaDBBin(bin)

	if parallel, ok := cfg.Parallel(); ok && parallel != 0 {
		args = append(args, fmt.Sprintf("--parallel=%d", parallel))
	}
	if compress := cfg.Compress(); compress != "" && compress != "none" {
		if maria {
			args = append(args, "--compress=quicklz")
		} else {
			args = append(args, "--compress="+compress)
			if parallel, ok := cfg.Parallel(); ok && parallel != 0 {
				args = append(args, fmt.Sprintf("--compress-threads=%d", parallel))
			}
		}
	}
	if cfg.Encrypt() != "none" {
		// StoreEncryptKey creates and validates the key file, then keeps a copy
		// under its id, so a later rotation cannot make this backup unreadable.
		id, err := cfg.StoreEncryptKey()
		if err != nil {
			return nil, err
		}
		b.encryptKeyID = id
		if !maria {
			args = append(args, "--encrypt="+cfg.Encrypt())
			args = append(args, "--encrypt-key-file="+cfg.EncryptKeyFile())
		}
	}
	return args, nil
}

// EntryEncrypt is what an entry was written with. An entry from before these
// fields existed is unencrypted.
func (b *Backup) EntryEncrypt(entry *Entry) string {
	if algorithm, ok := metaString(entry.Meta, "encrypt"); ok && algorithm != "" {
		return algorithm
	}
	return "none"
}

// EntryEncryptKeyFile is the key file an entry was written with. The stored
// key named by the entry wins: the key file itself may have been rotated.
func (b *Backup) EntryEncryptKeyFile(entry *Entry) string {
	if id, ok := metaString(entry.Meta, "encrypt_key_id"); ok && id != "" {
		if file := b.Config.StoredEncryptKey(id); file != "" {
			return file
		}
	}
	if file, ok := metaString(entry.Meta, "encrypt_key_file"); ok && file != "" {
		return file
	}
	return b.Config.EncryptKeyFile()
}

// EntryCompress is the compressor an entry was written with; an old entry falls
// back to the config, which is how 0.2.3 unpacked them.
func (b *Backup) EntryCompress(entry *Entry) string {
	if value, ok := metaString(entry.Meta, "compress"); ok && value != "" {
		return value
	}
	return b.Config.Compress()
}

// DecryptEntry undoes the backup-level encryption of one directory, with the key
// it was made with.
func (b *Backup) DecryptEntry(entry *Entry) (int, error) {
	algorithm := b.EntryEncrypt(entry)
	if algorithm == "none" {
		return 0, nil
	}

	keyFile := b.EntryEncryptKeyFile(entry)
	if !isFile(keyFile) || !readable(keyFile) {
		return 1, fmt.Errorf("%s is encrypted (%s), but its key file %s is not readable by this account",
			entry.Name, algorithm, keyFile)
	}

	b.Log.Infof("decrypting %s (%s)", entry.Name, algorithm)
	bin := b.ToolForEntry(entry)
	if isMariaDBBin(bin) {
		if err := decryptBackupFiles(entry.Dir, algorithm, keyFile); err != nil {
			return 1, err
		}
		return 0, nil
	}
	defaults, err := b.DefaultsArgs()
	if err != nil {
		return 1, err
	}
	argv := append([]string{bin}, defaults...)
	argv = append(argv,
		"--decrypt="+algorithm,
		"--encrypt-key-file="+keyFile,
		"--remove-original",
		"--target-dir="+entry.Dir,
	)
	return b.Run.Run(argv...), nil
}

// DecompressEntry unpacks a compressed directory.
func (b *Backup) DecompressEntry(entry *Entry) (int, error) {
	compress := b.EntryCompress(entry)
	if compress == "" || compress == "none" {
		return 0, nil
	}

	b.Log.Infof("decompressing %s (%s)", entry.Name, compress)
	defaults, err := b.DefaultsArgs()
	if err != nil {
		return 1, err
	}
	argv := append([]string{b.ToolForEntry(entry)}, defaults...)
	argv = append(argv,
		"--decompress", "--remove-original",
		"--target-dir="+entry.Dir,
	)
	return b.Run.Run(argv...), nil
}

// DatadirAccessAdvice names the two halves that are usually missing on a
// staging host, instead of a raw "Permission denied" halfway through a backup.
func (b *Backup) DatadirAccessAdvice(datadir string) string {
	if datadir == "" {
		datadir = b.Datadir()
	}
	if datadir == "" {
		datadir = "/var/lib/mysql"
	}
	return fmt.Sprintf("the datadir %s is not readable by this account, so a backup cannot run;\n"+
		"the service account must be in the datadir's group, and the group must be able\n"+
		"to enter the directory:\n"+
		"  usermod -aG mysql xtrachain\n"+
		"  chown -R mysql:mysql '%s'\n"+
		"  chmod 750 '%s'\n"+
		"  systemctl restart xtrachain     # a new group is only seen by a new process\n",
		datadir, datadir, datadir)
}

// CheckDatadirAccess proves xtrabackup could read the datadir before it runs.
func (b *Backup) CheckDatadirAccess() error {
	if b.Run.DryRun {
		return nil
	}

	datadir := b.Datadir()
	if datadir == "" {
		return nil
	}

	if !isDir(datadir) {
		return fmt.Errorf("the configured datadir %s does not exist; point datadir at the MySQL data directory", datadir)
	}

	info, err := os.Stat(datadir)
	if err == nil && info.Mode().Perm()&0o444 != 0 && info.Mode().Perm()&0o111 != 0 {
		return nil
	}
	return errors.New(b.DatadirAccessAdvice(datadir))
}

// ----------------------------------------------------------------- internals --

// decodeObject reads a JSON object from disk.
func decodeObject(raw []byte) (map[string]any, error) {
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// marshalPretty is the metadata format both versions write.
func marshalPretty(data map[string]any) ([]byte, error) {
	body, err := json.MarshalIndent(data, "", "   ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func optional(checkpoints map[string]string, key string) any {
	if value, ok := checkpoints[key]; ok && value != "" {
		return value
	}
	return nil
}

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func metaString(meta map[string]any, key string) (string, bool) {
	if meta == nil {
		return "", false
	}
	value, ok := meta[key].(string)
	return value, ok
}

func metaNumber(meta map[string]any, key string) (int64, bool) {
	if meta == nil {
		return 0, false
	}
	switch value := meta[key].(type) {
	case float64:
		return int64(value), true
	case int64:
		return value, true
	case int:
		return int64(value), true
	}
	return 0, false
}

func accountName() string {
	current, err := user.Current()
	if err == nil && current.Username != "" {
		return current.Username
	}
	return fmt.Sprintf("uid %d", os.Getuid())
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func readable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().Perm()&0o444 != 0
}

// writable proves the directory accepts a file, which is what a backup needs.
func writable(dir string) bool {
	probe, err := os.CreateTemp(dir, ".xtrachain-probe-")
	if err != nil {
		return false
	}
	name := probe.Name()
	probe.Close()
	_ = os.Remove(name)
	return true
}
