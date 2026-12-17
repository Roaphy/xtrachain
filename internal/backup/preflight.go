package backup

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

const (
	// minRedoLogCapacityBytes is the capacity below which a busy server can
	// overwrite its redo log while xtrabackup is still reading it.
	minRedoLogCapacityBytes = int64(1) << 30 // 1 GiB
	// minRedoLogWriteSeconds is the minimum estimated time the redo log can
	// hold the server's average redo write rate.
	minRedoLogWriteSeconds = 60.0
)

// numCPU is a variable so tests can control the CPU count they see.
var numCPU = runtime.NumCPU

// CheckParallelLimit refuses a parallel value higher than the CPU count.
func CheckParallelLimit(parallel int64, cpus int) error {
	if cpus < 1 {
		cpus = 1
	}
	if parallel > int64(cpus) {
		return fmt.Errorf("parallel=%d is greater than this host's CPU count (%d); lower parallel to %d or less in the config",
			parallel, cpus, cpus)
	}
	return nil
}

// ParallelWarning returns a warning when the copy and compression threads
// together use more threads than this host has CPUs. An empty string means no
// warning. XtraBackup runs --compress-threads equal to parallel (xtrachain
// sets it in TuningArgs), while mariadb-backup keeps its default of one
// compression thread because xtrachain does not pass --compress-threads.
func ParallelWarning(parallel int64, compress string, cpus int, bin string) string {
	if parallel <= 0 {
		return ""
	}
	if cpus < 1 {
		cpus = 1
	}
	compress = strings.ToLower(strings.TrimSpace(compress))
	if compress == "" || compress == "none" {
		return ""
	}

	maria := isMariaDBBin(bin)
	compressThreads := parallel
	if maria {
		compressThreads = 1
	}
	total := parallel + compressThreads
	if total <= int64(cpus) {
		return ""
	}
	if maria {
		return fmt.Sprintf("parallel=%d with compression runs %d copy threads and 1 compression thread (%d total) on %d CPU(s); mariadb-backup keeps its default --compress-threads=1; this can starve the redo log reader and fail the backup; lower parallel or turn compression off",
			parallel, parallel, total, cpus)
	}
	return fmt.Sprintf("parallel=%d with compression runs %d copy threads and %d compression threads (%d total) on %d CPU(s); xtrachain passes --compress-threads=%d; this can starve the redo log reader and fail the backup; lower parallel (this also lowers --compress-threads), use a lighter compression algorithm, or turn compression off",
		parallel, parallel, compressThreads, total, cpus, compressThreads)
}

// Preflight checks the backup tuning against this host before the backup tool
// runs. A returned error refuses the backup. Lower-severity conditions are
// warnings in the job log.
func (b *Backup) Preflight() error {
	if err := b.checkParallel(); err != nil {
		return err
	}
	b.checkRedoLog()
	return nil
}

func (b *Backup) checkParallel() error {
	parallel, ok := b.Config.Parallel()
	if !ok || parallel <= 0 {
		return nil
	}

	cpus := numCPU()
	if err := CheckParallelLimit(parallel, cpus); err != nil {
		return err
	}
	if cpus < 1 {
		cpus = 1
	}

	if warning := ParallelWarning(parallel, b.Config.Compress(), cpus, b.ToolBin()); warning != "" {
		b.Log.Warn(warning)
	}
	return nil
}

func (b *Backup) checkRedoLog() {
	values := b.mysqlVariables()
	facts := redoLogFactsFrom(values)
	if facts.Capacity <= 0 {
		return
	}

	written, _ := intSetting(values, "innodb_os_log_written")
	uptime, _ := intSetting(values, "uptime")
	b.Log.Debugf("redo log check: version=%q capacity=%d variable=%q written=%d uptime=%d",
		values["version"], facts.Capacity, facts.Variable, written, uptime)
	for _, warning := range redoLogWarnings(facts, written, uptime) {
		b.Log.Warn(warning)
	}
}

// redoLogFacts describes the redo log capacity and the variable that controls
// it. MySQL 8.0.30+ and Percona Server use innodb_redo_log_capacity. MariaDB
// and older MySQL use innodb_log_file_size, multiplied by
// innodb_log_files_in_group only when the server still has a log group.
type redoLogFacts struct {
	Capacity int64
	Variable string
	Advice   string
}

func redoLogFactsFrom(values map[string]string) redoLogFacts {
	if capacity, ok := intSetting(values, "innodb_redo_log_capacity"); ok && capacity > 0 {
		return redoLogFacts{
			Capacity: capacity,
			Variable: "innodb_redo_log_capacity",
			Advice:   "increase innodb_redo_log_capacity (for example to 2G) or keep parallel low",
		}
	}

	size, ok := intSetting(values, "innodb_log_file_size")
	if !ok || size <= 0 {
		return redoLogFacts{}
	}

	files, filesOK := intSetting(values, "innodb_log_files_in_group")
	if filesOK && files > 1 && !mariadbSingleRedoLog(values["version"]) {
		return redoLogFacts{
			Capacity: size * files,
			Variable: "innodb_log_file_size × innodb_log_files_in_group",
			Advice:   "increase innodb_log_file_size or innodb_log_files_in_group (for example to 2G total) or keep parallel low",
		}
	}

	return redoLogFacts{
		Capacity: size,
		Variable: "innodb_log_file_size",
		Advice:   "increase innodb_log_file_size (for example to 2G) or keep parallel low",
	}
}

