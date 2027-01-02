// Package server is the web UI: one HTML page and a JSON API on the standard
// library, with the backup scheduler ticking once a second. Every long
// operation runs as a background job, so requests stay fast.
package server

import (
	"context"
	"crypto/hmac"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Roaphy/xtrachain/internal/activity"
	"github.com/Roaphy/xtrachain/internal/backup"
	"github.com/Roaphy/xtrachain/internal/config"
	"github.com/Roaphy/xtrachain/internal/crypto"
	"github.com/Roaphy/xtrachain/internal/jobs"
	"github.com/Roaphy/xtrachain/internal/log"
	"github.com/Roaphy/xtrachain/internal/passwd"
	"github.com/Roaphy/xtrachain/internal/run"
	"github.com/Roaphy/xtrachain/internal/schedule"
)

// SessionCookie is the name of the login cookie.
const SessionCookie = "xtrachain_session"

// sessionTTL is the idle timeout: a request pushes it back, but a tab left
// alone for half an hour signs out (NCA Secure Coding Standard, A7-34).
const sessionTTL = 30 * 60

// loginLockout is how long one client address waits after five wrong passwords
// (NCA Secure Coding Standard, A7-5). A distributed attack that spreads its
// guesses over many addresses still hits the global cap below.
const (
	loginLockout      = 60 * time.Minute
	loginGlobalLimit  = 30
	loginGlobalWindow = 10 * time.Minute
	loginGlobalLock   = time.Minute
	loginFailsFile    = "login-fails.json"
)

type session struct {
	user    string
	expires int64
}

// loginAttempt counts recent failed sign-ins, so a password guesser is slowed
// down instead of answered forever. The map keeps one entry per address and one
// under the key "*" for every address together. The fields are exported so the
// counters survive a restart in login-fails.json.
type loginAttempt struct {
	Count int       `json:"count"`
	Until time.Time `json:"until,omitempty"`
	At    time.Time `json:"at"`
}

// Server is the HTTP UI and the scheduler.
type Server struct {
	Config          *config.Config
	Log             *log.Logger
	Assets          string
	Version         string
	Bind            string
	Port            int
	ScheduleEnabled bool

	jobs     *jobs.Manager
	schedule *schedule.Schedule

	configPath      string
	passwordKeyFile string

	mu       sync.Mutex
	sessions map[string]session

	loginMu         sync.Mutex
	loginFails      map[string]loginAttempt
	loginSaveWarned bool

	xtrabackupVersion   *string
	lastTick            int64
	historySeenID       string
	warnedPasswd        bool
	warnedMysqlPassword bool

	authStamp string
	authCache map[string]bool

	// The replica question costs a MySQL client call, so its answer is kept for
	// a minute: the page polls the status far more often than a host changes.
	replicaMu sync.Mutex
	replica   backup.Replica
	replicaAt time.Time

	// The server datadir and socket answer also costs a MySQL client call.
	varsMu sync.Mutex
	vars   backup.ServerVars
	varsAt time.Time
}

// New builds the server, creating the state directory and loading its jobs.
func New(cfg *config.Config, logger *log.Logger, assets, version, bind string, port int, scheduleEnabled bool) *Server {
	state := cfg.StateDir()
	if !isDir(state) {
		_ = os.MkdirAll(state, 0o700)
	}
	_ = os.Chmod(state, 0o700) // schedule state, job logs and the UI token live here

	if version == "" {
		version = "0.4.3"
	}

	s := &Server{
		Config:          cfg,
		Log:             logger,
		Assets:          assets,
		Version:         version,
		Bind:            bind,
		Port:            port,
		ScheduleEnabled: scheduleEnabled,
		configPath:      cfg.Path(),
		passwordKeyFile: cfg.PasswordKeyFile(),
		sessions:        map[string]session{},
		authCache:       map[string]bool{},
		loginFails:      loadLoginFails(state),
	}
	s.jobs = jobs.New(state, logger)
	s.schedule = schedule.New(filepath.Join(state, "schedule.json"))
	history := s.jobs.HistoryList()
	s.historySeenID = lastJobID(history)
	if err := s.schedule.SeedIncFailures(trailingIncFailures(history)); err != nil {
		logger.Warnf("could not save the incremental failure count: %v", err)
	}
	return s
}

// ReplicaInfo says whether this host is a replica, and why. The answer is
// cached for a minute so the polling status does not run the client each time.
func (s *Server) ReplicaInfo() backup.Replica {
	s.replicaMu.Lock()
	defer s.replicaMu.Unlock()

	if !s.replicaAt.IsZero() && time.Since(s.replicaAt) < time.Minute {
		return s.replica
	}

	worker := backup.New(s.Config, s.Log, nil)
	s.replica = worker.ReplicaInfo()
	s.replicaAt = time.Now()
	return s.replica
}

// ClearReplicaCache forgets the last replica answer, so the next state shows the
// effect of a new config without waiting out the minute it is kept.
func (s *Server) ClearReplicaCache() {
	s.replicaMu.Lock()
	s.replicaAt = time.Time{}
	s.replicaMu.Unlock()
}

// ServerVariables asks the running MySQL server for its datadir and socket and
// keeps the answer for a minute, so the state poll does not run a client each
// time.
func (s *Server) ServerVariables() backup.ServerVars {
	s.varsMu.Lock()
	if !s.varsAt.IsZero() && time.Since(s.varsAt) < time.Minute {
		vars := s.vars
		s.varsMu.Unlock()
		return vars
	}
	s.varsMu.Unlock()

	worker := backup.New(s.Config, s.Log, run.New(s.Log, false))
	vars, _ := worker.ServerVariables()

	s.varsMu.Lock()
	s.vars = vars
	s.varsAt = time.Now()
	s.varsMu.Unlock()
	return vars
}

// ClearServerVariablesCache forgets the datadir and socket answer after a
// config change.
func (s *Server) ClearServerVariablesCache() {
	s.varsMu.Lock()
	s.varsAt = time.Time{}
	s.varsMu.Unlock()
}

// ResolvedDatadir is the configured datadir, or the one the running server
// reports when the config leaves it empty.
func (s *Server) ResolvedDatadir() string {
	if datadir := s.Config.Datadir(); datadir != "" {
		return datadir
	}
	return s.ServerVariables().Datadir
}

// ResolvedSocket is the configured socket, or the one the running server
// reports, then the defaults-file and path checks.
func (s *Server) ResolvedSocket() string {
	if s.Config.SocketSet() {
		return s.Config.Socket()
	}
	if socket := s.ServerVariables().Socket; socket != "" {
		return socket
	}
	return s.Config.Socket()
}

// datadirOwner is the current owner of dir, used as the light default for the
// restore ownership field.
func datadirOwner(dir string) string {
	fallback := "mysql:mysql"
	if len(dir) > 0 && dir[0] == '/' {
		dir = filepath.Clean("/" + dir)
	} else {
		dir = config.CleanPath(dir)
	}
	if dir == "" {
		return fallback
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fallback
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fallback
	}
	name := strconv.FormatUint(uint64(stat.Uid), 10)
	if entry, err := user.LookupId(name); err == nil {
		name = entry.Username
	}
	group := strconv.FormatUint(uint64(stat.Gid), 10)
	if entry, err := user.LookupGroupId(group); err == nil {
		group = entry.Name
	}
	return name + ":" + group
}

// Jobs is the job manager, for tests and the CLI.
func (s *Server) Jobs() *jobs.Manager { return s.jobs }

// Schedule is the scheduler state.
func (s *Server) Schedule() *schedule.Schedule { return s.schedule }

// ------------------------------------------------------------------- login ---

// PasswdFile is where the UI login record lives.
func (s *Server) PasswdFile() string {
	return passwd.Path(s.Config.StateDir())
}

// Credentials is the record the login is checked against. ui.auth_token_hash,
// when the config sets one, is the older shared-secret login and needs no file;
// otherwise the record lives in the state directory, created as admin/admin on
// first use.
func (s *Server) Credentials() *passwd.Record {
	ui := s.Config.UI()
	if ui.AuthTokenHash != "" {
		return nil
	}

	file := s.PasswdFile()
	if file == "" {
		return nil
	}

	if record := passwd.Load(file); record != nil {
		return record
	}

	// A record that is there but unreadable must not be replaced: that would
	// quietly turn the login back into the default admin/admin.
	if exists(file) {
		s.mu.Lock()
		warned := s.warnedPasswd
		s.warnedPasswd = true
		s.mu.Unlock()
		if !warned {
			s.Log.Warnf("cannot read the UI password file %s; fix its owner and mode, or reset it with: xtrachain passwd", file)
		}
		return nil
	}

	record, err := passwd.Ensure(file, ui.User)
	if err != nil {
		s.Log.Warnf("cannot create the UI password file: %v", err)
		return nil
	}
	return record
}

