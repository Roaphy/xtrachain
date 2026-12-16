package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Socket is the MySQL unix socket xtrabackup connects to: the configured value,
// then the one the host's my.cnf names, then the usual places. xtrabackup's own
// default is wrong on a host whose datadir is elsewhere, and the only thing it
// then prints is that the file is missing.
func (c *Config) Socket() string {
	if socket := c.str("socket"); socket != "" {
		if strings.HasPrefix(socket, "/") {
			return filepath.Clean("/" + socket)
		}
		return CleanPath(socket)
	}
	if configured := c.socketFromDefaults(); configured != "" {
		return configured
	}

	candidates := make([]string, 0, 4)
	if datadir := c.Datadir(); datadir != "" {
		candidates = append(candidates, filepath.Join(datadir, "mysql.sock"))
	}
	candidates = append(candidates,
		"/var/run/mysqld/mysqld.sock", "/var/lib/mysql/mysql.sock", "/tmp/mysql.sock")

	for _, guess := range candidates {
		if isSocket(guess) {
			return guess
		}
	}
	return ""
}

// SocketSet is true only when the operator typed a socket; empty means the
// socket is found, so the form can show what that resolves to as a hint.
func (c *Config) SocketSet() bool { return c.str("socket") != "" }

// socketFromDefaults reads the option file xtrabackup is already told to read,
// so a my.cnf with socket=/data/mysql/mysql.sock is honoured without repeating
// it. [mysqld] wins over [client], matching how the server reads the file.
func (c *Config) socketFromDefaults() string {
	file := CleanPath(c.DefaultsFile())
	if file == "" || !isFile(file) {
		return ""
	}

	fh, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer fh.Close()

	found := map[string]string{}
	section := ""

	scanner := bufio.NewScanner(fh)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if index := strings.IndexAny(line, "#;"); index >= 0 {
			line = line[:index]
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if name, ok := headerName(line); ok {
			section = strings.ToLower(name)
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "socket" {
			continue
		}
		value = strings.TrimSpace(value)
		value = strings.TrimPrefix(value, `"`)
		value = strings.TrimPrefix(value, "'")
		value = strings.TrimSuffix(value, `"`)
		value = strings.TrimSuffix(value, "'")
		if value == "" || !strings.HasPrefix(value, "/") {
			continue
		}
		if _, seen := found[section]; !seen {
			found[section] = value
		}
	}

	for _, name := range []string{"mysqld", "client", "xtrabackup", "sclient"} {
		if value := found[name]; value != "" {
			return value
		}
	}
	return ""
}

// headerName reads a "[section]" line.
func headerName(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 2 || trimmed[0] != '[' {
		return "", false
	}
	end := strings.IndexByte(trimmed, ']')
	if end < 2 {
		return "", false
	}
	return strings.TrimSpace(trimmed[1:end]), true
}

// CleanPath spells a path one way: no doubled separator and no trailing one,
// while "/" stays "/". These settings name directories and files, so the tidied
// path is the same one.
func CleanPath(path string) string {
	if path == "" {
		return path
	}
	// Keep a leading ".." for relative paths: filepath.Clean would remove it
	// when the path is rooted. Normal configured paths are absolute.
	if path == ".." || strings.HasPrefix(path, "../") || strings.HasPrefix(path, `..\`) {
		return filepath.Clean(path)
	}
	// Rooting the path before Clean makes the result safe against traversal
	// and normalizes doubled separators and trailing slashes in one step.
	clean := filepath.Clean("/" + path)
	if filepath.IsAbs(path) {
		if filepath.VolumeName(path) != "" {
			return filepath.Clean(path)
		}
		return clean
	}
	clean = strings.TrimLeft(clean, `/\`)
	if clean == "" {
		return "."
	}
	return clean
}

// CopyState copies the state directory -- job history and the UI password --
// when a config change moves it, instead of the service starting again with an
// empty directory and a default admin/admin login. The copy leaves the old
// directory in place, so a config that then fails to save can be put back.
func CopyState(from, to string) error {
	if strings.HasPrefix(from, "/") {
		from = filepath.Clean("/" + from)
	} else {
		from = CleanPath(from)
	}
	if strings.HasPrefix(to, "/") {
		to = filepath.Clean("/" + to)
	} else {
		to = CleanPath(to)
	}
	if from == "" || to == "" {
		return errors.New("both state directories are required")
	}
	fromAbs, err := filepath.Abs(from)
	if err != nil {
		return err
	}
	toAbs, err := filepath.Abs(to)
	if err != nil {
		return err
	}
	if fromAbs == toAbs {
		return errors.New("the state directory is already there")
	}
	if !exists(from) {
		return fmt.Errorf("%s does not exist", from)
	}
	if exists(to) {
		return fmt.Errorf("the state directory %s already exists; move %s there yourself", to, from)
	}

	if err := copyAny(from, to); err != nil {
		_ = os.RemoveAll(to) // a half copy is no state at all
		return err
	}
	return nil
}

// RemoveState deletes a state directory and everything in it.
func RemoveState(dir string) error {
	if strings.HasPrefix(dir, "/") {
		dir = filepath.Clean("/" + dir)
	} else {
		dir = CleanPath(dir)
	}
	if dir == "" || !exists(dir) {
		return nil
	}
	return os.RemoveAll(dir)
}

// MigrateState copies and then deletes, for callers with nothing else to undo.
func MigrateState(from, to string) error {
	if err := CopyState(from, to); err != nil {
		return err
	}
	return RemoveState(from)
}

func copyAny(source, target string) error {
	info, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", source, err)
	}

	if info.IsDir() {
		if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return fmt.Errorf("cannot read %s: %w", source, err)
		}
		for _, entry := range entries {
			if err := copyAny(filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}

	if err := copyFile(source, target); err != nil {
		return err
	}
	return os.Chmod(target, info.Mode().Perm())
}

func copyFile(source, target string) error {
	body, err := os.ReadFile(source)
	if err != nil {
		return fmt.Errorf("cannot copy %s to %s: %w", source, target, err)
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := os.WriteFile(target, body, info.Mode().Perm()); err != nil {
		return fmt.Errorf("cannot copy %s to %s: %w", source, target, err)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isSocket(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}
