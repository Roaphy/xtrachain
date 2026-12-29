package config

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, dir string, overrides map[string]any) string {
	t.Helper()

	base := map[string]any{
		"backup_root": filepath.Join(dir, "backups"),
		"datadir":     filepath.Join(dir, "datadir"),
		"schedule":    map[string]any{"inc_every_minutes": 15},
		"retention":   map[string]any{"full_backups": 3},
		"ui":          map[string]any{"bind": "127.0.0.1"},
	}
	for key, value := range overrides {
		if value == nil {
			delete(base, key)
			continue
		}
		base[key] = value
	}

	body, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "xtrabackup.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadWith(t *testing.T, dir string, overrides map[string]any) (*Config, error) {
	t.Helper()
	return Load(writeConfig(t, dir, overrides))
}

func errorOf(t *testing.T, dir string, overrides map[string]any) string {
	t.Helper()
	cfg, err := loadWith(t, dir, overrides)
	if err == nil {
		t.Fatalf("config with %v loaded (backup_root=%q)", overrides, cfg.BackupRoot())
	}
	return err.Error()
}

func TestRotateEncryptKey(t *testing.T) {
	dir := t.TempDir()
	cfg := newConfig(t, dir, map[string]any{"encrypt": "AES256"})

	if _, err := cfg.EncryptKey(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(cfg.EncryptKeyFile())
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 32 {
		t.Fatalf("key length = %d, want 32", len(before))
	}

	oldID, newID, err := cfg.RotateEncryptKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(oldID) != 64 || len(newID) != 64 {
		t.Fatalf("key ids = %q, %q", oldID, newID)
	}
	if oldID == newID {
		t.Fatal("rotation kept the same key")
	}

	stored := cfg.StoredEncryptKey(oldID)
	if stored == "" {
		t.Fatal("the old key is not in the store")
	}
	oldRaw, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if string(oldRaw) != string(before) {
		t.Error("the stored key differs from the one the backup used")
	}
	after, err := os.ReadFile(cfg.EncryptKeyFile())
	if err != nil {
		t.Fatal(err)
	}
	if string(after) == string(before) {
		t.Error("the key file was not replaced")
	}
	if got, err := cfg.EncryptKeyID(); err != nil || got != newID {
		t.Errorf("current id = %q, %v; want %q", got, err, newID)
	}
	if cfg.StoredEncryptKey(newID) == "" {
		t.Error("the new key is not in the store")
	}

	if info, err := os.Stat(cfg.EncryptKeyStoreDir()); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("key store mode = %v, %v; want 0700", info, err)
	}
	if info, err := os.Stat(stored); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("stored key mode = %v, %v; want 0600", info, err)
	}
}

func TestAuthTokenIsHashed(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, map[string]any{
		"ui": map[string]any{"auth_token": "legacy-secret"},
	})

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.UI().AuthTokenHash, TokenHash("legacy-secret"); got != want {
		t.Fatalf("AuthTokenHash = %q, want %q", got, want)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"auth_token"`) {
		t.Errorf("the loaded config still holds the plaintext token: %s", raw)
	}
	if !strings.Contains(string(raw), `"auth_token_hash"`) {
		t.Errorf("the loaded config has no hash: %s", raw)
	}

	// A token added in memory is hashed by Save too.
	cfg.data["ui"].(map[string]any)["auth_token"] = "second-secret"
	if saveErr := cfg.Save(); saveErr != nil {
		t.Fatal(saveErr)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"auth_token"`) {
		t.Errorf("Save wrote the plaintext token: %s", raw)
	}

	if got := errorOf(t, t.TempDir(), map[string]any{
		"ui": map[string]any{"auth_token_hash": "not-a-hash"},
	}); !strings.Contains(got, "auth_token_hash") {
		t.Errorf("bad hash error = %q", got)
	}
}

