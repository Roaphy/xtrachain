package server

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Roaphy/xtrachain/internal/config"
	"github.com/Roaphy/xtrachain/internal/log"
)

func limitServer(t *testing.T) *Server {
	t.Helper()

	dir := t.TempDir()
	cfg, err := config.New(map[string]any{"backup_root": filepath.Join(dir, "backups")}, "")
	if err != nil {
		t.Fatal(err)
	}
	return New(cfg, log.New(filepath.Join(dir, "xtrachain.log"), false), "", "test", "", 0, false)
}

// TestLoginLimitSurvivesRestart: the per-address counter is written to the
// state directory, so a restart does not hand the guesser a fresh allowance.
func TestLoginLimitSurvivesRestart(t *testing.T) {
	s := limitServer(t)
	for i := 0; i < 5; i++ {
		s.loginFailed("198.51.100.7")
	}
	if _, blocked := s.loginBlocked("198.51.100.7"); !blocked {
		t.Fatal("five failures should lock the address")
	}

	restarted := New(s.Config, s.Log, "", "test", "", 0, false)
	if _, blocked := restarted.loginBlocked("198.51.100.7"); !blocked {
		t.Fatal("the lock should survive a restart")
	}
}

// TestGlobalLoginLimit: guesses from many addresses still hit one cap, so a
// distributed attack cannot spread its failures for free.
func TestGlobalLoginLimit(t *testing.T) {
	s := limitServer(t)
	for i := 0; i < loginGlobalLimit; i++ {
		s.loginFailed(fmt.Sprintf("10.0.0.%d", i+1))
	}
	if _, blocked := s.loginBlocked("192.0.2.50"); !blocked {
		t.Fatal("the global cap should block a new address")
	}
}
