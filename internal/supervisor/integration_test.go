//go:build integration

package supervisor_test

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/platform/redact"
	"github.com/kennyjsa/kluzo/internal/platform/text"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
	"github.com/kennyjsa/kluzo/internal/runtime/claudecode"
	"github.com/kennyjsa/kluzo/internal/store"
)

// A trivial node run for real: the implementer and the reviewer are Claude
// Code sessions (haiku), in a temporary repository, with the in-memory
// tracker and gates. It runs only when KLUZO_IT_NODE=1 and a model credential
// for a synthetic HOME is set (CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY),
// and the node may spend at most US$ 0.30.
//
//	KLUZO_IT_NODE=1 CLAUDE_CODE_OAUTH_TOKEN=... go test -tags integration -run TestIntegrationNode -v ./internal/supervisor/
func TestIntegrationNode(t *testing.T) {
	cred := claudecode.Credential{Name: "CLAUDE_CODE_OAUTH_TOKEN", Value: os.Getenv("CLAUDE_CODE_OAUTH_TOKEN")}
	if cred.Value == "" {
		cred = claudecode.Credential{Name: "ANTHROPIC_API_KEY", Value: os.Getenv("ANTHROPIC_API_KEY")}
	}
	if os.Getenv("KLUZO_IT_NODE") != "1" || cred.Value == "" {
		t.Skip("KLUZO_IT_NODE=1 and CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY are not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	dir := t.TempDir()
	makeRepo(t, filepath.Join(dir, "repo"))
	newRemote(t, dir)
	db := openDB(t, filepath.Join(dir, "state.db"))
	gen := ids.NewGenerator(rand.Reader)
	tracker := fakes.NewTracker(clock.System{})
	issue, err := tracker.CreateIssue(ctx, ports.NewIssue{Title: "Hello file", Body: "Create the file hello.txt at the root of the repository with the single line: hello"}, "it")
	if err != nil {
		t.Fatal(err)
	}
	node := seed(t, db, gen, issue.Ref, 300_000)
	rt := claudecode.New(claudecode.Config{
		Home: filepath.Join(dir, "ws", "home"), ConfigDir: filepath.Join(dir, "cfg"), LogDir: filepath.Join(dir, "logs"),
		ParentEnv: os.Environ(), Credential: cred, Clock: clock.System{},
	})
	if _, err := rt.Check(ctx); err != nil {
		t.Fatal(err)
	}
	sup := buildWith(t, dir, deps{db: db, clock: clock.System{}, ids: gen, tracker: tracker, runtime: rt, gates: fakes.NewGates(), notifier: &fakes.Notifier{}}, issue.Ref, "haiku")
	for i := 0; i < 100; i++ {
		busy, err := sup.Step(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !busy {
			break
		}
	}
	e := &env{t: t, db: db, node: node}
	n, _ := e.nodeRow()
	t.Logf("node %s (%s), attempt %d round %d, cost US$ %.4f, moves %v", n.State, n.BlockedReason, n.Attempt, n.Round, float64(n.CostUSDMicros)/1e6, e.moves())
	if n.State != core.NodeIntegrated {
		diagnose(t, e, filepath.Join(dir, "logs"), redact.New(cred.Value))
		t.Errorf("node = %s, want integrated", n.State)
	}
}

// streamTail is how many lines of the end of the session stream a failed run
// prints, and lineMax the longest line it prints.
const (
	streamTail = 40
	lineMax    = 600
)

// diagnose prints why the node did not integrate, so nothing stays only in the
// temporary directory: the detail of the block, the journal events of the
// node and the end of the stream of its last session, redacted.
func diagnose(t *testing.T, e *env, logs string, rd *redact.Redactor) {
	t.Helper()
	n, _ := e.nodeRow()
	t.Logf("node %s (%s): %s", n.State, n.BlockedReason, n.BlockedDetail)
	evs, err := e.db.Events(context.Background(), 0, 0)
	if err != nil {
		t.Logf("read the journal: %v", err)
	}
	t.Log("journal of the node:")
	for _, ev := range evs {
		if ev.NodeID == e.node {
			t.Logf("  %d %s %s %s", ev.Seq, ev.Kind, ev.SessionID, text.Clip(rd.String(string(ev.Payload)), lineMax, text.Ellipsis))
		}
	}
	snap, err := e.db.Snapshot(context.Background())
	if err != nil {
		t.Logf("read the sessions: %v", err)
		return
	}
	var last *store.SessionRow
	for i, s := range snap.Sessions {
		if s.NodeID == e.node && (last == nil || s.StartedAt >= last.StartedAt) {
			last = &snap.Sessions[i]
		}
	}
	if last == nil {
		t.Log("the node ran no session")
		return
	}
	tail(t, filepath.Join(logs, last.ID+".jsonl"), last.Role, rd)
}

// tail prints the end of a session stream, redacted.
func tail(t *testing.T, path, role string, rd *redact.Redactor) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Logf("stream of the %s session: %v", role, err)
		return
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	t.Logf("end of the stream of the %s session (%s, last %d of %d lines):", role, filepath.Base(path), min(streamTail, len(lines)), len(lines))
	for _, l := range lines[max(0, len(lines)-streamTail):] {
		t.Logf("  %s", text.Clip(rd.String(l), lineMax, text.Ellipsis))
	}
}
