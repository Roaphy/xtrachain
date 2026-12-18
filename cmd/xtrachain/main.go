// Command xtrachain manages Percona XtraBackup backup chains.
package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Roaphy/xtrachain/internal/backup"
	"github.com/Roaphy/xtrachain/internal/config"
	"github.com/Roaphy/xtrachain/internal/log"
	"github.com/Roaphy/xtrachain/internal/passwd"
	"github.com/Roaphy/xtrachain/internal/run"
	"github.com/Roaphy/xtrachain/internal/server"
)

// Version is the release this binary was built from.
const Version = "0.4.1"

// Prog is the one command the package installs.
const Prog = "xtrachain"

type options struct {
	config     string
	backup     string
	datadir    string
	keep       int64
	hasKeep    bool
	at         int64
	hasAt      bool
	dryRun     bool
	force      bool
	yes        bool
	breakGlass bool
	restart    *bool
	port       int
	bind       string
	user       string
	schedule   bool
	verbose    bool
	help       bool
	version    bool
}

var commands = map[string]string{
	"full":       "take a full backup",
	"inc":        "take an incremental backup from the newest backup",
	"prepare":    "prepare a backup chain for restore",
	"verify":     "check a backup and its chain",
	"validate":   "stage a copy of a chain, prepare it and prove it restores",
	"restore":    "copy a prepared backup back into a datadir",
	"list":       "list backups",
	"status":     "show the newest backup",
	"prune":      "delete old backup chains",
	"gui":        "start the web UI and scheduler",
	"serve":      "start the web UI and scheduler",
	"passwd":     "set the web UI login password",
	"rotate-key": "keep the old backup key and write a new one",
}

func main() {
	os.Exit(Run(os.Args[1:]))
}

// Run is main without the exit, so tests can call it.
func Run(args []string) int {
	opt, positional, code := parseArgs(args)
	if code >= 0 {
		usage(code)
		return code
	}
	if opt.help {
		usage(0)
		return 0
	}
	if opt.version {
		fmt.Printf("%s %s\n", Prog, Version)
		return 0
	}

	if opt.hasAt {
		// already parsed
	}

	if len(positional) == 0 {
		usage(2)
		return 2
	}
	command := positional[0]
	if _, ok := commands[command]; !ok {
		fmt.Fprintf(os.Stderr, "%s: unknown command '%s'\n", Prog, command)
		usage(2)
		return 2
	}
	if len(positional) > 1 {
		fmt.Fprintf(os.Stderr, "%s: unexpected argument '%s'\n", Prog, positional[1])
		usage(2)
		return 2
	}

	cfg, err := config.Load(opt.config)
	if err != nil {
		message := err.Error()
		if !strings.HasSuffix(message, "\n") {
			message += "\n"
		}
		fmt.Fprintf(os.Stderr, "%s: %s", Prog, message)
		return 2
	}

	// A config that an older package left behind can still point its log into
	// the old name; move that file and the setting once.
	_, _ = cfg.MigrateLegacy()

	logger := log.New(cfg.LogFile(), opt.verbose)
	defer logger.Close()

	runner := run.New(logger, opt.dryRun)
	worker := backup.New(cfg, logger, runner)
	worker.Force = opt.force
	worker.Yes = opt.yes
	worker.BreakGlass = opt.breakGlass

	if command != "passwd" && !cfg.PasswordSet() && os.Getenv("MYSQL_PWD") == "" {
		logger.Warn("no MySQL password: set one in the UI (stored encrypted) or export MYSQL_PWD before running this")
	}

	switch command {
	case "full":
		rc, err := worker.TakeFull()
		return finish(rc, err)
	case "inc":
		rc, err := worker.TakeIncremental()
		return finish(rc, err)
	case "prepare":
		rc, err := worker.Prepare(opt.backup)
		return finish(rc, err)
	case "verify":
		rc, err := worker.Verify(opt.backup)
		return finish(rc, err)
	case "validate":
		rc, err := worker.Validate(opt.backup)
		return finish(rc, err)
	case "restore":
		rc, err := worker.Restore(backup.RestoreOptions{
			Backup:  opt.backup,
			Datadir: opt.datadir,
			At:      opt.at,
			HasAt:   opt.hasAt,
			Restart: opt.restart,
		})
		return finish(rc, err)
	case "list":
		rc, err := worker.ListBackups()
		return finish(rc, err)
	case "status":
		rc, err := worker.Status()
		return finish(rc, err)
	case "prune":
		rc, err := worker.Prune(opt.keep, opt.hasKeep)
		return finish(rc, err)
	case "rotate-key":
		return rotateBackupKey(cfg)
	case "passwd":
		return changePassword(cfg, opt.user)
	case "gui", "serve":
		ui := server.New(cfg, logger, assetsDir(), Version, opt.bind, opt.port, opt.schedule)
		setProcessName(Prog)
		if err := ui.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %s\n", Prog, err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(os.Stderr, "%s: unhandled command %s\n", Prog, command)
	return 1
}

// rotateBackupKey stores the key old backups were written with, then writes a
// new key file. The store keeps each key under its id, and every backup records
// that id, so rotation does not break an existing chain.
func rotateBackupKey(cfg *config.Config) int {
	oldID, newID, err := cfg.RotateEncryptKey()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %s\n", Prog, err)
		return 1
	}
	fmt.Printf("old key %s is kept in %s\n", oldID, cfg.EncryptKeyStoreDir())
	fmt.Printf("new key %s is now in %s\n", newID, cfg.EncryptKeyFile())
	return 0
}

