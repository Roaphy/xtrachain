package backup

import "github.com/Roaphy/xtrachain/internal/health"

// NodeRunner is the common contract between the orchestrator and one database
// engine. MySQL with Percona XtraBackup implements it first; MariaDB with
// mariadb-backup and its Galera health signals sits behind the same interface,
// so the gate before a backup or a restore does not depend on the engine.
type NodeRunner interface {
	// Engine returns "mysql" or "mariadb".
	Engine() string
	// ToolBin returns the backup binary this engine runs on this host.
	ToolBin() string
	// Health probes the node and applies the health rules to target, the
	// directory that needs free space.
	Health(target string) health.Report
}

// NodeRunner returns the runner for the server on this host: MariaDB when the
// datadir or the backup binary is MariaDB, MySQL otherwise.
func (b *Backup) NodeRunner() NodeRunner {
	if b.ServerIsMariaDB() || isMariaDBBin(b.ToolBin()) {
		return &mariadbRunner{mysqlRunner{b: b}}
	}
	return &mysqlRunner{b: b}
}

type mysqlRunner struct{ b *Backup }

func (r *mysqlRunner) Engine() string  { return health.EngineMySQL }
func (r *mysqlRunner) ToolBin() string { return r.b.ToolBin() }
func (r *mysqlRunner) Health(target string) health.Report {
	return r.b.nodeHealth(health.EngineMySQL, target)
}

// mariadbRunner adds the Galera signals on top of the MySQL runner.
type mariadbRunner struct{ mysqlRunner }

func (r *mariadbRunner) Engine() string { return health.EngineMariaDB }
func (r *mariadbRunner) Health(target string) health.Report {
	return r.b.nodeHealth(health.EngineMariaDB, target)
}
