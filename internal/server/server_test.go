package server_test

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	act "github.com/Roaphy/xtrachain/internal/activity"
	bk "github.com/Roaphy/xtrachain/internal/backup"
	cfgpkg "github.com/Roaphy/xtrachain/internal/config"
	"github.com/Roaphy/xtrachain/internal/log"
	"github.com/Roaphy/xtrachain/internal/run"
	"github.com/Roaphy/xtrachain/internal/server"
	"github.com/Roaphy/xtrachain/internal/testutil"
)

// backupWorker runs the same mock xtrabackup the UI would, so the state the API
// returns comes from a real backup directory.
func backupWorker(t *testing.T, f *fixture) *bk.Backup {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the mock xtrabackup is a shell script")
	}

	logger := log.New(f.server.Config.LogFile(), false)
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("cannot open %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() { null.Close() })
	logger.SetOutput(null, null)

	return bk.New(f.server.Config, logger, run.New(logger, false))
}

type fixture struct {
	dir    string
	server *server.Server
	http   *httptest.Server
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWith(t, false, nil)
}

// newFixtureWith builds a server with the given config overrides and schedule
// switch.
func newFixtureWith(t *testing.T, scheduleEnabled bool, overrides map[string]any) *fixture {
	t.Helper()

	dir := testutil.Workspace(t)
	cfg := testutil.NewConfig(t, dir, overrides)

	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("cannot open %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() { null.Close() })

	logger := log.New(cfg.LogFile(), false)
	logger.SetOutput(null, null)

	assets := filepath.Dir(testutil.RepoFile(t, filepath.Join("assets", "login.html")))
	ui := server.New(cfg, logger, assets, "0.4.2", "", 0, scheduleEnabled)

	httpServer := httptest.NewServer(ui.Handler())
	t.Cleanup(httpServer.Close)

	// A browser follows the redirects, but these tests check them.
	httpServer.Client().CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	return &fixture{dir: dir, server: ui, http: httpServer}
}

// do sends a request the way a browser or a script would.
func (f *fixture) do(t *testing.T, method, path string, body string, headers map[string]string) *http.Response {
	t.Helper()

	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, f.http.URL+path, reader)
	if err != nil {
		t.Fatalf("cannot build the request: %v", err)
	}
	for key, value := range headers {
		if key == "Host" {
			request.Host = value
			continue
		}
		request.Header.Set(key, value)
	}
	response, err := f.http.Client().Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return response
}

func bodyOf(t *testing.T, response *http.Response) string {
	t.Helper()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("cannot read the answer: %v", err)
	}
	return string(body)
}

func jsonOf(t *testing.T, response *http.Response) map[string]any {
	t.Helper()
	defer response.Body.Close()
	text := bodyOf(t, response)
	var data map[string]any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		t.Fatalf("the answer is not JSON: %v\n%s", err, text)
	}
	return data
}

func sessionCookie(response *http.Response) string {
	for _, cookie := range response.Cookies() {
		if cookie.Name == server.SessionCookie {
			return cookie.Name + "=" + cookie.Value
		}
	}
	return ""
}

// signIn changes the default password and returns the session cookie, which is
// what a fresh install does at its first visit.
func (f *fixture) signIn(t *testing.T) string {
	t.Helper()

	response := f.do(t, "POST", "/login", `{"user":"admin","password":"admin"}`, map[string]string{
		"X-Requested-With": "xtrachain",
		"Content-Type":     "application/json",
	})
	if response.StatusCode != 200 {
		t.Fatalf("login = %d, want 200: %s", response.StatusCode, bodyOf(t, response))
	}
	cookie := sessionCookie(response)
	bodyOf(t, response)
	if cookie == "" {
		t.Fatal("the login should set a session cookie")
	}

	response = f.do(t, "POST", "/password", `{"new":"Xtra-backup-2026","confirm":"Xtra-backup-2026"}`, map[string]string{
		"X-Requested-With": "xtrachain",
		"Content-Type":     "application/json",
		"Cookie":           cookie,
	})
	if response.StatusCode != 200 {
		t.Fatalf("password change = %d: %s", response.StatusCode, bodyOf(t, response))
	}
	bodyOf(t, response)
	return cookie
}

