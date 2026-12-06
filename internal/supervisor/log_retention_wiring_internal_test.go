package supervisor

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// logsSupervisor is a supervisor with only what the log cleanup needs, and an
// old session log in its workspace.
func logsSupervisor(t *testing.T, retention string) (*Supervisor, string, *bytes.Buffer) {
	t.Helper()
	project, db, _, clk := testJournal(t)
	var out bytes.Buffer
	s := &Supervisor{d: Deps{DB: db, Clock: clk, Log: slog.New(slog.NewTextHandler(&out, nil))}}
	s.cfg.Dir = t.TempDir()
	s.cfg.Project = project
	s.cfg.Project.Config.Retention.Logs = retention
	log := filepath.Join(s.layout().SessionLogs(), "ss_1.log")
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := clk.Now().Add(-100 * 24 * time.Hour)
	if err := os.Chtimes(log, old, old); err != nil {
		t.Fatal(err)
	}
	return s, log, &out
}

// kluzo run cleans the logs when it starts, and returns nil.
func TestRunCleansTheLogsAtTheStart(t *testing.T) {
	s, log, _ := logsSupervisor(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("the old log is still there: %v", err)
	}
}

// A cleanup that fails is logged and does not fail the run.
func TestRunLogsAFailedLogCleanup(t *testing.T) {
	s, log, out := logsSupervisor(t, "soon")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Run(ctx); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if _, err := os.Stat(log); err != nil {
		t.Errorf("the log was touched: %v", err)
	}
	if !strings.Contains(out.String(), "cleanup of the logs failed") {
		t.Errorf("no warning logged: %q", out.String())
	}
}
