package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// contextRepo makes a local git repository with two commits and returns its
// path and both commit ids.
func contextRepo(t *testing.T) (dir, first, second string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir, cmd.Env = dir, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q", "-b", "main")
	write("guide.md", "v1\n")
	write("sub/a.txt", "a\n")
	run("add", "-A")
	run("commit", "-q", "-m", "one")
	first = run("rev-parse", "HEAD")
	write("guide.md", "v2\n")
	run("add", "-A")
	run("commit", "-q", "-m", "two")
	return dir, first, run("rev-parse", "HEAD")
}

// kluzo plan copies each item of context: frozen into the workspace: the repo
// at its fixed commit, the folder as a copy, with the hash in the journal (AC2, AC3).
func TestPlanFreezesTheContext(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	repo, first, _ := contextRepo(t)
	folder := filepath.Join(filepath.Dir(e.dir), "docs", "specs")
	if err := os.MkdirAll(filepath.Join(folder, "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"one.md": "one\n", "deep/two.md": "two\n"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := filepath.Join(e.dir, "kluzo.yaml")
	raw, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	list := "\ncontext:\n  - { name: guide, repo: \"" + repo + "\", commit: \"" + first + "\" }\n  - { name: specs, path: \"docs/specs\" }\n"
	if err := os.WriteFile(cfg, append(raw, list...), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := PlanWorkspace{Host: e.host}.Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out.Dir, "context", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("guide/guide.md"); got != "v1\n" {
		t.Errorf("guide.md = %q, want the content at the fixed commit", got)
	}
	if got := read("specs/deep/two.md"); got != "two\n" {
		t.Errorf("two.md = %q", got)
	}
	if _, err := os.Stat(filepath.Join(out.Dir, "context", "guide", ".git")); !os.IsNotExist(err) {
		t.Errorf("the exported repository has a .git: %v", err)
	}
	// The copy is frozen: the project changing later does not reach it.
	if err := os.WriteFile(filepath.Join(folder, "one.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := read("specs/one.md"); got != "one\n" {
		t.Errorf("one.md = %q, want the frozen copy", got)
	}

	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	evs, err := o.db.Events(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var frozen []contracts.ContextFrozen
	for _, ev := range evs {
		if ev.Kind != contracts.EventContextFrozen {
			continue
		}
		var f contracts.ContextFrozen
		if err := json.Unmarshal(ev.Payload, &f); err != nil {
			t.Fatal(err)
		}
		frozen = append(frozen, f)
	}
	if len(frozen) != 2 {
		t.Fatalf("context.frozen events = %+v, want 2", frozen)
	}
	if g := frozen[0]; g.Name != "guide" || g.Kind != "repo" || g.Source != repo || g.Commit != first || len(g.Hash) != 64 {
		t.Errorf("guide = %+v", g)
	}
	hash, err := hashTree(filepath.Join(out.Dir, "context", "specs"))
	if err != nil {
		t.Fatal(err)
	}
	if g := frozen[1]; g.Name != "specs" || g.Kind != "folder" || g.Source != "docs/specs" || g.Commit != "" || g.Hash != hash {
		t.Errorf("specs = %+v, want hash %s", g, hash)
	}
}

// The hash follows the content and the names, and nothing else.
func TestHashTree(t *testing.T) {
	mk := func(files map[string]string) string {
		d := t.TempDir()
		for n, b := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(d, n)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, n), []byte(b), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		h, err := hashTree(d)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	a := mk(map[string]string{"x": "1", "d/y": "2"})
	if b := mk(map[string]string{"d/y": "2", "x": "1"}); a != b {
		t.Error("the same tree has two hashes")
	}
	for name, files := range map[string]map[string]string{
		"content": {"x": "1", "d/y": "3"},
		"name":    {"x": "1", "d/z": "2"},
		"extra":   {"x": "1", "d/y": "2", "w": ""},
	} {
		if mk(files) == a {
			t.Errorf("a changed %s keeps the hash", name)
		}
	}
	if len(a) != 64 {
		t.Errorf("hash = %q", a)
	}
}

// A commit the repository does not have, or a link in a folder, stops kluzo
// plan and leaves no workspace and no copy behind.
func TestPlanContextFailures(t *testing.T) {
	repo, _, _ := contextRepo(t)
	link := func(e workspaceEnv) {
		d := filepath.Join(filepath.Dir(e.dir), "docs", "linked")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/passwd", filepath.Join(d, "l")); err != nil {
			t.Fatal(err)
		}
	}
	for name, tt := range map[string]struct{ item, msg string }{
		"unknown commit": {`{ name: guide, repo: "` + repo + `", commit: "` + strings.Repeat("a", 40) + `" }`, "context \"guide\""},
		"link":           {`{ name: linked, path: "docs/linked" }`, "only folders and regular files"},
		"missing folder": {`{ name: gone, path: "docs/gone" }`, "context \"gone\""},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWorkspaceEnv(t)
			link(e)
			cfg := filepath.Join(e.dir, "kluzo.yaml")
			raw, err := os.ReadFile(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfg, append(raw, "\ncontext:\n  - "+tt.item+"\n"...), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err = PlanWorkspace{Host: e.host}.Execute(context.Background(), PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tt.msg) {
				t.Fatalf("plan = %v, want %q", err, tt.msg)
			}
			if _, err := os.Stat(filepath.Join(e.data, "kluzo", "workspaces")); err == nil {
				entries, _ := filepath.Glob(filepath.Join(e.data, "kluzo", "workspaces", "*", "*"))
				if len(entries) > 0 {
					t.Errorf("left behind: %v", entries)
				}
			}
		})
	}
}
