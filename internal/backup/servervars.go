package backup

import (
	"os"
	"os/exec"
	"strings"

	"github.com/Roaphy/xtrachain/internal/config"
)

// ServerVars are the datadir and socket the running MySQL or MariaDB server
// reports, used when the config leaves them on auto.
type ServerVars struct {
	Datadir string
	Socket  string
}

// ServerVariables asks the running server for its datadir and socket. The
// answer is cached on the Backup, so one job runs the client once. ok is false
// when no client is installed or the query failed.
func (b *Backup) ServerVariables() (ServerVars, bool) {
	b.varsMu.Lock()
	defer b.varsMu.Unlock()
	if b.varsLoaded {
		return b.vars, b.varsOK
	}
	b.varsLoaded = true
	b.vars, b.varsOK = b.queryServerVariables()
	return b.vars, b.varsOK
}

func (b *Backup) queryServerVariables() (ServerVars, bool) {
	client, err := exec.LookPath("mysql")
	if err != nil {
		client, err = exec.LookPath("mariadb")
	}
	if err != nil {
		return ServerVars{}, false
	}

	cfg := b.Config
	b.ApplyPasswordEnv()

	// Build the connection by hand: b.Socket and b.Datadir read this answer.
	argv := []string{client}
	if file := cfg.DefaultsFile(); file != "" && isFile(file) {
		argv = append(argv, "--defaults-file="+file)
	}
	if socket := cfg.Socket(); socket != "" {
		argv = append(argv, "--socket="+socket)
	}
	if user := cfg.User(); user != "" {
		argv = append(argv, "--user="+user)
	}
	argv = append(argv, "--batch", "--skip-column-names", "-e",
		"SHOW VARIABLES WHERE Variable_name IN ('datadir', 'socket')")

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = os.Environ()
	output, err := cmd.Output()
	if err != nil {
		return ServerVars{}, false
	}

	var vars ServerVars
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch strings.ToLower(fields[0]) {
		case "datadir":
			vars.Datadir = config.CleanPath(fields[1])
		case "socket":
			vars.Socket = fields[1]
		}
	}
	if vars.Datadir == "" && vars.Socket == "" {
		return ServerVars{}, false
	}
	return vars, true
}

// Datadir is the configured datadir, or the one the running server reports
// when the config leaves it empty.
func (b *Backup) Datadir() string {
	if datadir := b.Config.Datadir(); datadir != "" {
		return datadir
	}
	if vars, ok := b.ServerVariables(); ok && vars.Datadir != "" {
		return vars.Datadir
	}
	return ""
}

// Socket is the configured socket, or the one the running server reports,
// then the usual defaults-file and file checks.
func (b *Backup) Socket() string {
	if b.Config.SocketSet() {
		return b.Config.Socket()
	}
	if vars, ok := b.ServerVariables(); ok && vars.Socket != "" {
		return vars.Socket
	}
	return b.Config.Socket()
}
