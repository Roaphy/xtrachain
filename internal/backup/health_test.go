package backup

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Roaphy/xtrachain/internal/log"
	"github.com/Roaphy/xtrachain/internal/run"
	"github.com/Roaphy/xtrachain/internal/testutil"
)

// fakeMysql answers the health queries from environment variables, so the
// probe and the gate run without a database server.
const fakeMysql = `#!/bin/sh
case "$*" in
  *"SELECT VERSION()"*)
    if [ -n "${FAKE_MYSQL_OFFLINE:-}" ]; then
      echo "ERROR 2002 (HY000): Can't connect to local server" >&2
      exit 1
    fi
    echo "8.4.3"
    exit 0
    ;;
  *"SHOW REPLICA STATUS"*|*"SHOW SLAVE STATUS"*)
    if [ -n "${FAKE_REPLICA_STATUS:-}" ]; then
      printf '%s\n' "${FAKE_REPLICA_STATUS}"
    fi
    exit 0
    ;;
  *"wsrep_on"*)
    if [ -n "${FAKE_WSREP_ON:-}" ]; then
      printf 'wsrep_on\t%s\n' "${FAKE_WSREP_ON}"
    fi
    exit 0
    ;;
  *"wsrep_cluster_status"*)
    if [ -n "${FAKE_GALERA_STATUS:-}" ]; then
      printf '%s\n' "${FAKE_GALERA_STATUS}"
    fi
    exit 0
    ;;
esac
exit 0
`

func healthWorker(t *testing.T, overrides map[string]any) (*Backup, *bytes.Buffer) {
	t.Helper()
	return healthWorkerFor(t, false, overrides)
}

// healthWorkerFor builds a worker with health checks on, a fake mysql client in
// PATH and a datadir marker that selects MySQL or MariaDB.
func healthWorkerFor(t *testing.T, mariadb bool, overrides map[string]any) (*Backup, *bytes.Buffer) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake mysql client is a shell script")
	}

	dir := testutil.Workspace(t)
	marker := "ibdata1"
	if mariadb {
		marker = "aria_log_control"
	}
	if err := os.WriteFile(filepath.Join(dir, "datadir", marker), []byte("x"), 0o644); err != nil {
		t.Fatalf("cannot write the datadir marker: %v", err)
	}

	bin := filepath.Join(dir, "health-bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", bin, err)
	}
	if err := os.WriteFile(filepath.Join(bin, "mysql"), []byte(fakeMysql), 0o755); err != nil {
		t.Fatalf("cannot write the fake mysql client: %v", err)
	}
	// df stays reachable for the free-space rule; the fake mysql wins over any
	// real client because its directory comes first.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	settings := map[string]any{"health": map[string]any{"enabled": 1, "min_free_bytes": 0}}
	for key, value := range overrides {
		settings[key] = value
	}
	cfg := testutil.NewConfig(t, dir, settings)
	var out bytes.Buffer
	logger := log.New(cfg.LogFile(), false)
	logger.SetOutput(&out, &out)
	t.Cleanup(logger.Close)
	return New(cfg, logger, run.New(logger, false)), &out
}

func TestNodeRunnerSelectsEngine(t *testing.T) {
	mysql, _ := healthWorker(t, nil)
	if engine := mysql.NodeRunner().Engine(); engine != "mysql" {
		t.Errorf("MySQL host engine = %q, want mysql", engine)
	}
	maria, _ := healthWorkerFor(t, true, nil)
	if engine := maria.NodeRunner().Engine(); engine != "mariadb" {
		t.Errorf("MariaDB host engine = %q, want mariadb", engine)
	}
}

func TestNodeHealthGateBlocksOfflineServer(t *testing.T) {
	worker, out := healthWorker(t, nil)
	t.Setenv("FAKE_MYSQL_OFFLINE", "1")

	err := worker.CheckNodeHealth("full backup", worker.Config.BackupRoot())
	if err == nil {
		t.Fatal("an offline server should refuse the backup")
	}
	for _, want := range []string{"offline or returned an error", "Can't connect", "--break-glass"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}

	worker.BreakGlass = true
	if err := worker.CheckNodeHealth("full backup", worker.Config.BackupRoot()); err != nil {
		t.Fatalf("break-glass should allow the backup: %v", err)
	}
	if !strings.Contains(out.String(), "break-glass override") {
		t.Errorf("the override should be logged:\n%s", out.String())
	}
}

