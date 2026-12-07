// Package log writes the same leveled, timestamped lines the Perl version
// wrote: console plus an optional file.
package log

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Level int

const (
	Debug Level = iota
	Info
	Warn
	Error
)

var names = map[Level]string{
	Debug: "debug",
	Info:  "info",
	Warn:  "warn",
	Error: "error",
}

// Logger writes every line to the file (when one is set) and to the console:
// debug and info to stdout, warn and error to stderr.
type Logger struct {
	mu    sync.Mutex
	level Level
	file  string
	fh    *os.File
	out   io.Writer
	err   io.Writer
}

func New(file string, verbose bool) *Logger {
	l := &Logger{level: Info, file: file, out: os.Stdout, err: os.Stderr}
	if verbose {
		l.level = Debug
	}
	return l
}

// SetOutput redirects the console half; tests use it to capture lines.
func (l *Logger) SetOutput(out, errOut io.Writer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.out = out
	l.err = errOut
}

func (l *Logger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fh != nil {
		_ = l.fh.Close()
		l.fh = nil
	}
}

func (l *Logger) handle() *os.File {
	if l.fh != nil {
		return l.fh
	}
	if l.file == "" {
		return nil
	}

	dir := filepath.Dir(l.file)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "cannot write log file %s: %v\n", l.file, err)
		return nil
	}
	fh, err := os.OpenFile(l.file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot write log file %s: %v\n", l.file, err)
		return nil
	}
	_ = fh.Chmod(0o640) // best effort: the file may live somewhere we do not own
	l.fh = fh
	return fh
}

func (l *Logger) log(level Level, message string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if level < l.level {
		return
	}

	line := fmt.Sprintf("%s [%-5s] %s\n",
		time.Now().Format("2006-01-02 15:04:05"), names[level],
		strings.TrimRight(message, "\r\n"))

	if fh := l.handle(); fh != nil {
		_, _ = io.WriteString(fh, line)
	}

	if level <= Info {
		_, _ = io.WriteString(l.out, line)
	} else {
		_, _ = io.WriteString(l.err, line)
	}
}

func (l *Logger) Debugf(format string, args ...any) { l.log(Debug, fmt.Sprintf(format, args...)) }
func (l *Logger) Infof(format string, args ...any)  { l.log(Info, fmt.Sprintf(format, args...)) }
func (l *Logger) Warnf(format string, args ...any)  { l.log(Warn, fmt.Sprintf(format, args...)) }
func (l *Logger) Errorf(format string, args ...any) { l.log(Error, fmt.Sprintf(format, args...)) }

func (l *Logger) Debug(message string) { l.log(Debug, message) }
func (l *Logger) Info(message string)  { l.log(Info, message) }
func (l *Logger) Warn(message string)  { l.log(Warn, message) }
func (l *Logger) Error(message string) { l.log(Error, message) }