func finish(rc int, err error) int {
	if err != nil {
		message := err.Error()
		if !strings.HasSuffix(message, "\n") {
			message += "\n"
		}
		fmt.Fprintf(os.Stderr, "%s: %s", Prog, message)
		return 1
	}
	if rc != 0 {
		return rc
	}
	return 0
}

// parseArgs understands the same options as the Perl version, including the
// negations. It returns code -1 when the arguments parsed.
func parseArgs(args []string) (options, []string, int) {
	opt := options{schedule: true}

	var positional []string
	needValue := func(index *int, inline string, name string) (string, bool) {
		if inline != "" {
			return inline, true
		}
		if *index+1 >= len(args) {
			fmt.Fprintf(os.Stderr, "%s: option %s needs a value\n", Prog, name)
			return "", false
		}
		*index++
		return args[*index], true
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}

		name := arg
		inline := ""
		if strings.HasPrefix(arg, "--") {
			if index := strings.Index(arg, "="); index >= 0 {
				name = arg[:index]
				inline = arg[index+1:]
			}
		} else if len(arg) > 2 {
			name = arg[:2]
			inline = arg[2:]
		}

		switch name {
		case "-c", "--config":
			value, ok := needValue(&i, inline, name)
			if !ok {
				return opt, nil, 2
			}
			opt.config = value
		case "-b", "--backup":
			value, ok := needValue(&i, inline, name)
			if !ok {
				return opt, nil, 2
			}
			opt.backup = value
		case "-d", "--datadir":
			value, ok := needValue(&i, inline, name)
			if !ok {
				return opt, nil, 2
			}
			opt.datadir = value
		case "-k", "--keep":
			value, ok := needValue(&i, inline, name)
			if !ok {
				return opt, nil, 2
			}
			number, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: --keep wants a whole number\n", Prog)
				return opt, nil, 2
			}
			opt.keep = number
			opt.hasKeep = true
		case "--at":
			value, ok := needValue(&i, inline, name)
			if !ok {
				return opt, nil, 2
			}
			epoch, ok := parseAt(value)
			if !ok {
				fmt.Fprintf(os.Stderr, "%s: --at wants 'now', a unix timestamp, or 'YYYY-MM-DD HH:MM[:SS]'\n", Prog)
				return opt, nil, 2
			}
			opt.at = epoch
			opt.hasAt = true
		case "-n", "--dry-run":
			opt.dryRun = true
		case "-f", "--force":
			opt.force = true
		case "-y", "--yes":
			opt.yes = true
		case "--break-glass":
			opt.breakGlass = true
		case "--restart":
			value := true
			opt.restart = &value
		case "--no-restart":
			value := false
			opt.restart = &value
		case "-p", "--port":
			value, ok := needValue(&i, inline, name)
			if !ok {
				return opt, nil, 2
			}
			number, err := strconv.Atoi(value)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: --port wants a number\n", Prog)
				return opt, nil, 2
			}
			opt.port = number
		case "--bind":
			value, ok := needValue(&i, inline, name)
			if !ok {
				return opt, nil, 2
			}
			opt.bind = value
		case "--user":
			value, ok := needValue(&i, inline, name)
			if !ok {
				return opt, nil, 2
			}
			opt.user = value
		case "--no-schedule":
			opt.schedule = false
		case "-v", "--verbose":
			opt.verbose = true
		case "-h", "--help":
			opt.help = true
		case "-V", "--version":
			opt.version = true
		default:
			fmt.Fprintf(os.Stderr, "%s: unknown option '%s'\n", Prog, arg)
			return opt, nil, 2
		}
	}

	return opt, positional, -1
}

