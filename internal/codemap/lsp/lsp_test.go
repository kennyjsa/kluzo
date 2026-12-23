package lsp_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/codemap/lsp"
	"github.com/kennyjsa/kluzo/internal/platform/exec"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/contracttest"
)

const slotGo = `package agenda

// Slot is a time slot.
type Slot struct{ Start int }

// NewSlot returns a slot.
func NewSlot(start int) Slot {
	return Slot{Start: start}
}
`

const mainGo = `package main

import "example.com/sample/agenda"

func Run() int {
	return agenda.NewSlot(3).Start
}

func main() { Run() }
`

// repo creates a git repository of the sample module and returns it with its
// first commit.
func repo(t *testing.T) (dir, tip string) {
	t.Helper()
	dir = t.TempDir()
	write(t, dir, "go.mod", "module example.com/sample\n\ngo 1.22\n")
	write(t, dir, "agenda/slot.go", slotGo)
	write(t, dir, "main.go", mainGo)
	git(t, dir, "init", "-q")
	return dir, commit(t, dir)
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Run(context.Background(), exec.Spec{Bin: "git", Dir: dir, Env: env(),
		Args: append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)})
	if err != nil || out.Status.Code != 0 {
		t.Fatalf("git %v: %v %s", args, err, out.Stderr)
	}
	return strings.TrimSpace(out.Stdout)
}

func commit(t *testing.T, dir string) string {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "c")
	return git(t, dir, "rev-parse", "HEAD")
}

func env() []string { return os.Environ() }

// mapper skips the test when gopls is not installed.
func mapper(t *testing.T, repo string) *lsp.Mapper {
	t.Helper()
	if _, err := lsp.Version(context.Background(), env()); err != nil {
		t.Skipf("gopls is not installed (go install golang.org/x/tools/gopls@v%s): %v", lsp.PinnedVersion, err)
	}
	m := lsp.New(lsp.Config{Repo: repo, Dir: filepath.Join(t.TempDir(), "snapshot"), Env: env(), Exclude: []string{"vendor/**"}})
	t.Cleanup(m.Close)
	return m
}

var known = ports.Symbol{Symbol: "agenda.NewSlot", Kind: "func", Path: "agenda/slot.go", Line: 7, Signature: "func NewSlot(start int) Slot"}

func TestContract(t *testing.T) {
	dir, tip := repo(t)
	contracttest.RunCodeMapper(t, contracttest.CodeMapperEnv{
		Mapper: mapper(t, dir), Tip: tip, Known: known,
		Caller: ports.Ref{Symbol: "main.Run", Path: "main.go", Line: 6},
	})
}

func TestIncrementalUpdate(t *testing.T) {
	dir, tip := repo(t)
	m := mapper(t, dir)
	ctx := context.Background()
	if err := m.Update(ctx, tip); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "agenda/slot.go", slotGo+"\n// End is the end of a slot.\nfunc End(s Slot) int { return s.Start + 1 }\n")
	write(t, dir, "extra/extra.go", "package extra\n\nfunc Extra() {}\n")
	if err := os.Remove(filepath.Join(dir, "main.go")); err != nil {
		t.Fatal(err)
	}
	next := commit(t, dir)
	if err := m.Update(ctx, next); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{"agenda.End": 1, "extra.Extra": 1, "main.Run": 0, "agenda.NewSlot": 1} {
		got, err := m.Find(ctx, ports.FindQuery{Query: q})
		if err != nil || len(got) != want {
			t.Errorf("Find(%q) after the update = %v, %v; want %d", q, got, err, want)
		}
	}
	callers, err := m.Refs(ctx, ports.RefsQuery{Symbol: "agenda.NewSlot", Direction: ports.RefsCallers})
	if err != nil || len(callers) != 0 {
		t.Errorf("callers after main.go is gone = %v, %v; want none", callers, err)
	}
	if err := m.Update(ctx, tip); err != nil { // back: the snapshot follows
		t.Fatal(err)
	}
	if got, _ := m.Find(ctx, ports.FindQuery{Query: "agenda.End"}); len(got) != 0 {
		t.Errorf("Find(agenda.End) at the first commit = %v; want none", got)
	}
}

func TestMapOrdersByDefinitions(t *testing.T) {
	dir, tip := repo(t)
	m := mapper(t, dir)
	if err := m.Update(context.Background(), tip); err != nil {
		t.Fatal(err)
	}
	got, err := m.Map(context.Background(), ports.MapQuery{})
	if err != nil || !strings.HasPrefix(got, "agenda/slot.go\n  type Slot struct{ Start int }\n  func NewSlot(start int) Slot\n") {
		t.Errorf("Map = %q, %v; want the file with more definitions first", got, err)
	}
}

func TestVersionMatchesPin(t *testing.T) {
	v, err := lsp.Version(context.Background(), env())
	if err != nil {
		t.Skipf("gopls is not installed: %v", err)
	}
	if v != lsp.PinnedVersion {
		t.Errorf("gopls is %s, the pin is %s", v, lsp.PinnedVersion)
	}
}
