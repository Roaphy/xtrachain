// Package health holds the node health rules and their parsing. The caller
// gathers the facts from the running server; this package turns them into a
// report that blocks a backup or a restore on an unsafe node.
//
// The rules are pure functions, so the MySQL and MariaDB runners share one
// contract and the tests need no database.
package health

import (
	"fmt"
	"strconv"
	"strings"
)

// Engine names.
const (
	EngineMySQL   = "mysql"
	EngineMariaDB = "mariadb"
)

// Status values of a Report.
const (
	StatusOK     = "ok"
	StatusUnsafe = "unsafe"
)

// ReplicaState is one replication channel as the server reports it.
type ReplicaState struct {
	Channel    string
	IOThread   string
	SQLThread  string
	LagSeconds int64
	LagKnown   bool
	LastError  string
}

// NodeFacts is what the health probe learned about the server. Probed is false
// when no client is installed, so a host this tool cannot question is not
// blocked by the server rules. Connected is false when the client could not
// reach the server (offline or error).
type NodeFacts struct {
	Probed        bool
	Connected     bool
	Version       string
	Error         string
	Replicas      []ReplicaState
	Galera        bool
	ClusterStatus string
	LocalState    string
	Ready         string
}

// Policy holds the thresholds of the guardrail. Zero turns a rule off.
type Policy struct {
	MinFreeBytes             int64
	MaxReplicationLagSeconds int64
}

// Report is the result of the node health check.
type Report struct {
	Engine  string   `json:"engine"`
	Status  string   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
}

// OK is true when nothing blocks the node.
func (r Report) OK() bool { return len(r.Reasons) == 0 }

// Evaluate applies the health rules. freeBytes is the free space on the
// filesystem holding target; freeKnown is false when it could not be read.
func Evaluate(engine string, facts NodeFacts, freeBytes int64, freeKnown bool, target string, policy Policy) Report {
	report := Report{Engine: engine, Status: StatusOK}
	add := func(format string, args ...any) {
		report.Reasons = append(report.Reasons, fmt.Sprintf(format, args...))
	}

	if facts.Probed && !facts.Connected {
		message := "the server is offline or returned an error"
		if text := oneLine(facts.Error); text != "" {
			message += ": " + text
		}
		add("%s", message)
	}

	if facts.Connected {
		for _, replica := range facts.Replicas {
			channel := ""
			if replica.Channel != "" {
				channel = " (" + replica.Channel + ")"
			}
			if !strings.EqualFold(replica.IOThread, "Yes") || !strings.EqualFold(replica.SQLThread, "Yes") {
				message := fmt.Sprintf("replication is broken%s: IO thread %s, SQL thread %s",
					channel, orUnknown(replica.IOThread), orUnknown(replica.SQLThread))
				if text := oneLine(replica.LastError); text != "" {
					message += " (" + text + ")"
				}
				add("%s", message)
				continue
			}
			if replica.LagKnown && policy.MaxReplicationLagSeconds > 0 && replica.LagSeconds > policy.MaxReplicationLagSeconds {
				add("replication lag%s is %d seconds, above the %d second limit",
					channel, replica.LagSeconds, policy.MaxReplicationLagSeconds)
			}
		}

		// A Galera node is safe only when it is a synced primary member. A donor,
		// a desynced node or a non-primary member can hand out an incomplete
		// state or fail mid-copy.
		if engine == EngineMariaDB && facts.Galera {
			if !strings.EqualFold(facts.ClusterStatus, "Primary") ||
				!strings.EqualFold(facts.Ready, "ON") ||
				!strings.EqualFold(facts.LocalState, "Synced") {
				add("Galera node is not safe: wsrep_cluster_status=%s, wsrep_local_state_comment=%s, wsrep_ready=%s",
					orUnknown(facts.ClusterStatus), orUnknown(facts.LocalState), orUnknown(facts.Ready))
			}
		}
	}

	if freeKnown && policy.MinFreeBytes > 0 && freeBytes < policy.MinFreeBytes {
		where := target
		if where == "" {
			where = "the backup root"
		}
		add("free space at %s is %s, below the %s minimum",
			where, FormatBytes(freeBytes), FormatBytes(policy.MinFreeBytes))
	}

	if len(report.Reasons) > 0 {
		report.Status = StatusUnsafe
	}
	return report
}

// ParseReplicaStatus reads the tab-separated table `SHOW REPLICA STATUS` or
// `SHOW SLAVE STATUS` prints with --batch. A server that is not a replica
// prints only the header row, so the result is empty.
func ParseReplicaStatus(lines []string) []ReplicaState {
	headers, rows := parseBatchTable(lines)
	if len(headers) == 0 {
		return nil
	}
	index := map[string]int{}
	for i, name := range headers {
		index[strings.ToLower(strings.TrimSpace(name))] = i
	}
	cell := func(row []string, names ...string) string {
		for _, name := range names {
			if i, ok := index[name]; ok && i < len(row) {
				return strings.TrimSpace(row[i])
			}
		}
		return ""
	}

	var out []ReplicaState
	for _, row := range rows {
		state := ReplicaState{
			Channel:   cell(row, "channel_name"),
			IOThread:  cell(row, "replica_io_running", "slave_io_running"),
			SQLThread: cell(row, "replica_sql_running", "slave_sql_running"),
		}
		if raw := cell(row, "seconds_behind_source", "seconds_behind_master"); raw != "" && !strings.EqualFold(raw, "NULL") {
			if lag, err := strconv.ParseInt(raw, 10, 64); err == nil {
				state.LagSeconds = lag
				state.LagKnown = true
			}
		}
		ioErr := cell(row, "last_io_error")
		sqlErr := cell(row, "last_sql_error")
		switch {
		case ioErr != "" && sqlErr != "":
			state.LastError = ioErr + "; " + sqlErr
		case ioErr != "":
			state.LastError = ioErr
		default:
			state.LastError = sqlErr
		}
		out = append(out, state)
	}
	return out
}

// ParseStatusVariables reads the name<TAB>value lines `SHOW STATUS` prints with
// --batch --skip-column-names.
func ParseStatusVariables(lines []string) map[string]string {
	values := map[string]string{}
	for _, line := range lines {
		name, value, ok := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		if !ok {
			continue
		}
		values[strings.ToLower(strings.TrimSpace(name))] = strings.TrimSpace(value)
	}
	return values
}

// FormatBytes renders a byte count the way the job log shows sizes.
func FormatBytes(bytes int64) string {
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

// parseBatchTable splits the header and rows of a --batch table. Lines without
// a tab are client warnings or errors and are left out.
func parseBatchTable(lines []string) ([]string, [][]string) {
	var table []string
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if !strings.Contains(line, "\t") {
			continue
		}
		table = append(table, line)
	}
	if len(table) == 0 {
		return nil, nil
	}
	headers := strings.Split(table[0], "\t")
	var rows [][]string
	for _, line := range table[1:] {
		rows = append(rows, strings.Split(line, "\t"))
	}
	return headers, rows
}

// oneLine keeps an error message short and on one line for the log.
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 200 {
		text = text[:200] + "..."
	}
	return text
}

func orUnknown(value string) string {
	if strings.TrimSpace(value) == "" {
		return "unknown"
	}
	return value
}