func TestNodeHealthGateBlocksBrokenReplication(t *testing.T) {
	worker, _ := healthWorker(t, nil)
	t.Setenv("FAKE_REPLICA_STATUS", "Slave_IO_Running\tSlave_SQL_Running\tSeconds_Behind_Master\tChannel_Name\nYes\tNo\tNULL\t")

	err := worker.CheckNodeHealth("incremental backup", worker.Config.BackupRoot())
	if err == nil || !strings.Contains(err.Error(), "replication is broken") {
		t.Fatalf("broken replication error = %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), "IO thread Yes, SQL thread No") {
		t.Errorf("error = %v, want the thread states", err)
	}
}

func TestNodeHealthGateBlocksReplicationLag(t *testing.T) {
	worker, _ := healthWorker(t, nil)
	t.Setenv("FAKE_REPLICA_STATUS", "Replica_IO_Running\tReplica_SQL_Running\tSeconds_Behind_Source\tChannel_Name\nYes\tYes\t900\t")

	err := worker.CheckNodeHealth("restore", worker.Config.BackupRoot())
	if err == nil || !strings.Contains(err.Error(), "replication lag") || !strings.Contains(err.Error(), "900 seconds") {
		t.Fatalf("lag error = %v, want a refusal naming the lag", err)
	}
}

func TestNodeHealthGateBlocksGaleraDonor(t *testing.T) {
	worker, _ := healthWorkerFor(t, true, nil)
	t.Setenv("FAKE_WSREP_ON", "ON")
	t.Setenv("FAKE_GALERA_STATUS", "wsrep_cluster_status\tnon-Primary\nwsrep_local_state_comment\tDonor\nwsrep_ready\tOFF\n")

	err := worker.CheckNodeHealth("full backup", worker.Config.BackupRoot())
	if err == nil || !strings.Contains(err.Error(), "Galera node is not safe") {
		t.Fatalf("Galera error = %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), "Donor") || !strings.Contains(err.Error(), "non-Primary") {
		t.Errorf("error = %v, want the Galera state", err)
	}

	t.Setenv("FAKE_GALERA_STATUS", "wsrep_cluster_status\tPrimary\nwsrep_local_state_comment\tSynced\nwsrep_ready\tON\n")
	if err := worker.CheckNodeHealth("full backup", worker.Config.BackupRoot()); err != nil {
		t.Fatalf("a synced primary Galera node should pass: %v", err)
	}
}

func TestNodeHealthGateSkipsGaleraPlaceholdersWhenWsrepIsOff(t *testing.T) {
	worker, _ := healthWorkerFor(t, true, nil)
	// MariaDB 11.8 without Galera reports wsrep_on=OFF and still answers the
	// wsrep_* status variables with placeholder values.
	t.Setenv("FAKE_WSREP_ON", "OFF")
	t.Setenv("FAKE_GALERA_STATUS", "wsrep_cluster_status\tDisconnected\nwsrep_local_state_comment\t\nwsrep_ready\tOFF\n")

	if err := worker.CheckNodeHealth("full backup", worker.Config.BackupRoot()); err != nil {
		t.Fatalf("a MariaDB server with wsrep off is not a Galera node: %v", err)
	}
}

func TestNodeHealthGateBlocksLowDiskSpace(t *testing.T) {
	worker, _ := healthWorker(t, map[string]any{
		"health": map[string]any{"enabled": 1, "min_free_bytes": int64(1) << 60},
	})
	err := worker.CheckNodeHealth("restore", worker.Config.BackupRoot())
	if err == nil || !strings.Contains(err.Error(), "free space at") {
		t.Fatalf("low disk error = %v, want a refusal", err)
	}
}

func TestNodeHealthDisabledSkipsTheGate(t *testing.T) {
	worker, out := healthWorker(t, map[string]any{"health": map[string]any{"enabled": 0}})
	t.Setenv("FAKE_MYSQL_OFFLINE", "1")
	if err := worker.CheckNodeHealth("full backup", worker.Config.BackupRoot()); err != nil {
		t.Fatalf("health checks are off, so nothing should be refused: %v", err)
	}
	if !strings.Contains(out.String(), "node health checks are off") {
		t.Errorf("the log should say checks are off:\n%s", out.String())
	}
}

func TestNodeHealthSkipsWithoutClient(t *testing.T) {
	worker, _ := healthWorker(t, nil)
	t.Setenv("PATH", "")
	if err := worker.CheckNodeHealth("full backup", worker.Config.BackupRoot()); err != nil {
		t.Fatalf("no client means no server check: %v", err)
	}
}
