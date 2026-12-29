// Package config loads and validates the manager's JSON configuration.
//
// The file format is the one the Perl version read and wrote, including the
// unknown keys an older or newer version may have left in it: the data is kept
// as a decoded JSON object and only the validated settings are typed.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Roaphy/xtrachain/internal/crypto"
)

// DefaultPaths is searched when neither --config nor XTRACHAIN_CONFIG names a
// file; the first one that exists wins, and the first is named in the error.
var DefaultPaths = []string{"xtrabackup.json", "/etc/xtrachain/xtrachain.json"}

const DefaultPort = 8765

type Config struct {
	data map[string]any
	path string

	encryptKey       string
	encryptKeyLoaded bool

	password       string
	passwordLoaded bool
	passwordOK     bool
}

// UISettings is the ui block with its defaults applied.
type UISettings struct {
	Bind          string
	Port          int
	Auth          bool
	User          string
	AuthTokenHash string
	Hosts         []string
}

// ScheduleSettings is the schedule block with its defaults applied.
type ScheduleSettings struct {
	Enabled         bool
	IncEveryMinutes int64
	FullEveryDays   int64
}

func Load(path string) (*Config, error) {
	if path == "" {
		path = os.Getenv("XTRACHAIN_CONFIG")
	}
	if path == "" {
		path = DefaultPaths[0]
		for _, candidate := range DefaultPaths {
			if isFile(candidate) {
				path = candidate
				break
			}
		}
	}
	if !isFile(path) {
		return nil, fmt.Errorf("config file not found: %s", path)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var decoded any
	if decodeErr := decoder.Decode(&decoded); decodeErr != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", path, decodeErr)
	}
	data, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must contain a JSON object", path)
	}

	cfg, err := New(data, path)
	if err != nil {
		return nil, err
	}
	if cfg.migrateAuthToken() {
		// A read-only config may refuse the write; the hash is already in
		// memory, so this run no longer compares the plaintext token.
		_ = cfg.Save()
	}
	return cfg, nil
}