// parseAt accepts 'now', a unix timestamp, or a local 'YYYY-MM-DD HH:MM[:SS]'.
func parseAt(text string) (int64, bool) {
	if text == "" {
		return 0, false
	}
	if strings.EqualFold(text, "now") {
		return time.Now().Unix(), true
	}
	if len(text) >= 9 {
		if epoch, err := strconv.ParseInt(text, 10, 64); err == nil {
			return epoch, true
		}
	}

	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02T15:04"} {
		if when, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return when.Unix(), true
		}
	}
	return 0, false
}

// changePassword sets the UI login password from the terminal.
func changePassword(cfg *config.Config, user string) int {
	file := passwd.Path(cfg.StateDir())
	record := passwd.Load(file)

	if user == "" && record != nil {
		user = record.User
	}
	if user == "" {
		user = cfg.UI().User
	}
	if user == "" {
		user = passwd.DefaultUser
	}

	// One reader for both lines: a fresh buffered reader per prompt would eat
	// the second line when stdin is a pipe, which is how a script answers.
	reader := bufio.NewReader(os.Stdin)
	password := readPassword(reader, "New password: ")
	again := readPassword(reader, "Repeat password: ")

	if password != again {
		fmt.Fprintf(os.Stderr, "%s: the two passwords are not the same\n", Prog)
		return 2
	}
	if problem := passwd.Problem(user, password); problem != "" {
		fmt.Fprintf(os.Stderr, "%s: %s\n", Prog, problem)
		return 2
	}

	if _, err := passwd.SetPassword(file, user, password); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %s\n", Prog, strings.TrimSpace(err.Error()))
		return 1
	}

	ownStateFile(cfg.StateDir(), file)
	fmt.Printf("password updated for user %s\n", user)
	fmt.Println("the UI accepts it on the next request; no restart needed")
	return 0
}

// readPassword reads one line without echoing it when stdin is a terminal.
func readPassword(reader *bufio.Reader, prompt string) string {
	terminal := false
	if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		terminal = true
	}

	hidden := false
	if terminal {
		fmt.Fprint(os.Stderr, prompt)
		cmd := exec.Command("stty", "-echo")
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if cmd.Run() == nil {
			hidden = true
		}
	}

	line, _ := reader.ReadString('\n')

	if hidden {
		cmd := exec.Command("stty", "echo")
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		_ = cmd.Run()
		fmt.Fprint(os.Stderr, "\n")
	}

	return strings.TrimRight(line, "\r\n")
}

