package health

import (
	"strings"
	"testing"
)

func TestEvaluateSafeNode(t *testing.T) {
	facts := NodeFacts{Probed: true, Connected: true, Version: "8.4.3"}
	report := Evaluate(EngineMySQL, facts, 10<<30, true, "/var/backups/mysql", Policy{MinFreeBytes: 1 << 30, MaxReplicationLagSeconds: 300})
	if !report.OK() || report.Status != StatusOK || report.Engine != EngineMySQL {
		t.Fatalf("report = %+v, want ok", report)
	}
}

func TestEvaluateUnprobedIsNotBlocked(t *testing.T) {
	report := Evaluate(EngineMySQL, NodeFacts{}, 0, false, "", Policy{MinFreeBytes: 1 << 30, MaxReplicationLagSeconds: 300})
	if !report.OK() {
		t.Fatalf("a host with no client must not be blocked: %+v", report)
	}
}

func TestEvaluateOfflineServer(t *testing.T) {
	facts := NodeFacts{Probed: true, Connected: false, Error: "ERROR 2002 (HY000): Can't connect"}
	report := Evaluate(EngineMySQL, facts, 10<<30, true, "/backups", Policy{})
	if report.OK() || report.Status != StatusUnsafe {
		t.Fatalf("report = %+v, want unsafe", report)
	}
	joined := strings.Join(report.Reasons, "\n")
	for _, want := range []string{"offline or returned an error", "ERROR 2002"} {
		if !strings.Contains(joined, want) {
			t.Errorf("reasons = %q, want %q", joined, want)
		}
	}
}