// authCacheFor is one hash check per distinct password, not one per request: a
// browser sends credentials on every poll and PBKDF2 is slow on purpose. The
// cache is dropped when the password file changes, so `xtrachain passwd` takes
// effect without a restart.
func (s *Server) authCacheFor() map[string]bool {
	file := s.PasswdFile()
	stamp := "none"
	if info, err := os.Stat(file); err == nil {
		stamp = fmt.Sprintf("%d:%d", info.Size(), info.ModTime().Unix())
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authStamp != stamp {
		s.authStamp = stamp
		s.authCache = map[string]bool{}
	}
	return s.authCache
}

func (s *Server) logLogin() {
	ui := s.Config.UI()

	if !ui.Auth {
		s.Log.Warn("ui.auth is false: the UI has no login, so anything that can open it can restore over your data")
		return
	}

	if ui.AuthTokenHash != "" {
		s.Log.Infof("the UI login is user %s, password ui.auth_token_hash", ui.User)
		return
	}

	record := s.Credentials()
	if record == nil {
		s.Log.Warn("the UI has no usable password, so nobody can sign in; set one with: xtrachain passwd")
		return
	}

	if record.MustChange {
		s.Log.Infof("the UI login is user %s with the default password; it has to be changed at the first sign-in (or run: xtrachain passwd)", record.User)
	} else {
		s.Log.Infof("the UI login is user %s; the password is hashed in %s", record.User, s.PasswdFile())
	}
}

func (s *Server) cookie(r *http.Request) string {
	raw := r.Header.Get("Cookie")
	if raw == "" {
		return ""
	}
	for _, pair := range strings.Split(raw, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if ok && name == SessionCookie {
			return value
		}
	}
	return ""
}

func (s *Server) sessionUser(r *http.Request) string {
	token := s.cookie(r)
	if token == "" {
		return ""
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.sessions[token]
	if !ok {
		return ""
	}
	now := time.Now().Unix()
	if existing.expires < now {
		delete(s.sessions, token)
		return ""
	}
	existing.expires = now + sessionTTL // an active tab stays signed in
	s.sessions[token] = existing
	return existing.user
}

func (s *Server) newSession(user string) string {
	token, err := crypto.RandomToken(32)
	if err != nil || token == "" {
		// A weak token is no session at all: fail closed.
		return ""
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	for key, existing := range s.sessions {
		if existing.expires < now {
			delete(s.sessions, key)
		}
	}
	s.sessions[token] = session{user: user, expires: now + sessionTTL}
	return token
}

func (s *Server) sessionHeader(r *http.Request, token string) header {
	value := fmt.Sprintf("%s=%s; Path=/; HttpOnly; SameSite=Lax", SessionCookie, token)
	if isHTTPS(r) {
		value += "; Secure"
	}
	return header{"Set-Cookie", value}
}

func clearCookie(r *http.Request) header {
	value := SessionCookie + "=; Path=/; HttpOnly; SameSite=Lax; Max-Age=0"
	if isHTTPS(r) {
		value += "; Secure"
	}
	return header{"Set-Cookie", value}
}

// isHTTPS: the panel speaks plain HTTP by itself. A TLS proxy in front of it is
// the one case where the cookie can carry Secure, and only the proxy on this
// host may say so: a client on the network must not set the flag itself.
func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) apiLogout(w http.ResponseWriter, r *http.Request) {
	if token := s.cookie(r); token != "" {
		s.mu.Lock()
		delete(s.sessions, token)
		s.mu.Unlock()
	}
	s.respondRedirect(w, "/login", clearCookie(r))
}

func safeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	diff := 0
	for i := 0; i < len(a); i++ {
		diff |= int(a[i] ^ b[i])
	}
	return diff == 0
}

// authCacheSecret is a per-process random key for the login cache. A keyed MAC
// keeps the typed password out of memory without using a bare fast hash on it.
var authCacheSecret = func() []byte {
	key := make([]byte, 32)
	if _, err := cryptorand.Read(key); err != nil {
		panic("cannot create the login cache key: " + err.Error())
	}
	return key
}()

// authCacheKey is what the login cache is keyed by: a keyed digest, so the
// cache never keeps the typed password in memory.
func authCacheKey(user, password string) string {
	mac := hmac.New(sha256.New, authCacheSecret)
	mac.Write([]byte(user))
	mac.Write([]byte{0})
	mac.Write([]byte(password))
	return string(mac.Sum(nil))
}

// clientIP is the network address a sign-in came from. X-Forwarded-For is not
// trusted: the server does not run behind a proxy it knows.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// loginBlocked reports how long a client must wait after too many failures. A
// global lock applies to every address, on top of the one for this address.
func (s *Server) loginBlocked(ip string) (time.Duration, bool) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()

	now := time.Now()
	var wait time.Duration
	for _, key := range []string{"*", ip} {
		attempt, ok := s.loginFails[key]
		if !ok {
			continue
		}
		if !attempt.Until.IsZero() {
			if now.Before(attempt.Until) {
				if left := time.Until(attempt.Until); left > wait {
					wait = left
				}
				continue
			}
			delete(s.loginFails, key)
		}
	}
	return wait, wait > 0
}

// loginFailed counts one wrong password. Five from one address lock that
// address for an hour; thirty from any addresses in ten minutes lock every
// address for a minute, so a botnet gains little.
func (s *Server) loginFailed(ip string) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()

	now := time.Now()
	for key, attempt := range s.loginFails {
		if now.Sub(attempt.At) > 15*time.Minute && !now.Before(attempt.Until) {
			delete(s.loginFails, key)
		}
	}

	attempt := s.loginFails[ip]
	attempt.Count++
	attempt.At = now
	if attempt.Count >= 5 {
		attempt.Until = now.Add(loginLockout)
		attempt.Count = 0
	}
	s.loginFails[ip] = attempt

	global := s.loginFails["*"]
	if global.At.IsZero() || now.Sub(global.At) > loginGlobalWindow {
		global = loginAttempt{At: now}
	}
	global.Count++
	if global.Count >= loginGlobalLimit {
		global.Until = now.Add(loginGlobalLock)
		global.Count = 0
	}
	s.loginFails["*"] = global
	s.saveLoginFailsLocked()
}

// loginSucceeded forgets a client's failures.
func (s *Server) loginSucceeded(ip string) {
	s.loginMu.Lock()
	delete(s.loginFails, ip)
	delete(s.loginFails, "*")
	s.saveLoginFailsLocked()
	s.loginMu.Unlock()
}

// saveLoginFailsLocked keeps the lockout across a restart. The caller holds
// loginMu. A failure is logged once, not on every attempt.
func (s *Server) saveLoginFailsLocked() {
	dir := s.Config.StateDir()
	if dir == "" {
		return
	}
	body, err := json.Marshal(s.loginFails)
	if err == nil {
		file := filepath.Join(dir, loginFailsFile)
		tmp := file + ".tmp"
		err = os.WriteFile(tmp, body, 0o600)
		if err == nil {
			err = os.Chmod(tmp, 0o600)
		}
		if err == nil {
			err = os.Rename(tmp, file)
		}
	}
	if err != nil && !s.loginSaveWarned {
		s.loginSaveWarned = true
		s.Log.Warnf("cannot save the login failure state: %v", err)
	}
}

// loadLoginFails reads the persisted counters and drops the expired ones.
func loadLoginFails(dir string) map[string]loginAttempt {
	fails := map[string]loginAttempt{}
	if dir == "" {
		return fails
	}
	body, err := os.ReadFile(filepath.Join(dir, loginFailsFile))
	if err != nil {
		return fails
	}
	if err := json.Unmarshal(body, &fails); err != nil {
		return map[string]loginAttempt{}
	}
	now := time.Now()
	for key, attempt := range fails {
		if !now.Before(attempt.Until) && (attempt.At.IsZero() || now.Sub(attempt.At) > 15*time.Minute) {
			delete(fails, key)
		}
	}
	return fails
}