// TestLoginFlow: the UI refuses everything until the default password is
// replaced, and then serves the page and the API.
func TestLoginFlow(t *testing.T) {
	f := newFixture(t)

	response := f.do(t, "GET", "/", "", map[string]string{"Accept": "text/html"})
	if response.StatusCode != 302 || response.Header.Get("Location") != "/login" {
		t.Errorf("an unauthenticated page = %d %q, want 302 /login", response.StatusCode, response.Header.Get("Location"))
	}
	bodyOf(t, response)

	response = f.do(t, "GET", "/api/state", "", nil)
	if response.StatusCode != 401 {
		t.Errorf("an unauthenticated API call = %d, want 401", response.StatusCode)
	}
	if response.Header.Get("WWW-Authenticate") != "" {
		t.Error("a 401 must not send WWW-Authenticate, or a dialog pops up over the UI")
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/login", `{"user":"admin","password":"admin"}`, nil)
	if response.StatusCode != 403 {
		t.Errorf("login without X-Requested-With = %d, want 403", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/login", `{"user":"admin","password":"wrong"}`, map[string]string{
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 401 {
		t.Errorf("a wrong password = %d, want 401", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/login", `{"user":"admin","password":"admin"}`, map[string]string{
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 200 {
		t.Fatalf("login = %d, want 200", response.StatusCode)
	}
	cookie := sessionCookie(response)
	setCookie := response.Header.Get("Set-Cookie")
	if !strings.Contains(setCookie, "HttpOnly") || !strings.Contains(setCookie, "SameSite=Lax") {
		t.Errorf("the session cookie is not hardened: %q", setCookie)
	}
	answer := jsonOf(t, response)
	if answer["redirect"] != "/password" {
		t.Errorf("redirect = %v, want /password while the default is in use", answer["redirect"])
	}

	// Every route but the change form is refused until a real password exists.
	response = f.do(t, "GET", "/api/state", "", map[string]string{"Cookie": cookie})
	if response.StatusCode != 403 {
		t.Errorf("state before the password change = %d, want 403", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/password", `{"new":"Xtra-backup-2026","confirm":"Xtra-backup-2026"}`, map[string]string{
		"X-Requested-With": "xtrachain",
		"Cookie":           cookie,
	})
	if response.StatusCode != 200 {
		t.Fatalf("password change = %d: %s", response.StatusCode, bodyOf(t, response))
	}
	changed := jsonOf(t, response)
	if changed["ok"] != float64(1) || changed["user"] != "admin" {
		t.Errorf("password change answer = %v", changed)
	}

	response = f.do(t, "GET", "/api/state", "", map[string]string{"Cookie": cookie})
	if response.StatusCode != 200 {
		t.Fatalf("state = %d, want 200", response.StatusCode)
	}
	state := jsonOf(t, response)
	if state["version"] != "0.4.2" {
		t.Errorf("version = %v", state["version"])
	}
	if _, ok := state["backups"].([]any); !ok {
		t.Errorf("backups = %v, want a list", state["backups"])
	}
	if _, ok := state["config_path"]; ok {
		t.Error("the state should not name the config file")
	}
	if key, _ := state["password_key_file"].(string); strings.ContainsAny(key, `/\\`) {
		t.Errorf("the key file should be a name, not a path: %q", key)
	}
	config, ok := state["config"].(map[string]any)
	if !ok || config["backup_root"] != filepath.Join(f.dir, "backups") {
		t.Errorf("config block = %v", state["config"])
	}

	response = f.do(t, "GET", "/", "", map[string]string{"Cookie": cookie, "Accept": "text/html"})
	if response.StatusCode != 200 || !strings.Contains(response.Header.Get("Content-Type"), "text/html") {
		t.Errorf("the page = %d %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	csp := response.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Error("the page should carry the CSP header")
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Errorf("the page CSP still allows inline code: %q", csp)
	}
	bodyOf(t, response)

	response = f.do(t, "GET", "/logout", "", map[string]string{"Cookie": cookie})
	if response.StatusCode != 405 {
		t.Errorf("a GET logout = %d, want 405", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/logout", `{}`, map[string]string{"Cookie": cookie})
	if response.StatusCode != 403 {
		t.Errorf("a logout without the header = %d, want 403", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/logout", `{}`, map[string]string{
		"Cookie": cookie, "X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 302 || response.Header.Get("Location") != "/login" {
		t.Errorf("logout = %d %q", response.StatusCode, response.Header.Get("Location"))
	}
	if !strings.Contains(response.Header.Get("Set-Cookie"), "Max-Age=0") {
		t.Error("logout should expire the cookie")
	}
	bodyOf(t, response)
}

// TestStaticAssets: the pages load their CSS and JS from /assets, so the CSP
// can forbid inline code.
func TestStaticAssets(t *testing.T) {
	f := newFixture(t)

	// The panel files name every route, so they wait for a session; the sign-in
	// page needs its own files before one exists.
	response := f.do(t, "GET", "/assets/index.js", "", nil)
	if response.StatusCode != 401 {
		t.Errorf("the panel script without a session = %d, want 401", response.StatusCode)
	}
	bodyOf(t, response)
	response = f.do(t, "GET", "/assets/login.js", "", nil)
	if response.StatusCode != 200 {
		t.Errorf("the sign-in script = %d, want 200", response.StatusCode)
	}
	bodyOf(t, response)

	cookie := f.signIn(t)
	for _, item := range []struct{ name, want string }{
		{"index.css", "text/css"},
		{"index.js", "javascript"},
		{"login.css", "text/css"},
		{"login.js", "javascript"},
		{"password.css", "text/css"},
		{"password.js", "javascript"},
	} {
		res := f.do(t, "GET", "/assets/"+item.name, "", map[string]string{"Cookie": cookie})
		if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), item.want) {
			t.Errorf("%s = %d %q", item.name, res.StatusCode, res.Header.Get("Content-Type"))
		}
		bodyOf(t, res)
	}

	response = f.do(t, "GET", "/assets/nope.js", "", map[string]string{"Cookie": cookie})
	if response.StatusCode != 404 {
		t.Errorf("an unknown asset = %d, want 404", response.StatusCode)
	}
	bodyOf(t, response)
}

// TestHostAndOrigin: DNS rebinding and cross-origin posts are refused before
// anything runs.
func TestHostAndOrigin(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	response := f.do(t, "GET", "/api/state", "", map[string]string{"Host": "evil.example"})
	if response.StatusCode != 400 {
		t.Errorf("a forged Host = %d, want 400", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/api/backup", `{"type":"full"}`, map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
		"Origin":           "http://evil.example",
	})
	if response.StatusCode != 403 {
		t.Errorf("a cross-origin post = %d, want 403", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/api/backup", `{"type":"full"}`, map[string]string{
		"Cookie": cookie,
	})
	if response.StatusCode != 403 {
		t.Errorf("a post without X-Requested-With = %d, want 403", response.StatusCode)
	}
	bodyOf(t, response)

	// No MySQL password is stored, so no job may start; the answer says why.
	response = f.do(t, "POST", "/api/backup", `{"type":"full"}`, map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
		"Origin":           f.http.URL,
	})
	if response.StatusCode != 409 {
		t.Errorf("a backup without a MySQL password = %d, want 409", response.StatusCode)
	}
	answer := jsonOf(t, response)
	if !strings.Contains(answer["error"].(string), "MySQL password") {
		t.Errorf("error = %v, want it to name the MySQL password", answer["error"])
	}
}

// TestStateAfterABackup: the UI row for a backup carries the duration, the LSN
// and the flags the table shows.
func TestStateAfterABackup(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	worker := backupWorker(t, f)
	if worker == nil {
		return
	}
	if rc, err := worker.TakeFull(); err != nil || rc != 0 {
		t.Fatalf("take full = %d, %v", rc, err)
	}

	response := f.do(t, "GET", "/api/state", "", map[string]string{"Cookie": cookie})
	if response.StatusCode != 200 {
		t.Fatalf("state = %d", response.StatusCode)
	}
	state := jsonOf(t, response)

	rows, ok := state["backups"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("backups = %v, want one row", state["backups"])
	}
	row, _ := rows[0].(map[string]any)
	if row["type"] != "full" || row["status"] != "ok" {
		t.Errorf("row = %v", row)
	}
	if row["prepared"] != float64(0) || row["compress"] != "none" || row["encrypt"] != "none" {
		t.Errorf("row flags = %v", row)
	}
	if row["size_human"] == "" || row["to_lsn"] == nil {
		t.Errorf("row = %v, want a size and an LSN", row)
	}
}

// TestPasswordPolicyIsEnforced: the API refuses the same passwords the CLI does.
func TestPasswordPolicyIsEnforced(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	response := f.do(t, "POST", "/password", `{"new":"short","confirm":"short"}`, map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 422 {
		t.Errorf("a short password = %d, want 422", response.StatusCode)
	}
	answer := jsonOf(t, response)
	if !strings.Contains(answer["error"].(string), "at least 12") {
		t.Errorf("error = %v", answer["error"])
	}
}

// TestPasswordChangeNeedsTheCurrentOne: a password that is already set may only
// be replaced with the current one. Without this, a signed-in tab left open, or
// a stolen session cookie, could lock the real admin out with one request.
func TestPasswordChangeNeedsTheCurrentOne(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	headers := map[string]string{"Cookie": cookie, "X-Requested-With": "xtrachain"}

	response := f.do(t, "POST", "/password", `{"new":"Other-pass-2027","confirm":"Other-pass-2027"}`, headers)
	if response.StatusCode != 403 {
		t.Errorf("a change without the current password = %d, want 403", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/password", `{"current":"not-it","new":"Other-pass-2027","confirm":"Other-pass-2027"}`, headers)
	if response.StatusCode != 403 {
		t.Errorf("a change with a wrong current password = %d, want 403", response.StatusCode)
	}
	bodyOf(t, response)

	// The password is unchanged, so the old one still signs in.
	response = f.do(t, "POST", "/login", `{"user":"admin","password":"Xtra-backup-2026"}`, map[string]string{
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 200 {
		t.Fatalf("the refused changes must leave the password alone: login = %d", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/password", `{"current":"Xtra-backup-2026","new":"Other-pass-2027","confirm":"Other-pass-2027"}`, headers)
	if response.StatusCode != 200 {
		t.Fatalf("a change with the current password = %d, want 200: %s", response.StatusCode, bodyOf(t, response))
	}
	bodyOf(t, response)

	response = f.do(t, "POST", "/login", `{"user":"admin","password":"Other-pass-2027"}`, map[string]string{
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 200 {
		t.Errorf("the new password should sign in: login = %d", response.StatusCode)
	}
	bodyOf(t, response)
}

// TestConfigSaveRefusesABadBackupRoot: the API answers 422 with the command that
// fixes the path, instead of failing later inside a job.
func TestConfigSaveRefusesABadBackupRoot(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	blocked := filepath.Join(f.dir, "blocked")
	if err := os.WriteFile(blocked, []byte("a file\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	body := `{"backup_root":"` + filepath.ToSlash(filepath.Join(blocked, "backups")) + `"}`
	response := f.do(t, "POST", "/api/config", body, map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 422 {
		t.Fatalf("a bad backup root = %d, want 422: %s", response.StatusCode, bodyOf(t, response))
	}
	answer := jsonOf(t, response)
	if !strings.Contains(answer["error"].(string), "is a file, not a directory") {
		t.Errorf("error = %v", answer["error"])
	}
}

// TestConfigSaveRefusesParallelAboveCPUs: a parallel value above the host CPU
// count is refused before it reaches a backup job.
func TestConfigSaveRefusesParallelAboveCPUs(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	body := `{"parallel":` + strconv.Itoa(runtime.NumCPU()+1) + `}`
	response := f.do(t, "POST", "/api/config", body, map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 422 {
		t.Fatalf("parallel above the CPU count = %d, want 422: %s", response.StatusCode, bodyOf(t, response))
	}
	answer := jsonOf(t, response)
	if !strings.Contains(answer["error"].(string), "CPU count") {
		t.Errorf("error = %v", answer["error"])
	}
}

// TestConfigSaveEncryptsMySQLPasswordWithRSA: the API stores a saved MySQL
// password with RSA-4096 OAEP and reports the scheme to the UI.
func TestConfigSaveEncryptsMySQLPasswordWithRSA(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	const secret = "Merge-pass-2027!"
	// A request-supplied key path must not let the API write a key elsewhere.
	chosen := filepath.Join(t.TempDir(), "chosen.key")
	payload, marshalErr := json.Marshal(map[string]any{"password": secret, "password_key_file": chosen})
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	response := f.do(t, "POST", "/api/config", string(payload), map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 200 {
		t.Fatalf("config save = %d, want 200: %s", response.StatusCode, bodyOf(t, response))
	}
	bodyOf(t, response)

	if _, statErr := os.Stat(chosen); !os.IsNotExist(statErr) {
		t.Fatalf("the API wrote a key at the request-supplied path %s (err=%v)", chosen, statErr)
	}

	configPath := filepath.Join(f.dir, "xtrachain.json")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("the config file holds the plaintext MySQL password")
	}
	var saved map[string]any
	if unmarshalErr := json.Unmarshal(raw, &saved); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	blob, _ := saved["password_enc"].(string)
	if !strings.HasPrefix(blob, "XTCRSA1:") {
		t.Fatalf("password_enc does not use RSA: %q", blob)
	}
	keyPath := filepath.Join(f.dir, "xtrachain.key")
	if savedKey, _ := saved["password_key_file"].(string); savedKey != keyPath {
		t.Fatalf("saved password_key_file = %q, want %q", savedKey, keyPath)
	}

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
	block, _ := pem.Decode(keyBody)
	if block == nil || block.Type != "PRIVATE KEY" {
		t.Fatal("the key file is not a PEM PKCS#8 private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		t.Fatalf("key = %T, want RSA", parsed)
	}
	if key.N.BitLen() != 4096 {
		t.Fatalf("key = %d bits, want RSA 4096", key.N.BitLen())
	}

	stateResponse := f.do(t, "GET", "/api/state", "", map[string]string{"Cookie": cookie})
	if stateResponse.StatusCode != 200 {
		t.Fatalf("state = %d, want 200", stateResponse.StatusCode)
	}
	state := jsonOf(t, stateResponse)
	if state["password_encryption"] != "RSA-4096" {
		t.Errorf("password_encryption = %v, want RSA-4096", state["password_encryption"])
	}

	reloaded, err := cfgpkg.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if plain, ok := reloaded.Password(); !ok || plain != secret {
		t.Fatalf("reloaded password = %q, %v", plain, ok)
	}

	// Saving a second password keeps the pinned key path and reloads s.Config.
	const updatedSecret = "Second-pass-2028!"
	otherKey := filepath.Join(t.TempDir(), "other.key")
	payload2, marshalErr := json.Marshal(map[string]any{"password": updatedSecret, "password_key_file": otherKey})
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	response2 := f.do(t, "POST", "/api/config", string(payload2), map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
	})
	if response2.StatusCode != 200 {
		t.Fatalf("second config save = %d, want 200: %s", response2.StatusCode, bodyOf(t, response2))
	}
	bodyOf(t, response2)
	if _, statErr := os.Stat(otherKey); !os.IsNotExist(statErr) {
		t.Fatalf("the API wrote a key at the request-supplied path %s (err=%v)", otherKey, statErr)
	}
	if plain, ok := f.server.Config.Password(); !ok || plain != updatedSecret {
		t.Fatalf("in-memory reloaded password = %q, %v", plain, ok)
	}
}

// TestConfigSaveRejectsPathTraversal: path fields carrying ".." segments are
// refused before they reach config.New or disk.
func TestConfigSaveRejectsPathTraversal(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	response := f.do(t, "POST", "/api/config", `{"backup_root":"/tmp/../etc"}`, map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 422 {
		t.Fatalf("path traversal backup_root = %d, want 422: %s", response.StatusCode, bodyOf(t, response))
	}
	answer := jsonOf(t, response)
	if !strings.Contains(answer["error"].(string), "..") {
		t.Errorf("error = %v, want message mentioning ..", answer["error"])
	}
}

// TestConfigSaveWarnsParallelCompressionThreads: saving a config where
// compression and parallel use more threads than CPUs returns a warning for
// the UI to show.
func TestConfigSaveWarnsParallelCompressionThreads(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)

	cpus := runtime.NumCPU()
	parallel := cpus/2 + 1
	if parallel > cpus {
		parallel = cpus
	}
	body := `{"parallel":` + strconv.Itoa(parallel) + `,"compress":"zstd"}`
	response := f.do(t, "POST", "/api/config", body, map[string]string{
		"Cookie":           cookie,
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 200 {
		t.Fatalf("config save = %d, want 200: %s", response.StatusCode, bodyOf(t, response))
	}
	answer := jsonOf(t, response)
	warnings, _ := answer["warnings"].([]any)
	if len(warnings) == 0 {
		t.Fatalf("warnings = %v, want a parallel compression warning", answer["warnings"])
	}
	if !strings.Contains(warnings[0].(string), "total") {
		t.Errorf("warning = %v, want the thread count", warnings[0])
	}
}

// TestActivityLogAndClear: the state carries the activity log, and the clear
// endpoint empties it.
func TestActivityLogAndClear(t *testing.T) {
	f := newFixture(t)
	cookie := f.signIn(t)
	headers := map[string]string{"Cookie": cookie, "X-Requested-With": "xtrachain"}

	// The sign-in above already recorded a password change, so start blank.
	if err := act.Clear(f.server.Config.StateDir()); err != nil {
		t.Fatalf("clear activity: %v", err)
	}
	act.Add(f.server.Config.StateDir(), act.Entry{
		User: "admin", Action: "delete", Detail: "delete 20260101-000000-full",
	})

	response := f.do(t, "GET", "/api/state", "", map[string]string{"Cookie": cookie})
	defer response.Body.Close()
	state := jsonOf(t, response)
	entries, ok := state["activity"].([]any)
	if !ok || len(entries) != 1 {
		t.Fatalf("activity = %v, want one entry", state["activity"])
	}
	row, _ := entries[0].(map[string]any)
	if row["action"] != "delete" || row["user"] != "admin" {
		t.Errorf("activity row = %v", row)
	}

	response = f.do(t, "POST", "/api/activity/clear", `{}`, headers)
	if response.StatusCode != 200 {
		t.Fatalf("clear = %d: %s", response.StatusCode, bodyOf(t, response))
	}
	bodyOf(t, response)

	response = f.do(t, "GET", "/api/state", "", map[string]string{"Cookie": cookie})
	defer response.Body.Close()
	state = jsonOf(t, response)
	if entries, _ := state["activity"].([]any); len(entries) != 0 {
		t.Errorf("after clear = %v, want an empty list", state["activity"])
	}
}

// TestLoginRateLimit: five wrong passwords lock one client out for a minute.
func TestLoginRateLimit(t *testing.T) {
	f := newFixture(t)

	for i := 0; i < 5; i++ {
		response := f.do(t, "POST", "/login", `{"user":"admin","password":"wrong"}`, map[string]string{
			"X-Requested-With": "xtrachain",
		})
		if response.StatusCode != 401 {
			t.Fatalf("attempt %d = %d, want 401", i+1, response.StatusCode)
		}
		bodyOf(t, response)
	}

	// Even the right password is refused while the lock stands.
	response := f.do(t, "POST", "/login", `{"user":"admin","password":"admin"}`, map[string]string{
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 429 {
		t.Fatalf("a locked client = %d, want 429", response.StatusCode)
	}
	if response.Header.Get("Retry-After") == "" {
		t.Error("a locked client should get Retry-After")
	}
	if body := bodyOf(t, response); strings.Contains(body, "seconds") {
		t.Errorf("the lockout answer should not count down: %q", body)
	}
}

// TestPasswordChangeEndsOtherSessions: a change keeps the session that made it
// and drops every other one, so a stolen cookie does not survive the change.
func TestPasswordChangeEndsOtherSessions(t *testing.T) {
	f := newFixture(t)
	first := f.signIn(t) // signed in, password now Xtra-backup-2026

	response := f.do(t, "POST", "/login", `{"user":"admin","password":"Xtra-backup-2026"}`, map[string]string{
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 200 {
		t.Fatalf("second login = %d", response.StatusCode)
	}
	second := sessionCookie(response)
	bodyOf(t, response)
	if second == "" {
		t.Fatal("the second login should set a cookie")
	}

	response = f.do(t, "POST", "/password", `{"current":"Xtra-backup-2026","new":"Other-pass-2027","confirm":"Other-pass-2027"}`, map[string]string{
		"Cookie":           first,
		"X-Requested-With": "xtrachain",
	})
	if response.StatusCode != 200 {
		t.Fatalf("password change = %d: %s", response.StatusCode, bodyOf(t, response))
	}
	bodyOf(t, response)

	response = f.do(t, "GET", "/api/state", "", map[string]string{"Cookie": first})
	if response.StatusCode != 200 {
		t.Errorf("the session that changed the password = %d, want 200", response.StatusCode)
	}
	bodyOf(t, response)

	response = f.do(t, "GET", "/api/state", "", map[string]string{"Cookie": second})
	if response.StatusCode != 401 {
		t.Errorf("the other session = %d, want 401 after the change", response.StatusCode)
	}
	bodyOf(t, response)
}