func New(data map[string]any, path string) (*Config, error) {
	cfg := &Config{data: data, path: path}

	if cfg.str("backup_root") == "" {
		return nil, errors.New("backup_root is required in the config")
	}

	// A path typed with a trailing slash or a doubled one is the same directory,
	// so store it once, cleaned: otherwise "<root>/" makes the directories
	// derived from it disagree ("<root>//.stage").
	for _, key := range []string{"backup_root", "datadir", "defaults_file", "log_file",
		"socket", "encrypt_key_file", "password_key_file", "stage_root", "state_dir"} {
		if value, ok := data[key].(string); ok && value != "" {
			if strings.HasPrefix(value, "/") {
				data[key] = filepath.Clean("/" + value)
			} else {
				data[key] = CleanPath(value)
			}
		}
	}
	if roots, ok := data["restore_roots"].([]any); ok {
		for i, value := range roots {
			if root, ok := value.(string); ok && root != "" {
				if strings.HasPrefix(root, "/") {
					roots[i] = filepath.Clean("/" + root)
				} else {
					roots[i] = CleanPath(root)
				}
			}
		}
	}

	if cfg.str("xtrabackup_bin") == "" {
		data["xtrabackup_bin"] = "auto"
	}
	for _, key := range []string{"datadir", "defaults_file", "user", "log_file", "compress", "encrypt", "encrypt_key_file"} {
		if value, ok := data[key]; !ok || value == nil {
			data[key] = ""
		}
	}

	if value, ok := data["parallel"]; ok && value != nil {
		if _, ok := wholeNumber(value); !ok {
			return nil, errors.New("parallel must be a whole number")
		}
	}

	// Both settings end up on xtrabackup's command line, so only the documented
	// values are accepted: a typo has to fail the save, not a backup later on.
	compress := strings.ToLower(cfg.str("compress"))
	if compress == "" {
		compress = "none"
	}
	// XtraBackup 8.0 removed quicklz, and the old README offered it: a config
	// that still carries it moves to zstd instead of refusing to start.
	if compress == "quicklz" {
		compress = "zstd"
	}
	switch compress {
	case "none", "zstd", "lz4":
	default:
		return nil, errors.New("compress must be one of none, zstd or lz4")
	}
	data["compress"] = compress

	algorithm := strings.ToLower(cfg.str("encrypt"))
	if algorithm == "" {
		algorithm = "none"
	}
	if algorithm != "none" {
		algorithm = strings.ToUpper(algorithm)
	}
	switch algorithm {
	case "none", "AES128", "AES192", "AES256":
	default:
		return nil, errors.New("encrypt must be one of none, AES128, AES192 or AES256")
	}
	data["encrypt"] = algorithm

	// When this host is a replica, xtrabackup must be told --slave-info, or the
	// backup cannot be pointed at a new primary. The default is to look, not to
	// trust: a machine that stops being a replica must stop passing the flag.
	replica := strings.ToLower(cfg.str("replica"))
	if replica == "" {
		replica = "auto"
	}
	switch replica {
	case "auto", "on", "off":
	default:
		return nil, errors.New("replica must be one of auto, on or off")
	}
	data["replica"] = replica

	if err := stringList(data, "extra_args"); err != nil {
		return nil, err
	}
	if err := stringList(data, "mysql_restart_command"); err != nil {
		return nil, err
	}

	// Where a restore may write. A restore copies a whole datadir, so an
	// unbounded target is one typo away from overwriting the system.
	if roots, ok := data["restore_roots"]; ok && roots != nil {
		list, ok := roots.([]any)
		if !ok {
			return nil, errors.New("restore_roots must be a list of absolute paths")
		}
		for _, value := range list {
			root, ok := value.(string)
			if !ok || root == "" || !filepath.IsAbs(root) {
				return nil, errors.New("restore_roots must be a list of absolute paths")
			}
		}
	}

	if retention, ok := data["retention"]; ok && retention != nil {
		block, ok := retention.(map[string]any)
		if !ok {
			return nil, errors.New("retention must be an object")
		}
		keys := make([]string, 0, len(block))
		for key := range block {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			value, ok := wholeNumber(block[key])
			if !ok {
				return nil, fmt.Errorf("retention.%s must be a whole number", key)
			}
			// 0 is not a policy: it would delete the chain that was just made.
			if value < 1 {
				return nil, fmt.Errorf("retention.%s must be at least 1", key)
			}
		}
	} else {
		data["retention"] = map[string]any{}
	}

	// Node health guardrail before a backup or restore. Every threshold is a
	// whole number of bytes or seconds, and 0 turns that rule off.
	if health, ok := data["health"]; ok && health != nil {
		block, ok := health.(map[string]any)
		if !ok {
			return nil, errors.New("health must be an object")
		}
		if enabled, present := block["enabled"]; present && enabled != nil && !isBoolOrFlag(enabled) {
			return nil, errors.New("health.enabled must be true or false")
		}
		for _, key := range []string{"min_free_bytes", "max_replication_lag_seconds"} {
			if value, present := block[key]; present && value != nil {
				if _, ok := wholeNumber(value); !ok {
					return nil, fmt.Errorf("health.%s must be a whole number", key)
				}
			}
		}
	}

	if schedule, ok := data["schedule"]; ok && schedule != nil {
		block, ok := schedule.(map[string]any)
		if !ok {
			return nil, errors.New("schedule must be an object")
		}
		for _, key := range []string{"inc_every_minutes", "full_every_days"} {
			value, present := block[key]
			if !present || value == nil {
				continue
			}
			if _, ok := wholeNumber(value); !ok {
				return nil, fmt.Errorf("schedule.%s must be a whole number", key)
			}
		}
	}

	if ui, ok := data["ui"]; ok && ui != nil {
		block, ok := ui.(map[string]any)
		if !ok {
			return nil, errors.New("ui must be an object")
		}
		if bind, present := block["bind"]; present && bind != nil {
			if _, ok := bind.(string); !ok {
				return nil, errors.New("ui.bind must be a string")
			}
		}
		if port, present := block["port"]; present && port != nil {
			number, ok := wholeNumber(port)
			if !ok || number < 1 || number > 65535 {
				return nil, errors.New("ui.port must be a number between 1 and 65535")
			}
		}
		for _, key := range []string{"user", "auth_token", "auth_token_hash"} {
			if value, present := block[key]; present && value != nil {
				if _, ok := value.(string); !ok {
					return nil, fmt.Errorf("ui.%s must be a string", key)
				}
			}
		}
		if value, present := block["auth_token_hash"].(string); present && value != "" && !validTokenHash(value) {
			return nil, errors.New("ui.auth_token_hash must be a SHA-256 hex digest")
		}
		if hosts, present := block["hosts"]; present && hosts != nil {
			list, ok := hosts.([]any)
			if !ok {
				return nil, errors.New("ui.hosts must be a list of names")
			}
			for _, value := range list {
				host, ok := value.(string)
				if !ok || host == "" {
					return nil, errors.New("ui.hosts must be a list of names")
				}
			}
		}
		if auth, present := block["auth"]; present && auth != nil {
			if !isBoolOrFlag(auth) {
				return nil, errors.New("ui.auth must be true or false")
			}
		}
	}

	for _, key := range []string{"stage_root", "state_dir", "socket", "password_enc", "password_key_file", "datadir_owner"} {
		if value, present := data[key]; present && value != nil {
			if _, ok := value.(string); !ok {
				return nil, fmt.Errorf("%s must be a string", key)
			}
		}
	}

	// The documented format uses 1/0 here, and the Perl version refused a JSON
	// boolean; accept both, so a config written by either version loads.
	if value, present := data["restore_backup"]; present && value != nil {
		if !isBoolOrFlag(value) {
			return nil, errors.New("restore_backup must be true or false")
		}
	}

	// A value that is just the default is not a choice. Storing it would stop
	// the stage and state directories following backup_root when that changes.
	if root := cfg.str("backup_root"); root != "" {
		for _, pair := range [][2]string{{"stage_root", ".stage"}, {"state_dir", ".xtrachain"}} {
			if value, ok := data[pair[0]].(string); ok && value != "" && value == filepath.Join(root, pair[1]) {
				delete(data, pair[0])
			}
		}
	}

	return cfg, nil
}