func newConfig(t *testing.T, dir string, overrides map[string]any) *Config {
	t.Helper()
	cfg, err := loadWith(t, dir, overrides)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

func TestBasics(t *testing.T) {
	ws := t.TempDir()
	path := writeConfig(t, ws, nil)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if got, want := cfg.BackupRoot(), filepath.Join(ws, "backups"); got != want {
		t.Fatalf("backup_root = %q, want %q", got, want)
	}
	if got := cfg.Schedule().IncEveryMinutes; got != 15 {
		t.Fatalf("schedule default = %d, want 15", got)
	}
	if got := cfg.KeepFull(); got != 3 {
		t.Fatalf("retention.full_backups = %d, want 3", got)
	}
	if got := cfg.UI().Bind; got != "127.0.0.1" {
		t.Fatalf("ui bind = %q", got)
	}
	if cfg.SocketSet() {
		t.Fatal("the config should leave the socket on auto by default")
	}
	if !cfg.UI().Auth {
		t.Fatal("the UI should ask for a login by default")
	}
	if got := cfg.UI().User; got != "admin" {
		t.Fatalf("ui user = %q", got)
	}
	if got := cfg.UI().Port; got != DefaultPort {
		t.Fatalf("ui port = %d, want %d", got, DefaultPort)
	}

	roots := cfg.RestoreRoots()
	if len(roots) != 1 || roots[0] != ws {
		t.Fatalf("restore_roots = %v, want [%s]", roots, ws)
	}
	if cfg.StateDir() != filepath.Join(ws, "backups", ".xtrachain") {
		t.Fatalf("state_dir = %q", cfg.StateDir())
	}
	if cfg.StageRoot() != filepath.Join(ws, "backups", ".stage") {
		t.Fatalf("stage_root = %q", cfg.StageRoot())
	}
}

func TestSocket(t *testing.T) {
	dir := t.TempDir()
	cfg := newConfig(t, dir, nil)

	socketPath := filepath.Join(dir, "datadir", "mysql.sock")
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Skipf("cannot create a unix socket on this host: %v", err)
	}
	defer listener.Close()

	if got := cfg.Socket(); got != socketPath {
		t.Fatalf("socket = %q, want the one inside the datadir", got)
	}
	if cfg.SocketSet() {
		t.Fatal("a discovered socket does not count as configured")
	}

	explicit := newConfig(t, dir, map[string]any{"socket": "/run/mysqld/mysqld.sock"})
	if got := explicit.Socket(); got != "/run/mysqld/mysqld.sock" {
		t.Fatalf("a configured socket did not win: %q", got)
	}
	if !explicit.SocketSet() {
		t.Fatal("a socket in the config counts as chosen")
	}
}

func TestCompressAndEncrypt(t *testing.T) {
	dir := t.TempDir()

	if got := newConfig(t, dir, nil).Compress(); got != "none" {
		t.Fatalf("compression default = %q", got)
	}
	if got := newConfig(t, dir, nil).Encrypt(); got != "none" {
		t.Fatalf("encrypt default = %q", got)
	}
	for input, want := range map[string]string{
		"zstd": "zstd", "lz4": "lz4", "": "none", "quicklz": "zstd", "ZSTD": "zstd",
	} {
		if got := newConfig(t, dir, map[string]any{"compress": input}).Compress(); got != want {
			t.Fatalf("compress=%q gave %q, want %q", input, got, want)
		}
	}
	if got := errorOf(t, dir, map[string]any{"compress": "gzip"}); !strings.Contains(got, "compress must be one of none, zstd or lz4") {
		t.Fatalf("error = %q", got)
	}

	for input, want := range map[string]string{
		"AES256": "AES256", "aes128": "AES128", "": "none", "aes192": "AES192",
	} {
		if got := newConfig(t, dir, map[string]any{"encrypt": input}).Encrypt(); got != want {
			t.Fatalf("encrypt=%q gave %q, want %q", input, got, want)
		}
	}
	if got := errorOf(t, dir, map[string]any{"encrypt": "AES"}); !strings.Contains(got, "encrypt must be one of none, AES128, AES192 or AES256") {
		t.Fatalf("error = %q", got)
	}

	if got, want := newConfig(t, dir, map[string]any{"encrypt": "AES256"}).EncryptKeyFile(),
		filepath.Join(dir, "xtrachain-backup.key"); got != want {
		t.Fatalf("encrypt_key_file = %q, want %q", got, want)
	}
	if got := newConfig(t, dir, map[string]any{
		"encrypt": "AES256", "encrypt_key_file": "/etc/xtrachain/chain.key",
	}).EncryptKeyFile(); got != "/etc/xtrachain/chain.key" {
		t.Fatalf("a configured key file did not win: %q", got)
	}
}