// authUser is the user a request speaks for, or "". A session cookie wins; the
// Authorization header is still accepted so curl and the tests can skip the form.
func (s *Server) authUser(r *http.Request) string {
	ui := s.Config.UI()
	if !ui.Auth {
		return ui.User
	}

	if user := s.sessionUser(r); user != "" {
		return user
	}

	header := r.Header.Get("Authorization")
	if header == "" {
		return ""
	}
	match := regexp.MustCompile(`^Basic[ \t]+([A-Za-z0-9+/=._-]+)[ \t]*$`).FindStringSubmatch(header)
	if match == nil {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(match[1])
	if err != nil || len(decoded) == 0 {
		return ""
	}
	user, password, ok := strings.Cut(string(decoded), ":")
	if !ok {
		return ""
	}
	ip := clientIP(r)
	if _, blocked := s.loginBlocked(ip); blocked {
		return ""
	}
	if s.CheckPassword(user, password) {
		s.loginSucceeded(ip)
		return user
	}
	s.loginFailed(ip)
	return ""
}

// CheckPassword checks a user and password pair, without touching the request.
func (s *Server) CheckPassword(user, password string) bool {
	ui := s.Config.UI()
	if !ui.Auth {
		return false
	}

	if ui.AuthTokenHash != "" {
		return safeEqual(user, ui.User) && safeEqual(config.TokenHash(password), ui.AuthTokenHash)
	}

	cache := s.authCacheFor()
	key := authCacheKey(user, password)
	if cache[key] {
		return true
	}

	record := s.Credentials()
	if record == nil {
		return false
	}

	ok := passwd.Verify(record, user, password)
	if ok {
		cache[key] = true
	}
	return ok
}

// MustChange is true while the install still uses the default password.
func (s *Server) MustChange() bool {
	ui := s.Config.UI()
	if !ui.Auth || ui.AuthTokenHash != "" {
		return false
	}
	record := s.Credentials()
	return record != nil && record.MustChange
}

// NeedsMysqlPassword is true on a fresh install with neither a stored password
// nor MYSQL_PWD: xtrabackup could not connect, so no job may start.
func (s *Server) NeedsMysqlPassword() bool {
	if s.Config.PasswordSet() {
		return false
	}
	return os.Getenv("MYSQL_PWD") == ""
}

// ------------------------------------------------------------ host and http --

var ipLiteral = regexp.MustCompile(`^(\d{1,3}(?:\.\d{1,3}){3}|\[[0-9A-Fa-f:.]+\]|[0-9A-Fa-f]*(?::[0-9A-Fa-f]*){2,})$`)

func isIPLiteral(name string) bool { return ipLiteral.MatchString(name) }

func isWildcardBind(addr string) bool {
	return addr == "" || addr == "0.0.0.0" || addr == "::" || addr == "[::]" || addr == "*"
}

// isLoopbackBind is true only for an address no other host can reach.
func isLoopbackBind(addr string) bool {
	switch strings.ToLower(addr) {
	case "127.0.0.1", "localhost", "::1", "[::1]":
		return true
	}
	return false
}

func (s *Server) bindAddr() string {
	if s.Bind != "" {
		return s.Bind
	}
	return s.Config.UI().Bind
}

// hostOK defends against DNS rebinding: only the names this UI is served under
// are accepted, plus an IP literal while the bind is a wildcard (a rebinding
// page needs a name, so an address it cannot forge is safe).
func (s *Server) hostOK(host string) bool {
	if host == "" {
		return false
	}

	name := host
	if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end > 0 {
			name = host[:end+1]
			if rest := host[end+1:]; rest != "" {
				if !strings.HasPrefix(rest, ":") {
					return false
				}
				if _, err := strconv.Atoi(rest[1:]); err != nil {
					return false
				}
			}
		} else {
			return false
		}
	} else if index := strings.LastIndex(host, ":"); index >= 0 {
		if strings.Count(host, ":") > 1 {
			name = host
		} else {
			name = host[:index]
			if _, err := strconv.Atoi(host[index+1:]); err != nil {
				return false
			}
		}
	}

	ok := map[string]bool{"127.0.0.1": true, "localhost": true, "[::1]": true, "::1": true}
	for _, extra := range []string{s.Config.UI().Bind, s.Bind} {
		if extra != "" {
			ok[strings.ToLower(extra)] = true
		}
	}
	for _, extra := range s.Config.UI().Hosts {
		if extra != "" {
			ok[strings.ToLower(extra)] = true
		}
	}
	if ok[strings.ToLower(name)] {
		return true
	}
	return isIPLiteral(name) && isWildcardBind(s.bindAddr())
}

var originPattern = regexp.MustCompile(`(?i)^https?://([^/]+)/?$`)

func (s *Server) originOK(origin string) bool {
	if origin == "" {
		return true
	}
	match := originPattern.FindStringSubmatch(origin)
	if match == nil {
		return false
	}
	return s.hostOK(match[1])
}

type header struct {
	name  string
	value string
}

func wantsHTML(accept string) bool {
	return accept != "" && strings.Contains(strings.ToLower(accept), "text/html")
}

func (s *Server) respond(w http.ResponseWriter, status int, contentType, body string, extra ...header) {
	if body == "" {
		body = ""
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' data:; style-src 'self'; "+
			"script-src 'self'; connect-src 'self'; frame-ancestors 'none'; "+
			"base-uri 'none'; form-action 'none'; object-src 'none'")
	for _, item := range extra {
		if item.name != "" {
			w.Header().Add(item.name, item.value)
		}
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (s *Server) respondJSON(w http.ResponseWriter, status int, data any) {
	body, err := encodeJSON(data)
	if err != nil {
		s.respond(w, 500, "text/plain; charset=utf-8", "xtrachain: cannot encode the answer\n")
		return
	}
	s.respond(w, status, "application/json; charset=utf-8", body)
}

func (s *Server) respondRedirect(w http.ResponseWriter, location string, extra ...header) {
	headers := append([]header{{"Location", location}}, extra...)
	s.respond(w, 302, "text/plain", "moved to "+location+"\n", headers...)
}

// Handler is the whole route table.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.hostOK(r.Host) {
		s.respond(w, 400, "text/plain", "unexpected Host header\n")
		return
	}
	w.Header().Set("Permissions-Policy",
		"camera=(), microphone=(), geolocation=(), payment=(), usb=()")
	if isHTTPS(r) {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}

	method := strings.ToUpper(r.Method)
	if method != "GET" && method != "POST" {
		s.respond(w, 405, "text/plain", "method not allowed\n")
		return
	}

	path := r.URL.Path
	if !strings.HasPrefix(path, "/") {
		s.respond(w, 400, "text/plain", "absolute request targets are not accepted\n")
		return
	}

	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(r.Body, 5_000_001))
		if int64(len(body)) > 5_000_000 {
			s.respond(w, 400, "text/plain", "bad content length\n")
			return
		}
	}

	authUser := s.authUser(r)

	// The sign-in page needs its own files before a session exists. Every other
	// file in /assets names the panel, so it waits for a session like the page.
	if method == "GET" && strings.HasPrefix(path, "/assets/") {
		name := strings.TrimPrefix(path, "/assets/")
		if !strings.HasPrefix(name, "login.") && name != "icon.svg" && name != "favicon-32.png" {
			if authUser == "" {
				if wantsHTML(r.Header.Get("Accept")) {
					s.respondRedirect(w, "/login")
					return
				}
				s.respond(w, 401, "text/plain", "login required\n")
				return
			}
			if s.MustChange() && !strings.HasPrefix(name, "password.") {
				s.respond(w, 403, "text/plain", "password change required\n")
				return
			}
		}
		s.serveStatic(w, name)
		return
	}

	if method == "GET" && path == "/login" {
		if authUser != "" {
			s.respondRedirect(w, "/")
			return
		}
		s.serveAsset(w, "login.html")
		return
	}

	// Signing out changes state, so it is a POST like every other action: a
	// page on another site cannot end the session with a link or an image.
	if method == "GET" && path == "/logout" {
		s.respond(w, 405, "text/plain", "signing out needs a POST\n")
		return
	}

	// A sign-out works without a session: a stale cookie is cleared the same
	// way, and the browser lands on the form. The custom header still applies.
	if method == "POST" && path == "/logout" {
		if r.Header.Get("X-Requested-With") != "xtrachain" {
			s.respond(w, 403, "text/plain", "missing X-Requested-With: xtrachain\n")
			return
		}
		s.apiLogout(w, r)
		return
	}

	if method == "POST" && path == "/login" {
		s.apiLogin(w, r, body)
		return
	}

	// A browser that lands on a page without a session goes to the form; an API
	// call gets a 401 and no WWW-Authenticate, so no dialog pops up over the UI.
	if authUser == "" {
		if method == "GET" && wantsHTML(r.Header.Get("Accept")) {
			s.respondRedirect(w, "/login")
			return
		}
		s.respond(w, 401, "text/plain", "login required\n")
		return
	}

	// Until the default password is replaced nothing but the change form is
	// reachable: the UI can restore over a live datadir, so an install left on
	// admin/admin is an open data-loss button on whatever port it listens on.
	if path != "/password" && path != "/logout" && s.MustChange() {
		if method == "GET" && wantsHTML(r.Header.Get("Accept")) {
			s.respondRedirect(w, "/password")
			return
		}
		s.respond(w, 403, "text/plain", "password change required\n")
		return
	}

	if method == "GET" {
		switch path {
		case "/password":
			s.servePasswordPage(w)
		case "/", "/index.html":
			s.serveAsset(w, "index.html")
		case "/favicon.ico":
			s.respond(w, 204, "text/plain", "")
		case "/api/state":
			s.respondJSON(w, 200, s.state())
		case "/api/log":
			s.serveLog(w, r, false)
		case "/api/log/download":
			s.serveLog(w, r, true)
		default:
			s.respond(w, 404, "text/plain", "not found\n")
		}
		return
	}

	// Every state-changing call needs the custom header: a page on another
	// origin cannot send it without a preflight we never approve.
	if r.Header.Get("X-Requested-With") != "xtrachain" {
		s.respond(w, 403, "text/plain", "missing X-Requested-With: xtrachain\n")
		return
	}
	if !s.originOK(r.Header.Get("Origin")) {
		s.respond(w, 403, "text/plain", "cross-origin request refused\n")
		return
	}

	jsonBody := map[string]any{}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &jsonBody); err != nil {
			s.respond(w, 400, "text/plain", "invalid JSON body\n")
			return
		}
	}

	switch path {
	case "/password":
		s.apiPassword(w, r, jsonBody)
	case "/api/nearest":
		s.apiNearest(w, jsonBody)
	case "/api/pitr":
		s.apiPitr(w, jsonBody)
	case "/api/backup":
		s.apiBackup(w, authUser, jsonBody)
	case "/api/validate":
		s.apiValidate(w, authUser, jsonBody)
	case "/api/delete":
		s.apiDelete(w, authUser, jsonBody)
	case "/api/restore":
		s.apiRestore(w, authUser, jsonBody)
	case "/api/prune":
		s.apiPrune(w, authUser, jsonBody)
	case "/api/cancel":
		s.apiCancel(w)
	case "/api/config":
		s.apiConfig(w, authUser, jsonBody)
	case "/api/activity/clear":
		s.apiActivityClear(w)
	default:
		s.respond(w, 404, "text/plain", "not found\n")
	}
}