func TestEvaluateReplication(t *testing.T) {
	base := NodeFacts{Probed: true, Connected: true}
	policy := Policy{MaxReplicationLagSeconds: 300}

	t.Run("broken IO thread", func(t *testing.T) {
		facts := base
		facts.Replicas = []ReplicaState{{IOThread: "No", SQLThread: "Yes", LastError: "error connecting to source"}}
		report := Evaluate(EngineMySQL, facts, 0, false, "", policy)
		joined := strings.Join(report.Reasons, "\n")
		if report.OK() || !strings.Contains(joined, "replication is broken") ||
			!strings.Contains(joined, "IO thread No, SQL thread Yes") ||
			!strings.Contains(joined, "error connecting to source") {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("broken SQL thread", func(t *testing.T) {
		facts := base
		facts.Replicas = []ReplicaState{{IOThread: "Yes", SQLThread: "No"}}
		report := Evaluate(EngineMySQL, facts, 0, false, "", policy)
		if report.OK() || !strings.Contains(strings.Join(report.Reasons, "\n"), "replication is broken") {
			t.Fatalf("report = %+v, want a refusal", report)
		}
	})

	t.Run("lag above limit", func(t *testing.T) {
		facts := base
		facts.Replicas = []ReplicaState{{Channel: "main", IOThread: "Yes", SQLThread: "Yes", LagSeconds: 900, LagKnown: true}}
		report := Evaluate(EngineMySQL, facts, 0, false, "", policy)
		joined := strings.Join(report.Reasons, "\n")
		if report.OK() || !strings.Contains(joined, "replication lag (main) is 900 seconds, above the 300 second limit") {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("lag at limit is safe", func(t *testing.T) {
		facts := base
		facts.Replicas = []ReplicaState{{IOThread: "Yes", SQLThread: "Yes", LagSeconds: 300, LagKnown: true}}
		if report := Evaluate(EngineMySQL, facts, 0, false, "", policy); !report.OK() {
			t.Fatalf("report = %+v, lag at the limit must pass", report)
		}
	})

	t.Run("lag rule off at zero", func(t *testing.T) {
		facts := base
		facts.Replicas = []ReplicaState{{IOThread: "Yes", SQLThread: "Yes", LagSeconds: 99999, LagKnown: true}}
		if report := Evaluate(EngineMySQL, facts, 0, false, "", Policy{}); !report.OK() {
			t.Fatalf("report = %+v, a zero limit must turn the lag rule off", report)
		}
	})

	t.Run("unknown lag is not a broken replica", func(t *testing.T) {
		facts := base
		facts.Replicas = []ReplicaState{{IOThread: "Yes", SQLThread: "Yes"}}
		if report := Evaluate(EngineMySQL, facts, 0, false, "", policy); !report.OK() {
			t.Fatalf("report = %+v, unknown lag with running threads must pass", report)
		}
	})

	t.Run("two channels one broken", func(t *testing.T) {
		facts := base
		facts.Replicas = []ReplicaState{
			{Channel: "a", IOThread: "Yes", SQLThread: "Yes"},
			{Channel: "b", IOThread: "Yes", SQLThread: "No"},
		}
		report := Evaluate(EngineMySQL, facts, 0, false, "", policy)
		if !strings.Contains(strings.Join(report.Reasons, "\n"), "replication is broken (b)") {
			t.Fatalf("report = %+v, want channel b", report)
		}
	})
}

func TestEvaluateGalera(t *testing.T) {
	facts := NodeFacts{Probed: true, Connected: true, Galera: true}
	cases := []struct {
		name       string
		status     string
		state      string
		ready      string
		wantUnsafe bool
	}{
		{"synced primary", "Primary", "Synced", "ON", false},
		{"donor", "Primary", "Donor", "ON", true},
		{"desynced", "Primary", "Desynced", "ON", true},
		{"joining", "Primary", "Joining", "ON", true},
		{"non primary", "non-Primary", "Synced", "ON", true},
		{"not ready", "Primary", "Synced", "OFF", true},
		{"no cluster", "", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := facts
			f.ClusterStatus, f.LocalState, f.Ready = tc.status, tc.state, tc.ready
			report := Evaluate(EngineMariaDB, f, 0, false, "", Policy{})
			if tc.wantUnsafe && (report.OK() || !strings.Contains(strings.Join(report.Reasons, "\n"), "Galera node is not safe")) {
				t.Errorf("report = %+v, want unsafe", report)
			}
			if !tc.wantUnsafe && !report.OK() {
				t.Errorf("report = %+v, want ok", report)
			}
		})
	}

	t.Run("MySQL engines ignore Galera facts", func(t *testing.T) {
		f := facts
		f.ClusterStatus, f.LocalState, f.Ready = "non-Primary", "Donor", "OFF"
		if report := Evaluate(EngineMySQL, f, 0, false, "", Policy{}); !report.OK() {
			t.Fatalf("report = %+v, want ok", report)
		}
	})
}

func TestEvaluateDiskSpace(t *testing.T) {
	facts := NodeFacts{Probed: true, Connected: true}
	policy := Policy{MinFreeBytes: 1 << 30}

	report := Evaluate(EngineMySQL, facts, 512<<20, true, "/backups", policy)
	joined := strings.Join(report.Reasons, "\n")
	if report.OK() || !strings.Contains(joined, "free space at /backups is 512.0 MiB, below the 1.0 GiB minimum") {
		t.Fatalf("report = %+v", report)
	}

	if report := Evaluate(EngineMySQL, facts, 1<<30, true, "/backups", policy); !report.OK() {
		t.Fatalf("report = %+v, free space at the minimum must pass", report)
	}
	if report := Evaluate(EngineMySQL, facts, 0, false, "/backups", policy); !report.OK() {
		t.Fatalf("report = %+v, unknown free space must not block", report)
	}
	if report := Evaluate(EngineMySQL, facts, 1, true, "/backups", Policy{}); !report.OK() {
		t.Fatalf("report = %+v, a zero minimum must turn the disk rule off", report)
	}
}

func TestParseReplicaStatus(t *testing.T) {
	modern := []string{
		"mysql: [Warning] something",
		"Channel_Name\tReplica_IO_Running\tReplica_SQL_Running\tSeconds_Behind_Source\tLast_IO_Error\tLast_SQL_Error",
		"main\tYes\tYes\t12\t\t",
	}
	replicas := ParseReplicaStatus(modern)
	if len(replicas) != 1 {
		t.Fatalf("replicas = %+v, want 1", replicas)
	}
	got := replicas[0]
	if got.Channel != "main" || got.IOThread != "Yes" || got.SQLThread != "Yes" || !got.LagKnown || got.LagSeconds != 12 {
		t.Fatalf("replica = %+v", got)
	}

	legacy := []string{
		"Slave_IO_Running\tSlave_SQL_Running\tSeconds_Behind_Master\tLast_IO_Error\tLast_SQL_Error",
		"No\tYes\tNULL\tcannot connect\terror 1062",
	}
	replicas = ParseReplicaStatus(legacy)
	if len(replicas) != 1 {
		t.Fatalf("replicas = %+v, want 1", replicas)
	}
	got = replicas[0]
	if got.IOThread != "No" || got.LagKnown || got.LastError != "cannot connect; error 1062" {
		t.Fatalf("replica = %+v", got)
	}

	if replicas := ParseReplicaStatus([]string{"Slave_IO_Running\tSlave_SQL_Running"}); len(replicas) != 0 {
		t.Fatalf("header only = %+v, want no replicas", replicas)
	}
	if replicas := ParseReplicaStatus(nil); len(replicas) != 0 {
		t.Fatalf("nil = %+v, want no replicas", replicas)
	}
}

func TestParseStatusVariables(t *testing.T) {
	values := ParseStatusVariables([]string{
		"mysql: [Warning] ignored",
		"wsrep_cluster_status\tnon-Primary",
		"wsrep_ready\tOFF",
	})
	if values["wsrep_cluster_status"] != "non-Primary" || values["wsrep_ready"] != "OFF" {
		t.Fatalf("values = %+v", values)
	}
	if _, ok := values["mysql: [warning] ignored"]; ok {
		t.Fatalf("a warning line must be left out: %+v", values)
	}
}