func TestSocketFromDefaultsFile(t *testing.T) {
	dir := t.TempDir()
	cnf := filepath.Join(dir, "my.cnf")
	body := "[client]\nsocket = /tmp/client.sock\n\n" +
		"[mysqld]\n# the one the server really uses\nsocket = \"/data/mysql-data/mysql/mysql.sock\"\n"
	if err := os.WriteFile(cnf, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := newConfig(t, dir, map[string]any{"defaults_file": cnf})
	if got := cfg.Socket(); got != "/data/mysql-data/mysql/mysql.sock" {
		t.Fatalf("socket = %q, want the [mysqld] line", got)
	}

	explicit := newConfig(t, dir, map[string]any{
		"defaults_file": cnf,
		"socket":        "/run/mysqld/mysqld.sock",
	})
	if got := explicit.Socket(); got != "/run/mysqld/mysqld.sock" {
		t.Fatalf("a configured socket stopped winning: %q", got)
	}
}

func TestConnectionArgs(t *testing.T) {
	dir := t.TempDir()

	cfg := newConfig(t, dir, map[string]any{"socket": "/run/mysqld/mysqld.sock"})
	if !contains(cfg.ConnectionArgs(), "--socket=/run/mysqld/mysqld.sock") {
		t.Fatalf("connection args = %v", cfg.ConnectionArgs())
	}

	withUser := newConfig(t, dir, map[string]any{"user": "backup"})
	if !contains(withUser.ConnectionArgs(), "--user=backup") {
		t.Fatalf("connection args = %v", withUser.ConnectionArgs())
	}

	withFile := newConfig(t, dir, map[string]any{"defaults_file": "/etc/mysql/my.cnf"})
	if !contains(withFile.ConnectionArgs(), "--defaults-file=/etc/mysql/my.cnf") {
		t.Fatalf("connection args = %v", withFile.ConnectionArgs())
	}
}

func TestValidation(t *testing.T) {
	dir := t.TempDir()

	if _, err := Load(filepath.Join(dir, "does-not-exist.json")); err == nil {
		t.Fatal("a missing config file loaded")
	} else if !strings.Contains(err.Error(), "config file not found") {
		t.Fatalf("error = %q", err)
	}

	if got := errorOf(t, dir, map[string]any{"backup_root": nil}); !strings.Contains(got, "backup_root is required") {
		t.Fatalf("error = %q", got)
	}
	cases := []struct {
		overrides map[string]any
		want      string
	}{
		{map[string]any{"parallel": "many"}, "parallel must be a whole number"},
		{map[string]any{"extra_args": []any{map[string]any{}}}, "extra_args must be a list of strings"},
		{map[string]any{"retention": map[string]any{"full_backups": "x"}}, "retention.full_backups must be a whole number"},
		{map[string]any{"retention": map[string]any{"full_backups": 0}}, "retention.full_backups must be at least 1"},
		{map[string]any{"ui": map[string]any{"port": 70000}}, "ui.port must be a number between 1 and 65535"},
		{map[string]any{"schedule": map[string]any{"inc_every_minutes": "often"}}, "schedule.inc_every_minutes must be a whole number"},
		{map[string]any{"ui": "nonsense"}, "ui must be an object"},
		{map[string]any{"mysql_restart_command": "systemctl restart mysqld"}, "mysql_restart_command must be a list of strings"},
		{map[string]any{"restore_roots": "everywhere"}, "restore_roots must be a list of absolute paths"},
		{map[string]any{"restore_roots": []any{"relative/dir"}}, "restore_roots must be a list of absolute paths"},
		{map[string]any{"ui": map[string]any{"auth": map[string]any{}}}, "ui.auth must be true or false"},
	}
	for _, testCase := range cases {
		if got := errorOf(t, dir, testCase.overrides); !strings.Contains(got, testCase.want) {
			t.Fatalf("error for %v = %q, want %q", testCase.overrides, got, testCase.want)
		}
	}

	restart := newConfig(t, dir, map[string]any{
		"mysql_restart_command": []any{"/usr/bin/systemctl", "restart", "mysqld"},
		"datadir_owner":         "mysql:mysql",
	})
	if got := restart.MysqlRestartCommand(); len(got) != 3 || got[2] != "mysqld" {
		t.Fatalf("restart command = %v", got)
	}
	if got := restart.DatadirOwner(); got != "mysql:mysql" {
		t.Fatalf("datadir_owner = %q", got)
	}

	if got := newConfig(t, dir, nil).MysqlRestartCommand(); len(got) != 0 {
		t.Fatalf("restart command by default = %v", got)
	}

	bounded := newConfig(t, dir, map[string]any{
		"datadir":       "/var/lib/mysql",
		"restore_roots": []any{"/var/lib", "/var/backups"},
	})
	if got := bounded.RestoreRoots(); len(got) != 2 || got[0] != "/var/lib" || got[1] != "/var/backups" {
		t.Fatalf("restore_roots = %v", got)
	}
}

func TestPassword(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, nil)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PasswordSet() {
		t.Fatal("a password is stored to start with")
	}

	const secret = `sup3r-"secret"-p@ss`
	if setErr := cfg.SetPassword(secret, ""); setErr != nil {
		t.Fatalf("set password: %v", setErr)
	}
	if !cfg.PasswordSet() {
		t.Fatal("the password does not count as set")
	}
	if plain, ok := cfg.Password(); !ok || plain != secret {
		t.Fatalf("password = %q, %v", plain, ok)
	}

	if saveErr := cfg.Save(); saveErr != nil {
		t.Fatalf("save: %v", saveErr)
	}

	saved := readJSON(t, path)
	if _, present := saved["password"]; present {
		t.Fatal("the plaintext password was written")
	}
	ciphertext, _ := saved["password_enc"].(string)
	if ciphertext == "" {
		t.Fatal("the ciphertext was not written")
	}
	if !strings.HasPrefix(ciphertext, "XTCRSA1:") {
		t.Fatalf("password_enc does not use RSA: %q", ciphertext)
	}
	if cfg.PasswordScheme() != "RSA-4096" {
		t.Fatalf("password scheme = %q, want RSA-4096", cfg.PasswordScheme())
	}

	keyPath := filepath.Join(dir, "xtrachain.key")
	keyInfo, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("the RSA key file was not created: %v", err)
	}
	if keyInfo.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %04o, want 0600", keyInfo.Mode().Perm())
	}
	keyBody, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(keyBody), "BEGIN PRIVATE KEY") {
		t.Fatal("the key file is not a PEM private key")
	}

	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if plain, ok := reloaded.Password(); !ok || plain != secret {
		t.Fatalf("a reloaded config gave %q, %v", plain, ok)
	}

	reloaded.ClearPassword()
	if reloaded.PasswordSet() {
		t.Fatal("ClearPassword kept the stored password")
	}
}