func (s *Server) serveAsset(w http.ResponseWriter, name string) {
	file := filepath.Join(s.Assets, name)
	if !isFile(file) {
		s.respond(w, 500, "text/plain", "missing "+file+"\n")
		return
	}
	body, err := os.ReadFile(file)
	if err != nil {
		s.respond(w, 500, "text/plain", "cannot read "+file+"\n")
		return
	}
	s.respond(w, 200, "text/html; charset=utf-8", string(body))
}

// staticAssets are the only files served from /assets. The pages no longer
// carry inline script or style, so the CSP can forbid both.
var staticAssets = map[string]string{
	"index.css":      "text/css; charset=utf-8",
	"index.js":       "application/javascript; charset=utf-8",
	"login.css":      "text/css; charset=utf-8",
	"login.js":       "application/javascript; charset=utf-8",
	"password.css":   "text/css; charset=utf-8",
	"password.js":    "application/javascript; charset=utf-8",
	"icon.svg":       "image/svg+xml",
	"favicon-32.png": "image/png",
}

func (s *Server) serveStatic(w http.ResponseWriter, name string) {
	contentType, ok := staticAssets[name]
	if !ok {
		s.respond(w, 404, "text/plain", "not found\n")
		return
	}
	file := filepath.Join(s.Assets, name)
	body, err := os.ReadFile(file)
	if err != nil {
		s.respond(w, 500, "text/plain", "missing "+file+"\n")
		return
	}
	s.respond(w, 200, contentType, string(body))
}

func (s *Server) servePasswordPage(w http.ResponseWriter) {
	file := filepath.Join(s.Assets, "password.html")
	if !isFile(file) {
		s.respond(w, 500, "text/plain", "missing "+file+"\n")
		return
	}
	body, err := os.ReadFile(file)
	if err != nil {
		s.respond(w, 500, "text/plain", "cannot read "+file+"\n")
		return
	}

	ui := s.Config.UI()
	record := s.Credentials()
	user := ui.User
	if record != nil && record.User != "" {
		user = record.User
	}
	if user == "" {
		user = passwd.DefaultUser
	}

	mode := "change"
	if s.MustChange() {
		mode = "first"
	}
	html := strings.ReplaceAll(string(body), "{{USER}}", escapeHTML(user))
	html = strings.ReplaceAll(html, "{{MODE}}", mode)
	s.respond(w, 200, "text/html; charset=utf-8", html)
}

func escapeHTML(text string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return replacer.Replace(text)
}

func (s *Server) apiLogin(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Header.Get("X-Requested-With") != "xtrachain" {
		s.respond(w, 403, "text/plain", "missing X-Requested-With: xtrachain\n")
		return
	}
	if !s.originOK(r.Header.Get("Origin")) {
		s.respond(w, 403, "text/plain", "cross-origin request refused\n")
		return
	}

	if !s.Config.UI().Auth {
		s.respondJSON(w, 200, map[string]any{"ok": 1, "redirect": "/"})
		return
	}

	jsonBody := map[string]any{}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &jsonBody)
	}
	user, _ := jsonBody["user"].(string)
	password, _ := jsonBody["password"].(string)

	if user == "" || password == "" {
		s.respondJSON(w, 400, map[string]any{"error": "enter the user and the password"})
		return
	}

	ip := clientIP(r)
	if wait, blocked := s.loginBlocked(ip); blocked {
		// No exact second in the body: the wait is the server's business. The
		// header tells a browser when to try again.
		answer, _ := encodeJSON(map[string]any{
			"error": "too many failed sign-ins; try again later",
		})
		s.respond(w, 429, "application/json; charset=utf-8", answer,
			header{"Retry-After", strconv.Itoa(int(wait.Seconds()) + 1)})
		return
	}

	if !s.CheckPassword(user, password) {
		s.loginFailed(ip)
		s.Log.Warnf("the UI login for user %q from %s failed: wrong user or password", user, ip)
		s.respondJSON(w, 401, map[string]any{"error": "wrong user or password"})
		return
	}
	s.loginSucceeded(ip)

	token := s.newSession(user)
	if token == "" {
		s.respondJSON(w, 500, map[string]any{"error": "could not start a session; try again"})
		return
	}
	s.Log.Infof("the UI login for user %q from %s succeeded", user, ip)

	redirect := "/"
	if s.MustChange() {
		redirect = "/password"
	}
	body2, _ := encodeJSON(map[string]any{"ok": 1, "redirect": redirect})
	s.respond(w, 200, "application/json; charset=utf-8", body2, s.sessionHeader(r, token))
}

func (s *Server) apiPassword(w http.ResponseWriter, r *http.Request, jsonBody map[string]any) {
	ui := s.Config.UI()
	if ui.AuthTokenHash != "" {
		s.respondJSON(w, 409, map[string]any{"error": "the password is fixed by ui.auth_token_hash in the config; change it there"})
		return
	}

	password, _ := jsonBody["new"].(string)
	confirm, _ := jsonBody["confirm"].(string)

	if password != confirm {
		s.respondJSON(w, 422, map[string]any{"error": "the two passwords are not the same"})
		return
	}
	record := s.Credentials()
	user := ui.User
	if record != nil && record.User != "" {
		user = record.User
	}
	if user == "" {
		user = passwd.DefaultUser
	}

	if problem := passwd.Problem(user, password); problem != "" {
		s.respondJSON(w, 422, map[string]any{"error": problem})
		return
	}

	// A password that is already set may only be replaced by someone who knows
	// it. Without this, a signed-in tab left open, or a stolen session cookie,
	// could lock the real admin out with one request. The first sign-in still
	// needs no current password: the default one is the reason for the form.
	if !s.MustChange() {
		current, _ := jsonBody["current"].(string)
		if strings.TrimSpace(current) == "" {
			s.respondJSON(w, 403, map[string]any{"error": "enter the current password to change it"})
			return
		}
		if !s.CheckPassword(s.authUser(r), current) {
			s.Log.Warn("a password change was refused: the current password is wrong")
			s.respondJSON(w, 403, map[string]any{"error": "the current password is wrong"})
			return
		}
	}

	if _, err := passwd.SetPassword(s.PasswdFile(), user, password); err != nil {
		s.Log.Warnf("cannot save the UI password: %v", err)
		s.respondJSON(w, 500, map[string]any{"error": "the password could not be saved; see the service log"})
		return
	}

	s.mu.Lock()
	s.authStamp = ""
	// Every other session was opened under the old password: drop them. The
	// session that made this change stays signed in.
	current := s.cookie(r)
	for token := range s.sessions {
		if token != current {
			delete(s.sessions, token)
		}
	}
	s.mu.Unlock()
	s.Log.Infof("the UI password for user %s was changed from the UI", user)
	s.recordAction(user, "password", "password changed from the UI", "ok", "")

	// A form user already has a session and keeps it. A script that signed in
	// with basic auth has none, so it gets one here.
	var extra []header
	if s.sessionUser(r) == "" {
		if token := s.newSession(user); token != "" {
			extra = append(extra, s.sessionHeader(r, token))
		}
	}

	data, _ := encodeJSON(map[string]any{
		"ok":       1,
		"user":     user,
		"redirect": "/",
		"message":  "Password changed, and you are signed in.",
	})
	s.respond(w, 200, "application/json; charset=utf-8", data, extra...)
}

func (s *Server) serveLog(w http.ResponseWriter, r *http.Request, download bool) {
	id := r.URL.Query().Get("id")
	if id == "" {
		if current := s.jobs.CurrentJob(); current != nil {
			id, _ = current["id"].(string)
		} else if history := s.jobs.HistoryList(); len(history) > 0 {
			id, _ = history[len(history)-1]["id"].(string)
		}
	}

	if download {
		text, ok := s.jobs.LogText(id)
		if !ok {
			s.respond(w, 404, "text/plain", "no job log yet\n")
			return
		}
		name := "xtrachain-job.log"
		if regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(id) {
			name = id + ".log"
		}
		s.respond(w, 200, "text/plain; charset=utf-8", text,
			header{"Content-Disposition", fmt.Sprintf("attachment; filename=%q", name)})
		return
	}

	s.respond(w, 200, "text/plain; charset=utf-8", s.jobs.LogTail(id, 20000))
}

// --------------------------------------------------------------------- api ---

type jobFlags struct {
	force      bool
	yes        bool
	breakGlass bool
}

