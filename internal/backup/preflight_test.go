package backup

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Roaphy/xtrachain/internal/log"
	"github.com/Roaphy/xtrachain/internal/run"
	"github.com/Roaphy/xtrachain/internal/testutil"
)

func preflightBackup(t *testing.T, overrides map[string]any) (*Backup, *bytes.Buffer) {
	t.Helper()

	// No client in PATH: these tests check the CPU and pure redo log rules,
	// not a live database.
	t.Setenv("PATH", "")

	cfg := testutil.NewConfig(t, testutil.Workspace(t), overrides)
	var out bytes.Buffer
	logger := log.New(cfg.LogFile(), false)
	logger.SetOutput(&out, &out)
	t.Cleanup(logger.Close)
	return New(cfg, logger, run.New(logger, true)), &out
}

func setTestCPUs(t *testing.T, cpus int) {
	t.Helper()
	old := numCPU
	numCPU = func() int { return cpus }
	t.Cleanup(func() { numCPU = old })
}

func TestPreflightRefusesParallelAboveCPU(t *testing.T) {
	setTestCPUs(t, 4)

	worker, out := preflightBackup(t, map[string]any{"parallel": 5, "compress": "none"})
	err := worker.Preflight()
	if err == nil {
		t.Fatal("parallel=5 on 4 CPUs should be refused")
	}
	if !strings.Contains(err.Error(), "CPU count (4)") {
		t.Fatalf("error = %v, want the CPU count", err)
	}
	if strings.Contains(out.String(), "threads") {
		t.Errorf("a refused setting should not also warn: %s", out.String())
	}

	worker, _ = preflightBackup(t, map[string]any{"parallel": 4, "compress": "none"})
	if err := worker.Preflight(); err != nil {
		t.Fatalf("parallel=4 on 4 CPUs should be allowed: %v", err)
	}
}

func TestParallelWarning(t *testing.T) {
	if got := ParallelWarning(2, "zstd", 2, "/usr/bin/xtrabackup"); !strings.Contains(got, "4 total") || !strings.Contains(got, "--compress-threads=2") {
		t.Errorf("ParallelWarning(2, zstd, 2, xtrabackup) = %q, want a 4-thread warning", got)
	}
	if got := ParallelWarning(2, "none", 2, "/usr/bin/xtrabackup"); got != "" {
		t.Errorf("ParallelWarning with compression off = %q, want no warning", got)
	}
	if got := ParallelWarning(2, "zstd", 4, "/usr/bin/xtrabackup"); got != "" {
		t.Errorf("ParallelWarning(2, zstd, 4, xtrabackup) = %q, want no warning", got)
	}
	if got := ParallelWarning(2, "zstd", 2, "/usr/bin/mariadb-backup"); !strings.Contains(got, "3 total") || !strings.Contains(got, "1 compression thread") {
		t.Errorf("ParallelWarning(2, zstd, 2, mariadb) = %q, want a 3-thread warning", got)
	}
	if got := ParallelWarning(2, "zstd", 4, "/usr/bin/mariadb-backup"); got != "" {
		t.Errorf("ParallelWarning(2, zstd, 4, mariadb) = %q, want no warning", got)
	}
}

func TestPreflightWarnsCompressionThreadsOverCPU(t *testing.T) {
	setTestCPUs(t, 4)

	worker, out := preflightBackup(t, map[string]any{"parallel": 4, "compress": "zstd"})
	if err := worker.Preflight(); err != nil {
		t.Fatalf("parallel=4 on 4 CPUs should be allowed: %v", err)
	}
	if msg := out.String(); !strings.Contains(msg, "8 total") || !strings.Contains(msg, "--compress-threads=4") {
		t.Errorf("log = %q, want a warning about 8 total threads", msg)
	}

	worker, out = preflightBackup(t, map[string]any{"parallel": 2, "compress": "zstd"})
	if err := worker.Preflight(); err != nil {
		t.Fatalf("parallel=2 on 4 CPUs should be allowed: %v", err)
	}
	if strings.Contains(out.String(), "total") {
		t.Errorf("parallel=2 on 4 CPUs should not warn: %s", out.String())
	}

	worker, out = preflightBackup(t, map[string]any{
		"parallel": 4, "compress": "zstd", "xtrabackup_bin": "/usr/bin/mariadb-backup",
	})
	if err := worker.Preflight(); err != nil {
		t.Fatalf("parallel=4 on 4 CPUs with MariaDB should be allowed: %v", err)
	}
	if msg := out.String(); !strings.Contains(msg, "5 total") || !strings.Contains(msg, "1 compression thread") {
		t.Errorf("log = %q, want a warning about 5 total threads for MariaDB", msg)
	}
}