func TestBackupKeyNeverLandsInTheConfig(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, map[string]any{"encrypt": "AES256"})

	cfg := newConfig(t, dir, map[string]any{"encrypt": "AES256"})
	key, err := cfg.EncryptKey()
	if err != nil {
		t.Fatalf("encrypt key: %v", err)
	}
	if len(key) != 32 {
		t.Fatalf("key length = %d, want 32", len(key))
	}

	cfg2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg2.EncryptKey(); err != nil {
		t.Fatalf("reload encrypt key: %v", err)
	}
	if err := cfg2.Save(); err != nil {
		t.Fatal(err)
	}

	saved := readJSON(t, path)
	for name, value := range saved {
		if text, ok := value.(string); ok && text == key {
			t.Fatalf("%s holds the backup key in clear text", name)
		}
	}
}

func TestAPathIsStoredOneWay(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "sloppy")
	path := filepath.Join(dir, "sloppy.json")

	cfg, err := New(map[string]any{"backup_root": base + "/"}, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.BackupRoot(); got != base {
		t.Fatalf("a trailing slash was kept: %q", got)
	}
	if got := cfg.StageRoot(); got != filepath.Join(base, ".stage") {
		t.Fatalf("stage root has a doubled separator: %q", got)
	}
	if got := cfg.StateDir(); got != filepath.Join(base, ".xtrachain") {
		t.Fatalf("state dir has a doubled separator: %q", got)
	}

	doubled, err := New(map[string]any{
		"backup_root": base + "//",
		"datadir":     filepath.Join(base, "data") + "/",
	}, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := doubled.BackupRoot(); got != base {
		t.Fatalf("a doubled separator was kept: %q", got)
	}
	if got := doubled.Datadir(); got != filepath.Join(base, "data") {
		t.Fatalf("datadir was not cleaned: %q", got)
	}

	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	saved := readJSON(t, path)
	root, _ := saved["backup_root"].(string)
	if root != base || strings.Contains(root, "//") || strings.HasSuffix(root, "/") {
		t.Fatalf("saved backup_root = %q", root)
	}
}

func TestStateDirFollowsBackupRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "legacy-state")

	cfg, err := New(map[string]any{"backup_root": root}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.StateDir(); got != filepath.Join(root, ".xtrachain") {
		t.Fatalf("state_dir = %q", got)
	}

	// A value that is just the default is dropped, so the directory keeps
	// following backup_root when that changes.
	explicit, err := New(map[string]any{
		"backup_root": root,
		"state_dir":   filepath.Join(root, ".xtrachain"),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, present := explicit.Raw()["state_dir"]; present {
		t.Fatal("the default state_dir was stored as a choice")
	}
}

func TestCopyState(t *testing.T) {
	dir := t.TempDir()
	from := filepath.Join(dir, "old")
	to := filepath.Join(dir, "new")

	if err := os.MkdirAll(filepath.Join(from, "jobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, "ui-password.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, "jobs", "history.json"), []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CopyState(from, to); err != nil {
		t.Fatalf("copy state: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(to, "jobs", "history.json"))
	if err != nil || string(body) != "[]\n" {
		t.Fatalf("history was not copied: %q, %v", body, err)
	}
	if !exists(from) {
		t.Fatal("the copy removed the old directory, so a failed save cannot be undone")
	}
	if err := CopyState(from, to); err == nil {
		t.Fatal("copying onto an existing directory succeeded")
	}

	migrated := filepath.Join(dir, "migrated")
	if err := MigrateState(from, migrated); err != nil {
		t.Fatalf("migrate state: %v", err)
	}
	if exists(from) {
		t.Fatal("migrate left the old directory behind")
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCleanPath(t *testing.T) {
	cases := map[string]string{
		"":              "",
		"/var/backups/": "/var/backups",
		"/var//backups": "/var/backups",
		"a//b/":         "a/b",
		".":             ".",
		"../x":          "../x",
		"/a/../b":       "/b",
	}
	for input, want := range cases {
		if got := CleanPath(input); got != want {
			t.Errorf("CleanPath(%q) = %q, want %q", input, got, want)
		}
	}
}