// isAdmin is true for the configured UI account. The break-glass override is
// only for it; finer roles arrive with the multi-user work.
func (s *Server) isAdmin(user string) bool {
	return user != "" && user == s.Config.UI().User
}

// startJob answers 409 when no job may run, otherwise starts one and returns
// its id.
func (s *Server) startJob(w http.ResponseWriter, user, kind, label string, flags jobFlags,
	work func(ctx context.Context, b *backup.Backup, out io.Writer) int) bool {

	// Nothing that runs xtrabackup may start before the MySQL password is
	// stored: the job would fail with a connection error that says nothing
	// about the cause.
	if s.NeedsMysqlPassword() {
		s.respondJSON(w, 409, map[string]any{"error": "set the MySQL password under Configuration first; no job can run without it"})
		return false
	}

	cfg := s.Config
	id, err := s.jobs.Start(kind, label, func(ctx context.Context, out *os.File) int {
		logger := log.New(cfg.LogFile(), false)
		logger.SetOutput(out, out)
		defer logger.Close()

		runner := run.New(logger, false)
		runner.Out = out
		runner.Ctx = ctx

		worker := backup.New(cfg, logger, runner)
		worker.Force = flags.force
		worker.Yes = flags.yes
		worker.BreakGlass = flags.breakGlass
		return work(ctx, worker, out)
	})

	if err != nil {
		s.respondJSON(w, 409, map[string]any{"error": err.Error()})
		return false
	}

	s.recordAction(user, kind, label, "started", id)
	s.respondJSON(w, 200, map[string]any{"id": id, "kind": kind, "label": label})
	return true
}

// recordAction adds one line to the UI activity log in the state directory.
func (s *Server) recordAction(user, action, detail, status, job string) {
	activity.Add(s.Config.StateDir(), activity.Entry{
		Time:   time.Now().Unix(),
		User:   user,
		Action: action,
		Detail: detail,
		Status: status,
		Job:    job,
	})
}

func (s *Server) apiBackup(w http.ResponseWriter, user string, jsonBody map[string]any) {
	kind, _ := jsonBody["type"].(string)
	if kind != "full" && kind != "inc" {
		s.respondJSON(w, 400, map[string]any{"error": `type must be "full" or "inc"`})
		return
	}

	breakGlass, _ := jsonBody["break_glass"].(bool)
	if breakGlass && !s.isAdmin(user) {
		s.respondJSON(w, 403, map[string]any{"error": "only an administrator can use the break-glass override"})
		return
	}

	label := "incremental backup"
	if kind == "full" {
		label = "full backup"
	}
	s.startJob(w, user, kind, label, jobFlags{breakGlass: breakGlass}, func(ctx context.Context, b *backup.Backup, out io.Writer) int {
		if kind == "full" {
			rc, err := b.TakeFull()
			return result(rc, err, out)
		}
		rc, err := b.TakeIncremental()
		return result(rc, err, out)
	})
}

func (s *Server) apiValidate(w http.ResponseWriter, user string, jsonBody map[string]any) {
	name, _ := jsonBody["backup"].(string)
	// An empty name means the newest backup. Anything else must be one name,
	// the same rule /api/delete uses, so a path never reaches the job.
	if name != "" && !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(name) {
		s.respondJSON(w, 400, map[string]any{"error": "backup must name one backup"})
		return
	}
	label := "validate newest"
	if name != "" {
		label = "validate " + name
	}
	s.startJob(w, user, "validate", label, jobFlags{}, func(ctx context.Context, b *backup.Backup, out io.Writer) int {
		rc, err := b.Validate(name)
		return result(rc, err, out)
	})
}

func (s *Server) apiDelete(w http.ResponseWriter, user string, jsonBody map[string]any) {
	name, _ := jsonBody["backup"].(string)
	if name == "" || !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(name) {
		s.respondJSON(w, 400, map[string]any{"error": "backup must name one backup"})
		return
	}

	finder := backup.New(s.Config, s.Log, run.New(s.Log, false))
	if finder.Find(name) == nil {
		s.respondJSON(w, 404, map[string]any{"error": "no backup named " + name})
		return
	}

	s.startJob(w, user, "delete", "delete "+name, jobFlags{}, func(ctx context.Context, b *backup.Backup, out io.Writer) int {
		rc, err := b.DeleteBackup(name)
		return result(rc, err, out)
	})
}

func (s *Server) apiRestore(w http.ResponseWriter, user string, jsonBody map[string]any) {
	name, _ := jsonBody["backup"].(string)
	datadir, _ := jsonBody["datadir"].(string)
	force, _ := jsonBody["force"].(bool)
	verify, _ := jsonBody["verify"].(bool)
	breakGlass, _ := jsonBody["break_glass"].(bool)
	if breakGlass && !s.isAdmin(user) {
		s.respondJSON(w, 403, map[string]any{"error": "only an administrator can use the break-glass override"})
		return
	}

	if datadir == "" || !regexp.MustCompile(`^/|^[A-Za-z]:[\\/]`).MatchString(datadir) {
		s.respondJSON(w, 400, map[string]any{"error": "an absolute datadir is required"})
		return
	}

	// Answer before starting a job, so an out-of-bounds target is a clear 400
	// here instead of a job that fails a second later.
	checker := backup.New(s.Config, s.Log, run.New(s.Log, false))
	if err := checker.CheckRestoreTarget(datadir); err != nil {
		s.respondJSON(w, 400, map[string]any{"error": strings.TrimSpace(err.Error())})
		return
	}

	opts := backup.RestoreOptions{Backup: name, Datadir: datadir, Verify: verify}
	if raw, ok := jsonBody["at"]; ok && raw != nil {
		text := fmt.Sprintf("%v", raw)
		epoch, err := strconv.ParseInt(text, 10, 64)
		if err != nil || epoch < 0 {
			s.respondJSON(w, 400, map[string]any{"error": "at must be a unix timestamp"})
			return
		}
		opts.At = epoch
		opts.HasAt = true
	}
	if value, ok := jsonBody["preserve"].(bool); ok {
		opts.Preserve = &value
	}
	if value, ok := jsonBody["restart"].(bool); ok {
		opts.Restart = &value
	}

	label := "restore into " + datadir
	if opts.HasAt {
		label = "restore to " + time.Unix(opts.At, 0).Format("2006-01-02 15:04")
	}

	s.startJob(w, user, "restore", label, jobFlags{force: force, breakGlass: breakGlass}, func(ctx context.Context, b *backup.Backup, out io.Writer) int {
		rc, err := b.Restore(opts)
		return result(rc, err, out)
	})
}

func (s *Server) apiPitr(w http.ResponseWriter, jsonBody map[string]any) {
	at, ok := jsonInt(jsonBody["at"])
	if !ok {
		s.respondJSON(w, 400, map[string]any{"error": "at must be a unix timestamp"})
		return
	}

	worker := backup.New(s.Config, s.Log, run.New(s.Log, false))
	entries, err := worker.Entries()
	if err != nil {
		s.respondJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}

	var rows []map[string]any
	for _, entry := range entries {
		when, ok := worker.EntryTime(entry)
		if !ok {
			continue
		}
		delta := when - at
		rows = append(rows, map[string]any{
			"name":        entry.Name,
			"type":        entry.Type,
			"time":        when,
			"to_lsn":      nilIfEmpty(entry.Checkpoints["to_lsn"]),
			"delta":       delta,
			"delta_human": worker.DescribeDelta(delta),
		})
	}
	if len(rows) == 0 {
		s.respondJSON(w, 404, map[string]any{"error": "no backups to choose from"})
		return
	}
	sort.Slice(rows, func(i, j int) bool {
		left, _ := rows[i]["time"].(int64)
		right, _ := rows[j]["time"].(int64)
		return left < right
	})

	chosen, delta, found := worker.NearestTo(at)
	answer := map[string]any{
		"at":                  at,
		"nearest":             nil,
		"nearest_delta":       nil,
		"nearest_delta_human": worker.DescribeDelta(0),
		"backups":             rows,
	}
	if found && chosen != nil {
		answer["nearest"] = chosen.Name
		answer["nearest_delta"] = delta
		answer["nearest_delta_human"] = worker.DescribeDelta(delta)
	}
	s.respondJSON(w, 200, answer)
}

func (s *Server) apiNearest(w http.ResponseWriter, jsonBody map[string]any) {
	at, ok := jsonInt(jsonBody["at"])
	if !ok {
		s.respondJSON(w, 400, map[string]any{"error": "at must be a unix timestamp"})
		return
	}

	worker := backup.New(s.Config, s.Log, run.New(s.Log, false))
	chosen, delta, found := worker.NearestTo(at)
	if !found || chosen == nil {
		s.respondJSON(w, 404, map[string]any{"error": "no backups to choose from"})
		return
	}

	when, _ := worker.EntryTime(chosen)
	s.respondJSON(w, 200, map[string]any{
		"backup":      chosen.Name,
		"type":        chosen.Type,
		"time":        when,
		"to_lsn":      nilIfEmpty(chosen.Checkpoints["to_lsn"]),
		"delta":       delta,
		"delta_human": worker.DescribeDelta(delta),
	})
}