// ownStateFile hands a root-created record to whoever owns the state directory,
// so the service can rewrite it on the next change.
func ownStateFile(dir, file string) {
	if os.Geteuid() != 0 {
		return
	}
	info, err := os.Stat(dir)
	if err != nil {
		return
	}
	_ = os.Chown(file, uidOf(info), gidOf(info))
}

// setProcessName gives the listener the name an admin expects to see.
func setProcessName(name string) {
	handle, err := os.OpenFile("/proc/self/comm", os.O_WRONLY, 0)
	if err != nil {
		return
	}
	_, _ = handle.WriteString(name)
	_ = handle.Close()
}

// assetsDir finds the HTML pages next to the binary, then in the working tree.
func assetsDir() string {
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, candidate := range []string{filepath.Join(dir, "..", "assets"), filepath.Join(dir, "assets")} {
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				return filepath.Clean(candidate)
			}
		}
	}
	return "assets"
}

func usage(code int) {
	handle := os.Stdout
	if code != 0 {
		handle = os.Stderr
	}

	fmt.Fprintf(handle, `%s %s - manager for Percona XtraBackup backup chains

Usage: %s <command> [options]

Commands:
  full              Take a full backup
  inc               Take an incremental backup based on the newest backup
  prepare           Apply the log of a chain (default: newest backup)
  verify            Check a backup and the chain it depends on
  validate          Stage a copy of the chain, prepare it, prove it restores
  restore           Copy a prepared backup back into a datadir
  list              List backups under backup_root
  status            Show the newest backup
  prune             Delete chains beyond the retention policy
  gui               Start the web UI (http://127.0.0.1:8765) with the scheduler
  passwd            Set the web UI login password (hashed, in the state dir)
  rotate-key        Keep the old backup key and write a new one

Options:
  -c, --config PATH    config file (default: ./xtrabackup.json, $XTRACHAIN_CONFIG,
                       or /etc/xtrachain/xtrachain.json)
  -b, --backup NAME    backup name (default: newest)
  -d, --datadir PATH   restore target directory
  -k, --keep N         chains to keep when pruning (default: retention.full_backups)
      --at WHEN        restore point in time: 'now', an epoch, or 'YYYY-MM-DD HH:MM'.
                       The nearest backup is restored; a tie goes to the earlier one.
  -n, --dry-run        print the xtrabackup commands without running them
  -f, --force          allow restore into a non-empty datadir
      --break-glass    run a backup or restore on an unsafe node (administrator
                       override; the node health reasons are still logged)
      --restart        start MySQL again once the files are back (the default
                       when mysql_restart_command is configured)
      --no-restart     copy the data back and leave MySQL stopped
  -y, --yes            delete backups when pruning
  -p, --port N         UI port for `+"`gui`"+` (default: 8765)
      --bind ADDR      UI bind address for `+"`gui`"+` (default: 127.0.0.1)
      --user NAME      UI login name for `+"`passwd`"+` (default: the stored one)
      --no-schedule    run the UI without starting scheduled backups
  -v, --verbose        debug logging
  -h, --help           this help
  -V, --version        version

Typical use:
  %s full                       # nightly full backup
  %s inc                        # incremental since the newest backup
  %s prepare --backup=20261204-020000-full
  %s verify
  %s validate                   # prove the newest chain restores, without touching it
  %s restore --backup=20261204-020000-full --datadir=/var/lib/mysql
  %s restore --at '2026-12-04 20:30' --datadir=/var/lib/mysql-restore
  %s prune --keep=3 --yes
  %s passwd                     # set the web UI password
  %s gui                        # web UI + 15-minute scheduler

xtrachain is the only command; the package installs /usr/bin/xtrachain.
`, Prog, Version, Prog, Prog, Prog, Prog, Prog, Prog, Prog, Prog, Prog, Prog, Prog)
}
