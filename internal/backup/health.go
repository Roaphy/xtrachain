package backup

import (
	"fmt"
	"os/exec"
	"strings"

	"github.com/Roaphy/xtrachain/internal/health"
)

// maxHealthErrorLen keeps a connection error short enough for one log line.
const maxHealthErrorLen = 200

// HealthWarning is the reminder shown on every refusal, so the next step is in
// the message and not only in the docs.
const healthOverrideHint = "fix the node, or an administrator can repeat it with --break-glass"

// CheckNodeHealth refuses a backup or a restore on an unsafe node. BreakGlass is
// the explicit administrator override: the gate logs it and lets the job run.
func (b *Backup) CheckNodeHealth(operation, target string) error {
	if b.Run.DryRun {
		return nil
	}
	runner := b.NodeRunner()
	settings := b.Config.Health()
	if !settings.Enabled {
		b.Log.Infof("node health checks are off; the %s node was not checked", runner.Engine())
		return nil
	}

	report := runner.Health(target)
	if report.OK() {
		b.Log.Infof("node health: %s node is safe for the %s", report.Engine, operation)
		return nil
	}
	for _, reason := range report.Reasons {
		b.Log.Errorf("unsafe node: %s", reason)
	}
	if b.BreakGlass {
		b.Log.Warnf("break-glass override by an administrator: running the %s on an unsafe node", operation)
		return nil
	}
	return fmt.Errorf("node health check refused the %s: %s (%s)",
		operation, strings.Join(report.Reasons, "; "), healthOverrideHint)
}

// nodeHealth probes the server and applies the health policy for one engine.
func (b *Backup) nodeHealth(engine, target string) health.Report {
	if target == "" {
		target = b.Config.BackupRoot()
	}
	facts := b.probeNode(engine)
	freeBytes, freeKnown := b.FreeBytes(target)
	settings := b.Config.Health()
	policy := health.Policy{
		MinFreeBytes:             settings.MinFreeBytes,
		MaxReplicationLagSeconds: settings.MaxReplicationLagSeconds,
	}
	return health.Evaluate(engine, facts, freeBytes, freeKnown, target, policy)
}

// probeNode asks the running server for the facts the health rules need. A
// missing client or a failed query is reported as facts, never as an error the
// caller has to handle: an offline server is itself an unsafe signal.
func (b *Backup) probeNode(engine string) health.NodeFacts {
	client := mysqlClient()
	if client == "" {
		b.Log.Debug("node health: mysql or mariadb client not found in PATH; server checks skipped")
		return health.NodeFacts{}
	}
	b.ApplyPasswordEnv()
	own := b.defaultsArgv == nil
	defaults, err := b.DefaultsArgs()
	if err != nil {
		b.Log.Debugf("node health: server checks skipped: %v", err)
		return health.NodeFacts{}
	}
	if own {
		defer b.CleanupDefaults()
	}

	query := func(sql string, skipColumns bool) ([]string, int) {
		argv := append([]string{client}, defaults...)
		argv = append(argv, "--batch", "--connect-timeout=5")
		if skipColumns {
			argv = append(argv, "--skip-column-names")
		}
		argv = append(argv, "-e", sql)
		return b.Run.Capture(argv...)
	}

	facts := health.NodeFacts{Probed: true}
	lines, rc := query("SELECT VERSION()", true)
	if rc != 0 {
		facts.Error = shortError(lines)
		return facts
	}
	facts.Connected = true
	facts.Version = firstValueLine(lines)

	if replica, rc := query("SHOW REPLICA STATUS", false); rc == 0 {
		facts.Replicas = health.ParseReplicaStatus(replica)
	} else if replica, rc := query("SHOW SLAVE STATUS", false); rc == 0 {
		facts.Replicas = health.ParseReplicaStatus(replica)
	}

	if engine == health.EngineMariaDB {
		// wsrep_on is OFF on a MariaDB server that is not in a Galera cluster.
		// Newer servers still answer the wsrep_* status variables when wsrep is
		// off (wsrep_cluster_status=Disconnected, wsrep_ready=OFF), so the
		// status variables alone do not prove the node is a cluster member.
		if on, rc := query("SHOW VARIABLES WHERE Variable_name IN ('wsrep_on')", true); rc == 0 {
			values := health.ParseStatusVariables(on)
			facts.Galera = strings.EqualFold(values["wsrep_on"], "ON")
		}
		if facts.Galera {
			if status, rc := query("SHOW STATUS WHERE Variable_name IN ('wsrep_cluster_status','wsrep_local_state_comment','wsrep_ready')", true); rc == 0 {
				values := health.ParseStatusVariables(status)
				facts.ClusterStatus = values["wsrep_cluster_status"]
				facts.LocalState = values["wsrep_local_state_comment"]
				facts.Ready = values["wsrep_ready"]
			}
		}
	}
	return facts
}

// mysqlClient is the SQL client in PATH: mysql first, then mariadb.
func mysqlClient() string {
	for _, name := range []string{"mysql", "mariadb"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

// firstValueLine is the first line of a single-value query, without the client
// warning lines some builds print to stderr.
func firstValueLine(lines []string) string {
	for _, line := range lines {
		text := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if text == "" || strings.HasPrefix(text, "mysql:") || strings.HasPrefix(text, "mariadb:") {
			continue
		}
		return text
	}
	return ""
}

// shortError is the last non-empty error line, cut to one log line.
func shortError(lines []string) string {
	text := ""
	for _, line := range lines {
		if trimmed := strings.TrimSpace(strings.TrimRight(line, "\r")); trimmed != "" {
			text = trimmed
		}
	}
	if len(text) > maxHealthErrorLen {
		text = text[:maxHealthErrorLen] + "..."
	}
	return text
}