func (s *Server) apiPrune(w http.ResponseWriter, user string, jsonBody map[string]any) {
	apply, _ := jsonBody["apply"].(bool)
	var keep int64
	hasKeep := false
	if raw, ok := jsonBody["keep"]; ok && raw != nil {
		value, ok := jsonInt(raw)
		if !ok || value < 0 {
			s.respondJSON(w, 400, map[string]any{"error": "keep must be a whole number"})
			return
		}
		keep = value
		hasKeep = true
	}

	label := "check retention"
	if apply {
		label = "prune backups"
	}
	s.startJob(w, user, "prune", label, jobFlags{yes: apply}, func(ctx context.Context, b *backup.Backup, out io.Writer) int {
		rc, err := b.Prune(keep, hasKeep)
		return result(rc, err, out)
	})
}

func (s *Server) apiCancel(w http.ResponseWriter) {
	ok, message := s.jobs.Cancel()
	if ok {
		s.respondJSON(w, 200, map[string]any{"ok": 1})
		return
	}
	s.respondJSON(w, 409, map[string]any{"error": message})
}

// apiActivityClear empties the UI activity log. Clearing itself is written to
// the service log, not to the activity log, so the button leaves a blank page.
func (s *Server) apiActivityClear(w http.ResponseWriter) {
	if err := activity.Clear(s.Config.StateDir()); err != nil {
		s.respondJSON(w, 500, map[string]any{"error": "could not clear the activity log"})
		return
	}
	s.Log.Info("the UI activity log was cleared")
	s.respondJSON(w, 200, map[string]any{"ok": 1})
}

// hasPathTraversal reports whether a configured path carries a NUL byte or a
// ".." segment.
func hasPathTraversal(path string) bool {
	if strings.ContainsRune(path, 0) {
		return true
	}
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return true
		}
	}
	return false
}

func (s *Server) apiConfig(w http.ResponseWriter, user string, jsonBody map[string]any) {
	current := s.Config
	raw := map[string]any{}
	for key, value := range current.Raw() {
		raw[key] = value
	}
	delete(raw, "_path")
	delete(raw, "password_env") // obsolete: the password itself is stored encrypted

	pathKeys := map[string]bool{
		"backup_root":      true,
		"datadir":          true,
		"defaults_file":    true,
		"socket":           true,
		"log_file":         true,
		"encrypt_key_file": true,
		"stage_root":       true,
		"state_dir":        true,
	}
	for _, key := range []string{"backup_root", "datadir", "defaults_file", "socket", "user",
		"log_file", "xtrabackup_bin", "compress", "encrypt", "encrypt_key_file", "stage_root",
		"state_dir", "datadir_owner", "replica"} {
		if value, ok := jsonBody[key]; ok {
			if pathKeys[key] {
				if text, ok := value.(string); ok && hasPathTraversal(text) {
					s.respondJSON(w, 422, map[string]any{"error": fmt.Sprintf("%s must not contain .. or NUL", key)})
					return
				}
			}
			raw[key] = value
		}
	}

	if value, ok := jsonBody["parallel"]; ok {
		raw["parallel"] = value
	}

	if value, ok := jsonBody["extra_args"]; ok && value != nil {
		raw["extra_args"] = stringList(value)
	}
	if value, ok := jsonBody["mysql_restart_command"]; ok && value != nil {
		raw["mysql_restart_command"] = stringList(value)
	}

	if value, ok := jsonBody["retention"].(map[string]any); ok {
		merged := map[string]any{}
		if existing, ok := raw["retention"].(map[string]any); ok {
			for key, item := range existing {
				merged[key] = item
			}
		}
		for key, item := range value {
			merged[key] = item
		}
		raw["retention"] = merged
	}

	if password, _ := jsonBody["password"].(string); password != "" {
		key := s.passwordKeyFile
		encrypted, err := crypto.Encrypt(password, key)
		if err != nil {
			s.respondJSON(w, 422, map[string]any{"error": strings.TrimSpace(err.Error())})
			return
		}
		raw["password_enc"] = encrypted
		raw["password_key_file"] = key
	}
	if clear, _ := jsonBody["clear_password"].(bool); clear {
		delete(raw, "password_enc")
	}

	// Saved as 1/0, the form the example config and the Perl version write.
	if value, ok := jsonBody["restore_backup"]; ok {
		raw["restore_backup"] = flagNumber(truthy(value))
	}

	if incoming, ok := jsonBody["schedule"].(map[string]any); ok {
		settings := map[string]any{"enabled": flagNumber(truthy(incoming["enabled"]))}
		for _, key := range []string{"inc_every_minutes", "full_every_days"} {
			if value, ok := incoming[key]; ok && value != nil {
				settings[key] = value
			}
		}
		raw["schedule"] = settings
	}

	fresh, err := config.New(raw, s.configPath)
	if err != nil {
		s.respondJSON(w, 422, map[string]any{"error": strings.TrimSpace(err.Error())})
		return
	}
	var warnings []string
	if parallel, ok := fresh.Parallel(); ok {
		if err := backup.CheckParallelLimit(parallel, runtime.NumCPU()); err != nil {
			s.respondJSON(w, 422, map[string]any{"error": strings.TrimSpace(err.Error())})
			return
		}
		datadir := fresh.Datadir()
		if datadir == "" {
			datadir = s.ResolvedDatadir()
		}
		bin := backup.ResolveBinWithDatadir(fresh, datadir)
		if warning := backup.ParallelWarning(parallel, fresh.Compress(), runtime.NumCPU(), bin); warning != "" {
			warnings = append(warnings, warning)
		}
	}

	// The service account writes backups and the state directory under the
	// backup root, so an unusable root is refused here, with the command that
	// fixes it, instead of failing later inside a job.
	if problem := s.backupRootError(fresh); problem != "" {
		s.respondJSON(w, 422, map[string]any{"error": problem})
		return
	}
	if !exists(fresh.BackupRoot()) && filepath.IsAbs(fresh.BackupRoot()) {
		if err := os.MkdirAll(fresh.BackupRoot(), 0o755); err != nil {
			s.respondJSON(w, 422, map[string]any{"error": strings.TrimSpace(err.Error())})
			return
		}
	}

	// The state directory holds the job history and the UI password, and by
	// default it follows backup_root. Moving it has to be all or nothing: copy
	// first (the old directory stays), save, and only then drop the old copy.
	oldState := current.StateDir()
	newState := fresh.StateDir()
	stateMoved := false
	oldAbsolute, _ := filepath.Abs(oldState)
	newAbsolute, _ := filepath.Abs(newState)
	if oldAbsolute != newAbsolute {
		if s.jobs.CurrentJob() != nil {
			s.respondJSON(w, 409, map[string]any{"error": "a job is running; wait for it to finish before changing backup_root"})
			return
		}
		if err := config.CopyState(oldState, newState); err != nil {
			s.respondJSON(w, 500, map[string]any{"error": strings.TrimSpace(err.Error())})
			return
		}
		stateMoved = true
	}

	if err := fresh.Save(); err != nil {
		if stateMoved {
			if removeErr := config.RemoveState(newState); removeErr != nil {
				s.Log.Warnf("the configuration could not be saved, and %s could not be removed either: %v", newState, removeErr)
			}
		}
		s.respondJSON(w, 500, map[string]any{"error": strings.TrimSpace(err.Error())})
		return
	}

	reloaded, loadErr := config.Load(s.configPath)
	if loadErr != nil {
		s.respondJSON(w, 500, map[string]any{"error": strings.TrimSpace(loadErr.Error())})
		return
	}
	s.Config = reloaded
	if stateMoved {
		if err := config.RemoveState(oldState); err != nil {
			s.Log.Warnf("the state moved to %s, but %s could not be removed: %v", newState, oldState, err)
		}
		reloadedState := reloaded.StateDir()
		s.jobs = jobs.New(reloadedState, s.Log)
		s.historySeenID = lastJobID(s.jobs.HistoryList())
		s.schedule = schedule.New(filepath.Join(reloadedState, "schedule.json"))
	}

	s.mu.Lock()
	s.xtrabackupVersion = nil // the binary or its path may have changed
	s.authStamp = ""
	s.mu.Unlock()
	s.ClearReplicaCache()         // replica may have changed, and its reason with it
	s.ClearServerVariablesCache() // datadir and socket may have changed

	s.Log.Info("configuration saved from the UI")
	s.recordAction(user, "config", "configuration saved", "ok", "")
	state := s.state()
	answer := map[string]any{"ok": 1, "config": state["config"]}
	if len(warnings) > 0 {
		answer["warnings"] = warnings
	}
	s.respondJSON(w, 200, answer)
}

