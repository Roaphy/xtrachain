package run

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"

	"github.com/Roaphy/xtrachain/internal/log"
)

// Runner runs commands for one process.
type Runner struct {
	DryRun bool
	Log    *log.Logger

	// Out receives the streamed output of Run. A background job sets it to its
	// log file so the UI can tail the job; the CLI leaves it on stdout.
	Out io.Writer

	// Ctx stops a running command when the job is cancelled.
	Ctx context.Context
}

// New builds a runner; a nil logger is never expected by the callers.
func New(logger *log.Logger, dryRun bool) *Runner {
	return &Runner{DryRun: dryRun, Log: logger}
}

func (r *Runner) out() io.Writer {
	if r.Out != nil {
		return r.Out
	}
	return os.Stdout
}

const safeChars = "_@%+=:,.\\/-"

// commandNameRE limits the executable path to plain path characters. Arguments
// never pass through a shell, but the program name itself must not be arbitrary.
const commandNameRE = `^[A-Za-z0-9_@%+=:,.\/-]+$`

// QuoteArg renders one argument the way a shell would need it, for the log.
func QuoteArg(arg string) string {
	if arg == "" {
		return "''"
	}
	safe := true
	for _, r := range arg {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case strings.ContainsRune(safeChars, r):
		default:
			safe = false
		}
		if !safe {
			break
		}
	}
	if safe {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// Display joins arguments for a log line.
func Display(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = QuoteArg(arg)
	}
	return strings.Join(quoted, " ")
}

// copyEcho is the duplicate progress line xtrabackup writes for every file it
// copies: "Copying ..." then "Done: Copying ...". Keeping only the first halves
// the job log without losing a file.
const copyEcho = "[Xtrabackup] Done: Copying "

// Run executes argv and streams its output, one line per file. Both streams
// share one pipe so they keep their order and every line is filtered.
func (r *Runner) Run(argv ...string) int {
	if len(argv) == 0 {
		return 255
	}
	r.Log.Info("$ " + Display(argv))
	if r.DryRun {
		return 0
	}

	pipe, cmd, status := r.start(argv)
	if pipe == nil {
		return status
	}

	out := bufio.NewWriter(r.out())
	scan(pipe, func(line string) {
		if strings.Contains(line, copyEcho) {
			return
		}
		_, _ = out.WriteString(line + "\n")
		out.Flush() // the UI tails this log while the job runs
	})
	pipe.Close()
	out.Flush()

	return r.wait(argv[0], cmd)
}

// Capture executes argv and returns its output lines with the exit status.
// xtrabackup writes --version, and most progress, to stderr, so both streams
// are captured.
func (r *Runner) Capture(argv ...string) ([]string, int) {
	if len(argv) == 0 {
		return nil, 255
	}
	r.Log.Debug("$ " + Display(argv))
	if r.DryRun {
		return nil, 0
	}

	pipe, cmd, status := r.start(argv)
	if pipe == nil {
		return nil, status
	}

	var lines []string
	scan(pipe, func(line string) { lines = append(lines, line) })
	pipe.Close()

	return lines, r.wait(argv[0], cmd)
}

// scan feeds every line of the pipe to keep, without the trailing newline.
func scan(pipe *os.File, keep func(string)) {
	scanner := bufio.NewScanner(pipe)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		keep(scanner.Text())
	}
}

// start launches the command with both streams on one pipe. The status is
// non-zero only when the command could not be started at all.
func (r *Runner) start(argv []string) (*os.File, *exec.Cmd, int) {
	if len(argv) == 0 {
		r.Log.Errorf("refusing to run an empty command")
		return nil, nil, 255
	}
	matched, _ := regexp.MatchString(commandNameRE, argv[0])
	if !matched {
		r.Log.Errorf("refusing to run a command with an unsafe name: %q", argv[0])
		return nil, nil, 255
	}
	read, write, err := os.Pipe()
	if err != nil {
		r.Log.Errorf("could not run %s: %v", argv[0], err)
		return nil, nil, 255
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = write
	cmd.Stderr = write

	if err := cmd.Start(); err != nil {
		write.Close()
		read.Close()
		r.Log.Errorf("could not run %s: %v", argv[0], err)
		return nil, nil, 255
	}
	write.Close()

	// A cancelled job must not leave xtrabackup running for an hour.
	if r.Ctx != nil {
		go func(ctx context.Context, process *os.Process) {
			<-ctx.Done()
			if process != nil {
				_ = process.Kill()
			}
		}(r.Ctx, cmd.Process)
	}

	return read, cmd, 0
}

// wait reaps the command and maps its status to an exit code.
func (r *Runner) wait(name string, cmd *exec.Cmd) int {
	if cmd == nil {
		return 255
	}

	err := cmd.Wait()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			r.Log.Errorf("%s was killed by signal %d", name, int(status.Signal()))
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	return 255
}