func TestRedoLogWarnings(t *testing.T) {
	const gib = int64(1) << 30
	mysql := redoLogFacts{Variable: "innodb_redo_log_capacity", Advice: "increase innodb_redo_log_capacity"}
	mariadb := redoLogFacts{Variable: "innodb_log_file_size", Advice: "increase innodb_log_file_size"}

	tests := []struct {
		name    string
		facts   redoLogFacts
		written int64
		uptime  int64
		count   int
		want    []string
		notWant []string
	}{
		{
			name:  "MySQL capacity below 1 GiB",
			facts: withCapacity(mysql, 100<<20),
			count: 1,
			want:  []string{"innodb_redo_log_capacity is", "below 1 GiB"},
		},
		{
			name:    "MariaDB capacity below 1 GiB names the MariaDB variable",
			facts:   withCapacity(mariadb, 100<<20),
			count:   1,
			want:    []string{"redo log capacity is", "innodb_log_file_size", "below 1 GiB"},
			notWant: []string{"innodb_redo_log_capacity"},
		},
		{
			name:    "write time below 60 seconds",
			facts:   withCapacity(mysql, 2*gib),
			written: 8 * gib,
			uptime:  100,
			count:   1,
			want:    []string{"estimated redo log write time"},
		},
		{
			name:    "healthy",
			facts:   withCapacity(mysql, 2*gib),
			written: 1 * gib,
			uptime:  100,
		},
		{
			name:    "both",
			facts:   withCapacity(mariadb, 100<<20),
			written: 4 * gib,
			uptime:  100,
			count:   2,
			want:    []string{"below 1 GiB", "estimated redo log write time"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			warnings := redoLogWarnings(tc.facts, tc.written, tc.uptime)
			if len(warnings) != tc.count {
				t.Fatalf("warnings = %v, want %d", warnings, tc.count)
			}
			joined := strings.Join(warnings, "\n")
			for _, part := range tc.want {
				if !strings.Contains(joined, part) {
					t.Errorf("warnings = %q, want %q", joined, part)
				}
			}
			for _, part := range tc.notWant {
				if strings.Contains(joined, part) {
					t.Errorf("warnings = %q, must not name %q", joined, part)
				}
			}
		})
	}
}

func withCapacity(facts redoLogFacts, capacity int64) redoLogFacts {
	facts.Capacity = capacity
	return facts
}

func TestRedoLogFacts(t *testing.T) {
	cases := []struct {
		name     string
		values   map[string]string
		want     int64
		variable string
	}{
		{
			name: "MySQL redo capacity variable",
			values: map[string]string{
				"version":                   "8.4.3",
				"innodb_redo_log_capacity":  "1073741824",
				"innodb_log_file_size":      "50331648",
				"innodb_log_files_in_group": "2",
			},
			want:     1073741824,
			variable: "innodb_redo_log_capacity",
		},
		{
			name: "MariaDB 11 uses file size alone",
			values: map[string]string{
				"version":              "11.4.5-MariaDB",
				"innodb_log_file_size": "100663296",
			},
			want:     100663296,
			variable: "innodb_log_file_size",
		},
		{
			name: "MariaDB 11 ignores innodb_log_files_in_group",
			values: map[string]string{
				"version":                   "11.4.5-MariaDB",
				"innodb_log_file_size":      "100663296",
				"innodb_log_files_in_group": "2",
			},
			want:     100663296,
			variable: "innodb_log_file_size",
		},
		{
			name: "MariaDB 10.4 uses the log group",
			values: map[string]string{
				"version":                   "10.4.34-MariaDB",
				"innodb_log_file_size":      "50331648",
				"innodb_log_files_in_group": "2",
			},
			want:     100663296,
			variable: "innodb_log_file_size × innodb_log_files_in_group",
		},
		{
			name: "MariaDB with a version prefix",
			values: map[string]string{
				"version":                   "5.5.5-10.11.6-MariaDB",
				"innodb_log_file_size":      "50331648",
				"innodb_log_files_in_group": "2",
			},
			want:     50331648,
			variable: "innodb_log_file_size",
		},
		{
			name: "MySQL 8.0 before 8.0.30 uses the log group",
			values: map[string]string{
				"version":                   "8.0.29",
				"innodb_log_file_size":      "50331648",
				"innodb_log_files_in_group": "2",
			},
			want:     100663296,
			variable: "innodb_log_file_size × innodb_log_files_in_group",
		},
		{
			name: "no redo variables",
			values: map[string]string{
				"version": "8.4.3",
			},
			want:     0,
			variable: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts := redoLogFactsFrom(tc.values)
			if facts.Capacity != tc.want || facts.Variable != tc.variable {
				t.Fatalf("facts = %+v, want capacity %d variable %q", facts, tc.want, tc.variable)
			}
		})
	}
}