// backupRootError is why the backup root cannot be used, or "" when it can be.
func (s *Server) backupRootError(cfg *config.Config) string {
	root := cfg.BackupRoot()
	if root == "" || !filepath.IsAbs(root) {
		return ""
	}

	who := accountName()

	if !exists(root) {
		dir := root
		for !exists(dir) && filepath.Dir(dir) != dir {
			dir = filepath.Dir(dir)
		}
		if exists(dir) && !isDir(dir) {
			return fmt.Sprintf("the backup root %s cannot be created: %s is a file, not a directory", root, dir)
		}
		if !writable(dir) {
			return fmt.Sprintf("the backup root %s does not exist, and the service account (%s) cannot create it because %s is not writable.\n"+
				"Create it from a shell, then save again:\n  install -d -o %s -g mysql -m 0750 %s", root, who, dir, who, root)
		}
		return ""
	}

	if !isDir(root) {
		return fmt.Sprintf("the backup root %s is not a directory", root)
	}
	if !writable(root) {
		return fmt.Sprintf("the service account (%s) cannot write into the backup root %s.\n"+
			"Give it the directory, then save again:\n  chown -R %s:mysql %s\n  chmod 750 %s", who, root, who, root, root)
	}
	return ""
}

// ------------------------------------------------------------------- state ---

// XtrabackupVersion is the version line of the configured binary, cached.
func (s *Server) XtrabackupVersion() string {
	s.mu.Lock()
	if s.xtrabackupVersion != nil {
		value := *s.xtrabackupVersion
		s.mu.Unlock()
		return value
	}
	s.mu.Unlock()

	bin := backup.ResolveBinWithDatadir(s.Config, s.ResolvedDatadir())
	lines, rc := run.New(s.Log, false).Capture(bin, "--version")

	text := strings.Join(lines, " ")
	text = strings.Join(strings.Fields(text), " ")

	version := ""
	if match := regexp.MustCompile(`(xtrabackup version \S+(?: based on MySQL server \S+)?)`).FindStringSubmatch(text); match != nil {
		version = match[1]
	} else if match := regexp.MustCompile(`(mariadb-backup(?: version)?\s+based on MariaDB server \S+)`).FindStringSubmatch(text); match != nil {
		version = match[1]
	} else if rc == 0 && text != "" {
		version = text
		if len(version) > 120 {
			version = version[:120]
		}
	} else {
		version = bin + ": not runnable"
	}

	s.mu.Lock()
	s.xtrabackupVersion = &version
	s.mu.Unlock()
	return version
}

// State is the JSON the UI polls.
func (s *Server) state() map[string]any {
	cfg := s.Config
	worker := backup.New(cfg, s.Log, run.New(s.Log, false))

	entries, err := worker.Entries()
	if err != nil {
		entries = nil
	}
	running := s.jobs.CurrentJob()

	backups := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		meta := entry.Meta
		// How long the backup took. A finished one records both epochs, so the
		// difference is exact; one being written has no manager.json yet, so its
		// start comes from the directory name and the row shows the time so far.
		startedAt, hasStarted := metaNumber(meta, "started_at")
		finishedAt, hasFinished := metaNumber(meta, "finished_at")
		if !hasStarted && !hasFinished {
			startedAt, hasStarted = worker.EntryTime(entry)
		}
		seconds, hasSeconds := metaNumber(meta, "seconds")
		if hasFinished && hasStarted {
			seconds = finishedAt - startedAt
			hasSeconds = true
		}

		logPath := s.jobs.LogPath(entry.Name)

		status, _ := metaString(meta, "status")
		if status == "" {
			status = "incomplete"
			if running != nil {
				id, _ := running["id"].(string)
				if id == entry.Name {
					status = "running"
				}
			}
		}

		bytes, _ := metaNumber(meta, "bytes")
		prepared, _ := meta["prepared"].(bool)
		compress, _ := metaString(meta, "compress")
		if compress == "" {
			compress = "none"
		}
		encrypt, _ := metaString(meta, "encrypt")
		if encrypt == "" {
			encrypt = "none"
		}

		row := map[string]any{
			"name":        entry.Name,
			"type":        entry.Type,
			"size":        bytes,
			"size_human":  backup.HumanSize(bytes),
			"status":      status,
			"to_lsn":      nilIfEmpty(entry.Checkpoints["to_lsn"]),
			"from_lsn":    nilIfEmpty(entry.Checkpoints["from_lsn"]),
			"prepared":    boolInt(prepared),
			"compress":    compress,
			"encrypt":     encrypt,
			"log":         logPath != "" && isFile(logPath),
			"started":     meta["started"],
			"seconds":     nilIf(!hasSeconds, seconds),
			"started_at":  nilIf(!hasStarted, startedAt),
			"finished_at": nilIf(!hasFinished, finishedAt),
			"basedir":     meta["basedir"],
		}
		if when, ok := worker.EntryTime(entry); ok {
			row["time"] = when
		} else {
			row["time"] = nil
		}
		backups = append(backups, row)
	}

	settings := cfg.Schedule()
	now := time.Now().Unix()
	history := s.jobs.HistoryList()
	if len(history) > 8 {
		history = history[len(history)-8:]
	}

	ui := cfg.UI()
	parallel, hasParallel := cfg.Parallel()
	var parallelValue any
	if hasParallel {
		parallelValue = parallel
	}

	passwordSource := "none"
	switch {
	case cfg.PasswordSet():
		passwordSource = "stored"
	case os.Getenv("MYSQL_PWD") != "":
		passwordSource = "env"
	}

	data := s.schedule.Data
	passwordKey := cfg.PasswordKeyFile()
	// the file name only: the folder layout stays on the server
	keyName := ""
	if passwordKey != "" {
		keyName = filepath.Base(passwordKey)
	}

	resolvedDatadir := s.ResolvedDatadir()
	resolvedTool := backup.ResolveBinWithDatadir(cfg, resolvedDatadir)
	configBlock := map[string]any{
		"backup_root":             cfg.BackupRoot(),
		"datadir":                 resolvedDatadir,
		"datadir_set":             boolInt(cfg.Datadir() != ""),
		"defaults_file":           cfg.DefaultsFile(),
		"socket":                  s.ResolvedSocket(),
		"socket_set":              boolInt(cfg.SocketSet()),
		"user":                    cfg.User(),
		"log_file":                cfg.LogFile(),
		"xtrabackup_bin":          cfg.XtrabackupBin(),
		"xtrabackup_bin_set":      boolInt(!backup.AutoBinName(cfg.XtrabackupBin())),
		"xtrabackup_bin_resolved": resolvedTool,
		"parallel":                parallelValue,
		"compress":                cfg.Compress(),
		"encrypt":                 cfg.Encrypt(),
		"encrypt_key_file":        cfg.EncryptKeyFile(),
		"replica":                 cfg.ReplicaMode(),
		"extra_args":              append([]string{}, cfg.ExtraArgs()...),
		"retention": map[string]any{
			"full_backups": cfg.KeepFull(),
			"max_age_days": cfg.MaxAgeDays(),
		},
		"schedule": map[string]any{
			"enabled":           settings.Enabled,
			"inc_every_minutes": settings.IncEveryMinutes,
			"full_every_days":   settings.FullEveryDays,
		},
		"stage_root":             cfg.StageRoot(),
		"stage_root_set":         boolInt(cfg.StageRootSet()),
		"state_dir":              cfg.StateDir(),
		"restore_backup":         cfg.RestoreBackup(),
		"datadir_owner":          cfg.DatadirOwner(),
		"datadir_owner_set":      boolInt(cfg.DatadirOwner() != ""),
		"datadir_owner_resolved": datadirOwner(resolvedDatadir),
		"mysql_restart_command":  append([]string{}, cfg.MysqlRestartCommand()...),
		"restore_roots":          append([]string{}, cfg.RestoreRoots()...),
		"ui": map[string]any{
			"bind": ui.Bind,
			"port": ui.Port,
			"auth": ui.Auth,
			"user": ui.User,
		},
	}

	replica := s.ReplicaInfo()

	return map[string]any{
		"version":  s.Version,
		"activity": s.activityLog(),
		"replica": map[string]any{
			"mode": cfg.ReplicaMode(),
			"on":   boolInt(replica.On),
			"why":  replica.Why,
		},
		"now":                  now,
		"password_set":         boolInt(cfg.PasswordSet()),
		"password_encryption":  cfg.PasswordScheme(),
		"needs_mysql_password": boolInt(s.NeedsMysqlPassword()),
		"password_key_file":    keyName,
		"password_source":      passwordSource,
		"xtrabackup":           s.XtrabackupVersion(),
		"xtrabackup_name":      filepath.Base(resolvedTool),
		"config":               configBlock,
		"backups":              backups,
		"job":                  running,
		"history":              history,
		"schedule": map[string]any{
			"enabled":           settings.Enabled,
			"inc_every_minutes": settings.IncEveryMinutes,
			"full_every_days":   settings.FullEveryDays,
			"last_full":         data["last_full"],
			"last_inc":          data["last_inc"],
			"failed_at":         data["failed_at"],
			"full_required":     s.schedule.FullRequired(),
			"next_inc_at":       nilIfZero(s.schedule.NextIncAt(settings)),
			"next_full_at":      nilIfZero(s.schedule.NextFullAt(settings)),
		},
	}
}

// --------------------------------------------------------------- scheduler ---

