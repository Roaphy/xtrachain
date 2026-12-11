package backup

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Replica says whether this MySQL server copies from another one, and why we
// think so. The reason is shown in the UI so the operator can check it.
type Replica struct {
	On  bool
	Why string
}

// Relay log files exist only on a replica: the SQL thread writes them while it
// applies the source's changes. The name is <hostname>-relay-bin.NNNNNN, or
// relay-bin.NNNNNN when relay_log was set by hand.
var relayLogPattern = regexp.MustCompile(`(?:^|-)relay(?:-bin)?\.(index|\d+)$`)

// ReplicaInfo answers the question a backup must ask before xtrabackup runs:
// does this host need --slave-info?
func (b *Backup) ReplicaInfo() Replica {
	switch b.Config.ReplicaMode() {
	case "on":
		return Replica{On: true, Why: "set in the configuration"}
	case "off":
		return Replica{On: false, Why: "set to off in the configuration"}
	}

	if on, why, known := b.replicaFromStatus(); known {
		return Replica{On: on, Why: why}
	}
	if why := b.replicaFromRelayLogs(); why != "" {
		return Replica{On: true, Why: why}
	}
	return Replica{On: false, Why: "no replica channel and no relay log in the datadir"}
}

// SlaveInfoArgs is what a replica adds to the backup command. --slave-info
// writes xtrabackup_slave_info, the source position a restore needs to follow a
// new primary.
//
// --safe-slave-backup goes with it: xtrabackup 8.0 refuses --slave-info when
// GTID is off and the SQL thread has workers (the default), and the safe flag
// is what it asks for. It stops the SQL thread for the copy, so the backup is
// consistent; replication catches up when the copy is done. An operator who
// typed their own --safe-slave-backup keeps it, timeout and all.
func (b *Backup) SlaveInfoArgs() []string {
	replica := b.ReplicaInfo()
	if !replica.On {
		return nil
	}

	args := []string{"--slave-info"}
	if !b.hasSafeSlaveBackup() {
		args = append(args, "--safe-slave-backup")
	}
	b.Log.Infof("replica (%s): adding --slave-info", replica.Why)
	b.slaveInfo = true
	return args
}

func (b *Backup) hasSafeSlaveBackup() bool {
	for _, arg := range b.Config.ExtraArgs() {
		if strings.HasPrefix(arg, "--safe-slave-backup") {
			return true
		}
	}
	return false
}

// noteSlaveInfo puts the flag in manager.json, so the backup says what it holds
// without looking at the job log.
func (b *Backup) noteSlaveInfo(dir string, meta map[string]any) {
	if !b.slaveInfo {
		return
	}
	meta["slave_info"] = 1
	_ = b.WriteMeta(dir, meta)
}

// replicaFromStatus asks MySQL itself. The client is used with the same option
// file as xtrabackup, so a stored password and socket are honoured. SHOW
// REPLICA STATUS needs MySQL 8.0.22 or newer; SHOW SLAVE STATUS covers the rest.
// known is false when the client is missing or could not run, so the caller can
// fall back to the datadir.
func (b *Backup) replicaFromStatus() (on bool, why string, known bool) {
	client, err := exec.LookPath("mysql")
	if err != nil {
		return false, "", false
	}

	b.ApplyPasswordEnv()
	own := b.defaultsArgv == nil
	defaults, err := b.DefaultsArgs()
	if err != nil {
		return false, "", false
	}
	if own {
		defer b.CleanupDefaults()
	}

	for _, query := range []string{"SHOW REPLICA STATUS", "SHOW SLAVE STATUS"} {
		argv := append([]string{client}, defaults...)
		argv = append(argv, "--batch", "--skip-column-names", "-e", query)
		lines, rc := b.Run.Capture(argv...)
		if rc != 0 {
			continue
		}
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				return true, "this server has a replica channel", true
			}
		}
		return false, "the server has no replica channel", true
	}
	return false, "", false
}

// replicaFromRelayLogs is the check that needs no MySQL client: a replica keeps
// a relay log next to its data, a source never does.
func (b *Backup) replicaFromRelayLogs() string {
	datadir := b.Config.Datadir()
	if datadir == "" || !isDir(datadir) {
		return ""
	}
	entries, err := os.ReadDir(datadir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if relayLogPattern.MatchString(entry.Name()) {
			return "the datadir holds a relay log (" + entry.Name() + ")"
		}
	}
	return ""
}