// mariadbSingleRedoLog reports whether version is MariaDB 10.5 or newer. That
// release keeps one redo log file and deprecates or removes
// innodb_log_files_in_group, so the file size alone is the capacity.
func mariadbSingleRedoLog(version string) bool {
	lower := strings.ToLower(strings.TrimSpace(version))
	index := strings.Index(lower, "mariadb")
	if index < 0 {
		return false
	}

	tokens := strings.FieldsFunc(lower[:index], func(r rune) bool {
		return !(r >= '0' && r <= '9' || r == '.')
	})
	for i := len(tokens) - 1; i >= 0; i-- {
		if !strings.Contains(tokens[i], ".") {
			continue
		}
		parts := strings.Split(tokens[i], ".")
		major, _ := strconv.Atoi(parts[0])
		minor := 0
		if len(parts) > 1 {
			minor, _ = strconv.Atoi(parts[1])
		}
		return major > 10 || (major == 10 && minor >= 5)
	}
	return false
}

// redoLogWarnings returns the warnings for a redo log capacity, the bytes
// written since server start, and the server uptime in seconds.
func redoLogWarnings(facts redoLogFacts, written, uptime int64) []string {
	if facts.Capacity <= 0 {
		return nil
	}

	advice := facts.Advice
	if advice == "" {
		advice = "increase the redo log capacity or keep parallel low"
	}
	detail := fmt.Sprintf("redo log capacity is %s (%s)", HumanSize(facts.Capacity), facts.Variable)
	if facts.Variable == "innodb_redo_log_capacity" {
		detail = fmt.Sprintf("innodb_redo_log_capacity is %s", HumanSize(facts.Capacity))
	}

	var warnings []string
	if facts.Capacity < minRedoLogCapacityBytes {
		warnings = append(warnings, fmt.Sprintf(
			"%s, below 1 GiB; a busy server can overwrite the redo log during a backup and fail it; %s",
			detail, advice))
	}

	if written > 0 && uptime > 0 {
		rate := float64(written) / float64(uptime)
		if rate > 0 {
			seconds := float64(facts.Capacity) / rate
			if seconds < minRedoLogWriteSeconds {
				rateBytes := int64(rate + 0.5)
				if rateBytes < 1 {
					rateBytes = 1
				}
				warnings = append(warnings, fmt.Sprintf(
					"estimated redo log write time is %.0f seconds (%s capacity at %s/s average since server start), below 60 seconds; a busy server can overwrite the redo log during a backup and fail it; %s",
					seconds, HumanSize(facts.Capacity), HumanSize(rateBytes), advice))
			}
		}
	}
	return warnings
}

// mysqlVariables reads the redo log settings and status through the MySQL or
// MariaDB client. A missing client or a failed query skips the check; it never
// blocks a backup.
func (b *Backup) mysqlVariables() map[string]string {
	client := ""
	for _, name := range []string{"mysql", "mariadb"} {
		if _, err := exec.LookPath(name); err == nil {
			client = name
			break
		}
	}
	if client == "" {
		b.Log.Debug("redo log check skipped: mysql or mariadb client not found in PATH")
		return nil
	}

	cfg := b.Config
	b.ApplyPasswordEnv()

	args := []string{}
	if file := cfg.DefaultsFile(); file != "" && isFile(file) {
		args = append(args, "--defaults-file="+file)
	}
	if socket := b.Socket(); socket != "" {
		args = append(args, "--socket="+socket)
	}
	if user := cfg.User(); user != "" {
		args = append(args, "--user="+user)
	}
	args = append(args, "--batch", "--skip-column-names", "--connect-timeout=5")

	values := map[string]string{}
	queries := []string{
		"SHOW GLOBAL VARIABLES WHERE Variable_name IN ('version','innodb_redo_log_capacity','innodb_log_file_size','innodb_log_files_in_group')",
		"SHOW GLOBAL STATUS WHERE Variable_name IN ('Innodb_os_log_written','Uptime')",
	}
	for _, query := range queries {
		cmd := exec.Command(client, append(append([]string{}, args...), "-e", query)...)
		cmd.Env = os.Environ()
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		if err != nil {
			detail := strings.TrimSpace(stderr.String())
			if len(detail) > 200 {
				detail = detail[:200]
			}
			if detail != "" {
				b.Log.Debugf("redo log check skipped: query failed: %v (%s)", err, detail)
			} else {
				b.Log.Debugf("redo log check skipped: query failed: %v", err)
			}
			continue
		}
		for _, line := range strings.Split(string(output), "\n") {
			fields := strings.SplitN(strings.TrimRight(line, "\r"), "\t", 2)
			if len(fields) != 2 {
				continue
			}
			name := strings.ToLower(strings.TrimSpace(fields[0]))
			values[name] = strings.TrimSpace(fields[1])
		}
	}
	return values
}

func intSetting(values map[string]string, key string) (int64, bool) {
	raw, ok := values[strings.ToLower(key)]
	if !ok {
		return 0, false
	}
	number, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, false
	}
	return number, true
}
