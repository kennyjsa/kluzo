package supervisor_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Closing a workspace applies retention.logs: a log older than the term is
// removed, a recent one stays.
func TestClosingTheWorkspaceCleansTheLogs(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.dir, "ws", "logs", "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old, recent := filepath.Join(dir, "old.log"), filepath.Join(dir, "recent.log")
	for p, age := range map[string]time.Duration{old: 100 * 24 * time.Hour, recent: time.Hour} {
		if err := os.WriteFile(p, []byte("log\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mod := e.clock.Now().Add(-age)
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	e.cancelWorkspace()
	e.drain()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the old log is still there: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("the recent log was touched: %v", err)
	}
}