func stringList(data map[string]any, key string) error {
	value, ok := data[key]
	if !ok || value == nil {
		data[key] = []any{}
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		return fmt.Errorf("%s must be a list of strings", key)
	}
	for _, item := range list {
		if _, ok := item.(string); !ok {
			return fmt.Errorf("%s must be a list of strings", key)
		}
	}
	return nil
}

// wholeNumber matches the Perl check \A\d+\z: a non-negative integer, whether
// the JSON held a number or a quoted one.
func wholeNumber(value any) (int64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseInt(number.String(), 10, 64)
		if err != nil || parsed < 0 {
			return 0, false
		}
		return parsed, true
	case float64:
		if number < 0 || number != math.Trunc(number) {
			return 0, false
		}
		return int64(number), true
	case int:
		if number < 0 {
			return 0, false
		}
		return int64(number), true
	case int64:
		if number < 0 {
			return 0, false
		}
		return number, true
	case string:
		if number == "" {
			return 0, false
		}
		for _, char := range number {
			if char < '0' || char > '9' {
				return 0, false
			}
		}
		parsed, err := strconv.ParseInt(number, 10, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

func (c *Config) str(key string) string {
	value, ok := c.data[key].(string)
	if !ok {
		return ""
	}
	return value
}

// Raw returns the decoded config, for the UI form and for settings this
// package has no typed accessor for yet.
func (c *Config) Raw() map[string]any { return c.data }

func (c *Config) Path() string          { return c.path }
func (c *Config) XtrabackupBin() string { return c.str("xtrabackup_bin") }

func (c *Config) BackupRoot() string {
	value := c.str("backup_root")
	if strings.HasPrefix(value, "/") {
		return filepath.Clean("/" + value)
	}
	return CleanPath(value)
}

func (c *Config) Datadir() string {
	value := c.str("datadir")
	if strings.HasPrefix(value, "/") {
		return filepath.Clean("/" + value)
	}
	return CleanPath(value)
}

func (c *Config) DefaultsFile() string {
	value := c.str("defaults_file")
	if strings.HasPrefix(value, "/") {
		return filepath.Clean("/" + value)
	}
	return CleanPath(value)
}

func (c *Config) User() string { return c.str("user") }

func (c *Config) LogFile() string {
	value := c.str("log_file")
	if strings.HasPrefix(value, "/") {
		return filepath.Clean("/" + value)
	}
	return CleanPath(value)
}
func (c *Config) Compress() string { return c.str("compress") }
func (c *Config) Encrypt() string  { return c.str("encrypt") }

// DatadirOwner is the ownership handed to the restored datadir, e.g.
// "mysql:mysql".
func (c *Config) DatadirOwner() string { return c.str("datadir_owner") }

// ReplicaMode is when to pass --slave-info: "auto" (the default) looks for a
// replica channel on this host, "on" always passes it and "off" never does.
func (c *Config) ReplicaMode() string {
	switch mode := strings.ToLower(c.str("replica")); mode {
	case "on", "off":
		return mode
	}
	return "auto"
}

// MysqlRestartCommand is how the manager may restart the database after a
// restore: an argv list, never a shell string.
func (c *Config) MysqlRestartCommand() []string { return c.strings("mysql_restart_command") }

func (c *Config) ExtraArgs() []string { return c.strings("extra_args") }

func (c *Config) strings(key string) []string {
	list, ok := c.data[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// Parallel is the worker count handed to xtrabackup; unset reports false.
func (c *Config) Parallel() (int64, bool) {
	value, ok := c.data["parallel"]
	if !ok || value == nil {
		return 0, false
	}
	return wholeNumber(value)
}

// RestoreRoots are the directories a restore may write to. Unset, the parent
// of the datadir is the only root, so a restore stays where the operator
// already pointed the tool.
func (c *Config) RestoreRoots() []string {
	if roots, ok := c.data["restore_roots"].([]any); ok {
		out := make([]string, 0, len(roots))
		for _, item := range roots {
			if text, ok := item.(string); ok {
				if strings.HasPrefix(text, "/") {
					out = append(out, filepath.Clean("/"+text))
				} else {
					out = append(out, CleanPath(text))
				}
			}
		}
		return out
	}

	datadir := c.Datadir()
	if datadir == "" {
		return nil
	}
	parent := filepath.Dir(datadir)
	if parent == "" || parent == datadir || parent == "/" {
		return nil
	}
	return []string{parent}
}

func (c *Config) Retention() map[string]int64 {
	block, ok := c.data["retention"].(map[string]any)
	if !ok {
		return map[string]int64{}
	}
	out := make(map[string]int64, len(block))
	for key, value := range block {
		if number, ok := wholeNumber(value); ok {
			out[key] = number
		}
	}
	return out
}

// KeepFull is the default retention: the seven newest full chains.
func (c *Config) KeepFull() int64 {
	if keep, ok := c.Retention()["full_backups"]; ok {
		return keep
	}
	return 7
}

// MaxAgeDays is the age limit for a chain, independent of the count above.
func (c *Config) MaxAgeDays() int64 {
	if days, ok := c.Retention()["max_age_days"]; ok && days > 0 {
		return days
	}
	return 30
}

// HealthSettings are the node health guardrail settings with defaults applied.
type HealthSettings struct {
	Enabled                  bool
	MinFreeBytes             int64
	MaxReplicationLagSeconds int64
}

// Health reads the health block. The gate is on by default: a backup or a
// restore refuses an unsafe node unless an administrator uses the break-glass
// override. A threshold of 0 turns that rule off.
func (c *Config) Health() HealthSettings {
	settings := HealthSettings{Enabled: true, MinFreeBytes: 1 << 30, MaxReplicationLagSeconds: 300}
	block, ok := c.data["health"].(map[string]any)
	if !ok {
		return settings
	}
	settings.Enabled = flagValue(block["enabled"], true)
	if value, ok := wholeNumber(block["min_free_bytes"]); ok {
		settings.MinFreeBytes = value
	}
	if value, ok := wholeNumber(block["max_replication_lag_seconds"]); ok {
		settings.MaxReplicationLagSeconds = value
	}
	return settings
}

func (c *Config) Schedule() ScheduleSettings {
	settings := ScheduleSettings{IncEveryMinutes: 15, FullEveryDays: 7}
	block, ok := c.data["schedule"].(map[string]any)
	if !ok {
		return settings
	}
	// A config saved from the UI carries 0/1; a hand-written one may carry true.
	settings.Enabled = flagValue(block["enabled"], false)
	if minutes, ok := wholeNumber(block["inc_every_minutes"]); ok {
		settings.IncEveryMinutes = minutes
	}
	if days, ok := wholeNumber(block["full_every_days"]); ok {
		settings.FullEveryDays = days
	}
	return settings
}

func (c *Config) UI() UISettings {
	settings := UISettings{Bind: "127.0.0.1", Port: DefaultPort, Auth: true, User: "admin"}

	block, ok := c.data["ui"].(map[string]any)
	if !ok {
		return settings
	}
	if bind, ok := block["bind"].(string); ok && bind != "" {
		settings.Bind = bind
	}
	if port, ok := wholeNumber(block["port"]); ok && port > 0 && port <= 65535 {
		settings.Port = int(port)
	}
	// On by default: the UI can restore over a live datadir, so it is not a
	// page that may be left open to whoever can reach the port. A saved config
	// carries 0/1, a hand-written one may carry false.
	settings.Auth = flagValue(block["auth"], true)
	if user, ok := block["user"].(string); ok && user != "" {
		settings.User = user
	}
	if hash, ok := block["auth_token_hash"].(string); ok && hash != "" {
		settings.AuthTokenHash = normalizeTokenHash(hash)
	}
	// An old plaintext token still works, but only as a hash in memory. Load
	// and Save replace it in the file; this fallback covers New callers.
	if token, ok := block["auth_token"].(string); ok && token != "" && settings.AuthTokenHash == "" {
		if validTokenHash(token) {
			settings.AuthTokenHash = normalizeTokenHash(token)
		} else {
			settings.AuthTokenHash = tokenHash(token)
		}
	}
	if hosts, ok := block["hosts"].([]any); ok {
		for _, item := range hosts {
			if host, ok := item.(string); ok {
				settings.Hosts = append(settings.Hosts, host)
			}
		}
	}
	return settings
}

func (c *Config) StageRoot() string {
	if root := c.str("stage_root"); root != "" {
		if strings.HasPrefix(root, "/") {
			return filepath.Clean("/" + root)
		}
		return CleanPath(root)
	}
	return filepath.Join(c.BackupRoot(), ".stage")
}

// StageRootSet is true only when the operator chose a staging directory, so
// the default keeps following backup_root.
func (c *Config) StageRootSet() bool { return c.str("stage_root") != "" }

func (c *Config) StateDir() string {
	if dir := c.str("state_dir"); dir != "" {
		if strings.HasPrefix(dir, "/") {
			return filepath.Clean("/" + dir)
		}
		return CleanPath(dir)
	}
	return filepath.Join(c.BackupRoot(), ".xtrachain")
}

// EncryptKeyFile is where the backup encryption key lives: beside the config by
// default. A full backup and every increment of it are read with this one file.
func (c *Config) EncryptKeyFile() string {
	if file := c.str("encrypt_key_file"); file != "" {
		if strings.HasPrefix(file, "/") {
			return filepath.Clean("/" + file)
		}
		return CleanPath(file)
	}
	return filepath.Join(filepath.Dir(c.path), "xtrachain-backup.key")
}

func (c *Config) EncryptKeyLength() (int, error) {
	switch c.Encrypt() {
	case "AES128":
		return 16, nil
	case "AES192":
		return 24, nil
	case "AES256":
		return 32, nil
	}
	algorithm := c.Encrypt()
	if algorithm == "" {
		algorithm = "?"
	}
	return 0, fmt.Errorf("cannot use encrypt=%s: no key length is known for it", algorithm)
}

// EncryptKey reads the key, creating it on first use. A key that is not exactly
// the algorithm's length is refused: a short one silently breaks every backup.
func (c *Config) EncryptKey() (string, error) {
	if c.encryptKeyLoaded {
		return c.encryptKey, nil
	}

	algorithm := c.Encrypt()
	if algorithm == "" || algorithm == "none" {
		return "", errors.New("encryption is off, so there is no backup key")
	}

	want, err := c.EncryptKeyLength()
	if err != nil {
		return "", err
	}
	file := c.EncryptKeyFile()

	if !exists(file) {
		if writeErr := writeEncryptKey(file, want); writeErr != nil {
			return "", writeErr
		}
	}
	if !isFile(file) {
		return "", fmt.Errorf("the backup encryption key file %s does not exist; create it with\n  openssl rand -hex %d > '%s'   # then chmod 600 '%s'",
			file, want, file, file)
	}

	raw, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("cannot read the backup encryption key file %s: %w", file, err)
	}
	key := strings.TrimRight(string(raw), "\r\n")
	if len(key) != want {
		return "", fmt.Errorf("the backup encryption key file %s holds %d characters, but %s needs exactly %d;\nuse another file (encrypt_key_file) or restore this one -- changing it makes the encrypted backups unreadable",
			file, len(key), algorithm, want)
	}

	c.encryptKey = key
	c.encryptKeyLoaded = true
	return key, nil
}

// writeEncryptKey makes a fresh key: one line of printable text, one character
// per byte of entropy, so it can be copied by hand.
func writeEncryptKey(file string, want int) error {
	raw, err := crypto.RandomBytes(128)
	if err != nil {
		return fmt.Errorf("cannot read random bytes to create the backup key: %w", err)
	}
	if len(raw) < want {
		return errors.New("cannot read random bytes to create the backup key")
	}

	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	var key strings.Builder
	for _, byteValue := range raw[:want] {
		key.WriteByte(alphabet[int(byteValue)%len(alphabet)])
	}

	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, []byte(key.String()), 0o600); err != nil {
		return fmt.Errorf("cannot write %s: %w", tmp, err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		return fmt.Errorf("cannot replace %s: %w", file, err)
	}
	return nil
}

// EncryptKeyStoreDir holds the keys that older backups were written with,
// named by the SHA-256 id of the key, so replacing the key file does not make
// them unreadable. It sits beside the key file and is readable only by the
// service account.
func (c *Config) EncryptKeyStoreDir() string { return c.EncryptKeyFile() + ".d" }

func encryptKeyID(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// StoreEncryptKey copies the current key into the store and returns its id.
// TuningArgs calls it before a backup starts, so the key that backup uses is
// kept even if the operator rotates it later.
func (c *Config) StoreEncryptKey() (string, error) {
	if _, err := c.EncryptKey(); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(c.EncryptKeyFile())
	if err != nil {
		return "", fmt.Errorf("cannot read the backup encryption key file %s: %w", c.EncryptKeyFile(), err)
	}
	return c.storeEncryptKey(raw)
}

func (c *Config) storeEncryptKey(raw []byte) (string, error) {
	id := encryptKeyID(raw)
	dir := c.EncryptKeyStoreDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("cannot create the backup key store %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("cannot set the backup key store %s to 0700: %w", dir, err)
	}

	file := filepath.Join(dir, id)
	if isFile(file) {
		return id, nil
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return "", fmt.Errorf("cannot write %s: %w", tmp, err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, file); err != nil {
		return "", fmt.Errorf("cannot replace %s: %w", file, err)
	}
	return id, nil
}

// EncryptKeyID is the id of the key now in the key file.
func (c *Config) EncryptKeyID() (string, error) {
	if _, err := c.EncryptKey(); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(c.EncryptKeyFile())
	if err != nil {
		return "", fmt.Errorf("cannot read the backup encryption key file %s: %w", c.EncryptKeyFile(), err)
	}
	return encryptKeyID(raw), nil
}

// StoredEncryptKey returns the stored key file for id, or "".
func (c *Config) StoredEncryptKey(id string) string {
	if len(id) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(id); err != nil {
		return ""
	}
	file := filepath.Join(c.EncryptKeyStoreDir(), strings.ToLower(id))
	if isFile(file) {
		return file
	}
	return ""
}

// RotateEncryptKey keeps the old key in the store, then writes a new key of the
// same length to the key file. Old backups name the old id, so they still open.
func (c *Config) RotateEncryptKey() (string, string, error) {
	algorithm := c.Encrypt()
	if algorithm == "" || algorithm == "none" {
		return "", "", errors.New("encryption is off, so there is no backup key to rotate")
	}
	want, err := c.EncryptKeyLength()
	if err != nil {
		return "", "", err
	}

	oldID, err := c.StoreEncryptKey()
	if err != nil {
		return "", "", err
	}
	if writeErr := writeEncryptKey(c.EncryptKeyFile(), want); writeErr != nil {
		return "", "", writeErr
	}
	c.encryptKeyLoaded = false
	c.encryptKey = ""

	newID, err := c.StoreEncryptKey()
	if err != nil {
		return "", "", err
	}
	return oldID, newID, nil
}

func (c *Config) PasswordKeyFile() string {
	if file := c.str("password_key_file"); file != "" {
		if strings.HasPrefix(file, "/") {
			return filepath.Clean("/" + file)
		}
		return CleanPath(file)
	}
	return filepath.Join(filepath.Dir(c.path), "xtrachain.key")
}

func (c *Config) PasswordSet() bool { return c.str("password_enc") != "" }

// PasswordScheme names the encryption scheme of the stored password, or ""
// when no password is stored.
func (c *Config) PasswordScheme() string {
	return crypto.Scheme(c.str("password_enc"))
}

// Password is the stored password, decrypted on demand and never written in
// clear anywhere. A ciphertext that cannot be read reports false and warns,
// which is what the Perl version did.
func (c *Config) Password() (string, bool) {
	if c.passwordLoaded {
		return c.password, c.passwordOK
	}
	c.passwordLoaded = true

	if !c.PasswordSet() {
		return "", false
	}
	plain, err := crypto.Decrypt(c.str("password_enc"), c.PasswordKeyFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not decrypt the stored MySQL password: %s\n", err)
		return "", false
	}
	c.password = plain
	c.passwordOK = true
	return plain, true
}

// SetPassword encrypts and remembers a new password; it does not save the file
// by itself.
func (c *Config) SetPassword(plain, keyfile string) error {
	if keyfile == "" {
		keyfile = c.PasswordKeyFile()
	}
	blob, err := crypto.Encrypt(plain, keyfile)
	if err != nil {
		return err
	}
	c.data["password_enc"] = blob
	c.data["password_key_file"] = keyfile
	c.password = plain
	c.passwordLoaded = true
	c.passwordOK = true
	return nil
}

func (c *Config) ClearPassword() {
	delete(c.data, "password_enc")
	c.password = ""
	c.passwordLoaded = true
	c.passwordOK = false
}

// RestoreBackup reports whether the datadir being overwritten is kept as a copy.
func (c *Config) RestoreBackup() bool {
	return flagValue(c.data["restore_backup"], true)
}

// isBoolOrFlag is true for a JSON boolean, or the numbers 0 and 1 the
// documented config format uses.
func isBoolOrFlag(value any) bool {
	switch item := value.(type) {
	case bool:
		return true
	case json.Number:
		number, err := item.Int64()
		return err == nil && (number == 0 || number == 1)
	case float64:
		return item == 0 || item == 1
	case int64:
		return item == 0 || item == 1
	case int:
		return item == 0 || item == 1
	}
	return false
}

// flagValue reads a true/false setting written as a boolean or as 1/0.
func flagValue(value any, fallback bool) bool {
	switch item := value.(type) {
	case bool:
		return item
	case json.Number:
		number, err := item.Int64()
		if err == nil {
			return number != 0
		}
	case float64:
		return item != 0
	case int64:
		return item != 0
	case int:
		return item != 0
	case string:
		return item != "" && item != "0" && item != "false"
	}
	return fallback
}

// Save persists the configuration, atomically.
func (c *Config) Save() error {
	if c.path == "" {
		return errors.New("no config path to save to")
	}

	c.migrateAuthToken()
	body, err := json.MarshalIndent(c.data, "", "   ")
	if err != nil {
		return err
	}
	body = append(body, '\n')

	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}

	tmp := c.path + ".tmp"
	// The file carries the password ciphertext and the key path.
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return fmt.Errorf("cannot write %s: %w", tmp, err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path); err != nil {
		return fmt.Errorf("cannot replace %s: %w", c.path, err)
	}
	return nil
}

// TokenHash is the SHA-256 hex digest of a shared-secret login.
func TokenHash(token string) string { return tokenHash(token) }

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func normalizeTokenHash(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "sha256:")
	return strings.ToLower(value)
}

func validTokenHash(value string) bool {
	hash := normalizeTokenHash(value)
	if len(hash) != 64 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

// migrateAuthToken replaces a legacy plaintext ui.auth_token with its hash.
// Save calls it too, so a token is never written back in clear text.
func (c *Config) migrateAuthToken() bool {
	block, ok := c.data["ui"].(map[string]any)
	if !ok {
		return false
	}
	token, ok := block["auth_token"].(string)
	if !ok || token == "" {
		return false
	}
	if hash, ok := block["auth_token_hash"].(string); !ok || hash == "" {
		if validTokenHash(token) {
			block["auth_token_hash"] = normalizeTokenHash(token)
		} else {
			block["auth_token_hash"] = tokenHash(token)
		}
	}
	delete(block, "auth_token")
	return true
}

// ConnectionArgs are the arguments every xtrabackup invocation shares. The
// password never travels in argv: Backup writes a short-lived 0600 option file.
func (c *Config) ConnectionArgs() []string {
	var args []string
	if file := c.DefaultsFile(); file != "" {
		args = append(args, "--defaults-file="+file)
	}
	if socket := c.Socket(); socket != "" {
		args = append(args, "--socket="+socket)
	}
	if user := c.User(); user != "" {
		args = append(args, "--user="+user)
	}
	return args
}

// MigrateLegacy moves a log a config from an older package still points at, and
// rewrites the config once, so the old directory can go away.
func (c *Config) MigrateLegacy() (bool, error) {
	file := c.LogFile()
	if file == "" {
		return false, nil
	}
	if !strings.HasSuffix(filepath.ToSlash(file), "xbm/xbm.log") {
		return false, nil
	}

	// Keep the parent of the old directory, so a log below /var/log/xbm lands
	// in /var/log/xtrachain rather than gaining another /var/log.
	dir := filepath.Dir(file)
	if filepath.Base(dir) == "xbm" {
		dir = filepath.Dir(dir)
	}
	if dir == "." || dir == "" || dir == "/" {
		dir = "/var/log"
	}
	moved := filepath.Join(dir, "xtrachain", "xtrachain.log")

	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		return false, err
	}
	if isFile(file) && !exists(moved) {
		if err := os.Rename(file, moved); err != nil {
			if err := copyFile(file, moved); err != nil {
				return false, err
			}
		}
		_ = os.Chmod(moved, 0o640)
	}

	c.data["log_file"] = moved
	// The directory the log lived in only held that log; remove it when the
	// move left it empty, so nothing with the old name stays on the disk.
	_ = os.Remove(filepath.Dir(file))

	return true, c.Save()
}