// Tick polls the running job and starts a scheduled backup when one is due.
func (s *Server) Tick() {
	now := time.Now().Unix()
	s.mu.Lock()
	if now-s.lastTick < 1 {
		s.mu.Unlock()
		return
	}
	s.lastTick = now
	s.mu.Unlock()

	s.markFinishedJobs()

	if s.jobs.CurrentJob() != nil {
		s.jobs.Poll()
		return
	}

	if !s.ScheduleEnabled {
		return
	}

	if s.NeedsMysqlPassword() {
		// Say why once, rather than attempting a backup that cannot connect every
		// time it comes due.
		s.mu.Lock()
		warned := s.warnedMysqlPassword
		s.warnedMysqlPassword = true
		s.mu.Unlock()
		if !warned {
			s.Log.Warn("the scheduler is paused until a MySQL password is stored: enter it in the UI, or export MYSQL_PWD and restart")
		}
		return
	}

	settings := s.Config.Schedule()
	due := s.schedule.Due(settings, time.Now())
	if due == "" {
		return
	}

	s.Log.Infof("scheduler starting %s backup", due)
	cfg := s.Config
	id, err := s.jobs.Start(due, "scheduled "+due+" backup", func(ctx context.Context, out *os.File) int {
		logger := log.New(cfg.LogFile(), false)
		logger.SetOutput(out, out)
		defer logger.Close()

		runner := run.New(logger, false)
		runner.Out = out
		runner.Ctx = ctx

		worker := backup.New(cfg, logger, runner)
		var rc int
		var err error
		if due == "full" {
			rc, err = worker.TakeFull()
		} else {
			rc, err = worker.TakeIncremental()
		}
		if rc == 0 && err == nil {
			// Apply retention after a backup that finished, so old chains do
			// not wait for someone to run prune by hand.
			pruneAfterScheduledBackup(worker, logger)
		}
		return result(rc, err, out)
	})
	if err != nil {
		s.Log.Errorf("scheduler could not start %s: %v", due, err)
		return
	}
	if due == "full" {
		if failures := s.schedule.IncFailures(); failures >= schedule.MaxIncFailures {
			s.Log.Warnf("running a full backup after %d failed incremental backups", failures)
		}
	}
	_ = s.schedule.Started(due, time.Time{})
	_ = id
}

// pruneAfterScheduledBackup applies the retention policy after a scheduled
// backup that finished. A prune problem is logged and does not change the
// backup result.
func pruneAfterScheduledBackup(worker *backup.Backup, logger *log.Logger) {
	worker.Yes = true
	rc, err := worker.Prune(0, false)
	if err != nil {
		logger.Warnf("automatic retention prune failed: %v", err)
		return
	}
	if rc != 0 {
		logger.Warn("automatic retention prune could not remove every old chain")
	}
}

// finishActivities ends activity lines whose jobs have finished. It runs on
// every tick, not only for new history, so a line left "started" by a restart
// is corrected without waiting for another action.
func finishActivities(stateDir string, history []map[string]any) {
	for _, entry := range history {
		id, _ := entry["id"].(string)
		status, _ := entry["status"].(string)
		switch status {
		case "ok", "failed", "cancelled":
			if id != "" {
				activity.Finish(stateDir, id, status)
			}
		}
	}
}

// lastJobID is the id of the newest finished job, or "".
func lastJobID(history []map[string]any) string {
	if len(history) == 0 {
		return ""
	}
	id, _ := history[len(history)-1]["id"].(string)
	return id
}

// trailingIncFailures counts the failed incremental jobs since the newest
// successful backup. It seeds the failure count on the first start after an
// upgrade, when the state file has no counter yet.
func trailingIncFailures(history []map[string]any) int64 {
	var failures int64
	for i := len(history) - 1; i >= 0; i-- {
		kind, _ := history[i]["kind"].(string)
		if kind != "inc" && kind != "full" {
			continue
		}
		status, _ := history[i]["status"].(string)
		if status == "ok" {
			break
		}
		if kind == "inc" && status == "failed" {
			failures++
		}
	}
	return failures
}

// markFinishedJobs updates the schedule from jobs that finished since the last
// tick, whether they were started by the UI, the CLI or the scheduler itself.
func (s *Server) markFinishedJobs() {
	history := s.jobs.HistoryList()
	finishActivities(s.Config.StateDir(), history)

	// Track the last handled job by id, not by list length: the history keeps
	// only 40 entries, so its length stops growing and a length index would
	// stop seeing new jobs.
	start := len(history)
	if s.historySeenID == "" {
		start = 0
	} else {
		for i := len(history) - 1; i >= 0; i-- {
			if id, _ := history[i]["id"].(string); id == s.historySeenID {
				start = i + 1
				break
			}
		}
	}

	for _, entry := range history[start:] {
		id, _ := entry["id"].(string)
		status, _ := entry["status"].(string)
		if id != "" {
			activity.Finish(s.Config.StateDir(), id, status)
		}

		kind, _ := entry["kind"].(string)
		if kind != "full" && kind != "inc" {
			continue
		}
		if status == "ok" {
			_ = s.schedule.Mark(kind, time.Time{})
			continue
		}
		_ = s.schedule.MarkFailed(kind, time.Time{})
		if kind == "inc" && s.schedule.IncFailures() >= schedule.MaxIncFailures {
			s.Log.Warnf("incremental backup failed %d times in a row; the scheduler will run a full backup", s.schedule.IncFailures())
		} else {
			s.Log.Warn("scheduled backup failed; will retry in 5 minutes")
		}
	}
	s.historySeenID = lastJobID(history)
}

// Run listens and serves until the process ends.
func (s *Server) Run() error {
	addr := s.bindAddr()
	port := s.Port
	if port == 0 {
		port = s.Config.UI().Port
	}
	if !s.Config.UI().Auth && !isLoopbackBind(addr) {
		return fmt.Errorf("ui.auth is false (no login), but the UI is bound to %s. Set ui.auth to 1, or bind it to 127.0.0.1", addr)
	}
	listen := net.JoinHostPort(addr, strconv.Itoa(port))
	if addr == "" {
		listen = ":" + strconv.Itoa(port)
	}

	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("cannot listen on %s:%d: %w", addr, port, err)
	}

	s.Log.Infof("xtrabackup UI: http://%s:%d  (config %s)", addr, port, s.Config.Path())
	if addr != "127.0.0.1" && addr != "localhost" && addr != "::1" {
		s.Log.Warnf("the UI is listening on %s, not loopback: keep it behind a VPN or an SSH tunnel, the login is the only thing in front of it", addr)
	}
	s.logLogin()

	go func() {
		for range time.Tick(time.Second) {
			s.Tick()
		}
	}()

	httpServer := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 20 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    32768,
	}
	return httpServer.Serve(listener)
}

// ----------------------------------------------------------------- internals --

// activityLog is the recent UI actions, newest first.
func (s *Server) activityLog() []activity.Entry {
	return activity.List(s.Config.StateDir(), 100)
}

func result(rc int, err error, out io.Writer) int {
	if err != nil {
		fmt.Fprintln(out, err.Error())
		return 1
	}
	return rc
}

func jsonInt(value any) (int64, bool) {
	switch number := value.(type) {
	case float64:
		return int64(number), number == float64(int64(number))
	case int64:
		return number, true
	case int:
		return int64(number), true
	case string:
		parsed, err := strconv.ParseInt(number, 10, 64)
		return parsed, err == nil
	case json.Number:
		parsed, err := number.Int64()
		return parsed, err == nil
	}
	return 0, false
}

func encodeJSON(data any) (string, error) {
	var builder strings.Builder
	encoder := json.NewEncoder(&builder)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(data); err != nil {
		return "", err
	}
	return strings.TrimRight(builder.String(), "\n"), nil
}

func stringList(value any) []any {
	var out []any
	if list, ok := value.([]any); ok {
		for _, item := range list {
			if text, ok := item.(string); ok && text != "" {
				out = append(out, text)
			}
		}
		return out
	}
	text, _ := value.(string)
	for _, part := range strings.Split(text, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func truthy(value any) bool {
	switch item := value.(type) {
	case bool:
		return item
	case string:
		return item != "" && item != "0" && item != "false"
	case float64:
		return item != 0
	case nil:
		return false
	}
	return true
}

func nilIfZero(value int64) any {
	if value == 0 {
		return nil
	}
	return value
}

func nilIf(unset bool, value int64) any {
	if unset {
		return nil
	}
	return value
}

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func flagNumber(value bool) int {
	if value {
		return 1
	}
	return 0
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func metaString(meta map[string]any, key string) (string, bool) {
	if meta == nil {
		return "", false
	}
	value, ok := meta[key].(string)
	return value, ok
}

func metaNumber(meta map[string]any, key string) (int64, bool) {
	if meta == nil {
		return 0, false
	}
	switch value := meta[key].(type) {
	case float64:
		return int64(value), true
	case int64:
		return value, true
	case int:
		return int64(value), true
	}
	return 0, false
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func writable(dir string) bool {
	probe, err := os.CreateTemp(dir, ".xtrachain-probe-")
	if err != nil {
		return false
	}
	name := probe.Name()
	probe.Close()
	_ = os.Remove(name)
	return true
}

func accountName() string {
	if current := os.Getenv("USER"); current != "" {
		return current
	}
	if current := os.Getenv("LOGNAME"); current != "" {
		return current
	}
	return fmt.Sprintf("uid %d", os.Getuid())
}
