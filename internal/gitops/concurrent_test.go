package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Two sessions overlap: the one that starts second does not photograph the
// repository again, so what Kluzo wrote for another node in between is not
// taken as the state it must be left in.
func TestSnapshotSharedByOverlappingSessions(t *testing.T) {
	ctx := context.Background()
	r := newTamperRepo(t)
	first, err := r.g.Snapshot(ctx, r.repo)
	if err != nil {
		t.Fatal(err)
	}
	git(t, r.g, r.repo, "branch", "later") // Kluzo's own write, after the first session started
	second, err := r.g.Snapshot(ctx, r.repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := second.Refs["refs/heads/later"]; ok || second.Session == first.Session {
		t.Fatalf("second = %+v: want the state of the first, under a session of its own", second.Refs)
	}
	if err := r.g.Check(ctx, first, "refs/heads/later"); err != nil {
		t.Fatal(err)
	}
	if err := r.g.Check(ctx, second, "refs/heads/later"); err != nil {
		t.Fatal(err)
	}
	// Alone again: a new photograph.
	third, err := r.g.Snapshot(ctx, r.repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := third.Refs["refs/heads/later"]; !ok {
		t.Error("a session with none in flight must photograph the repository")
	}
	r.g.Release(third)
	if len(r.g.flight.active) != 0 || r.g.flight.shared.Refs != nil {
		t.Error("the flight is not empty after every session ended")
	}
}

func TestCheckWithTwoSessions(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		between func(t *testing.T, r tamperRepo) // what happens while both run
		tamper  bool
	}{
		{name: "commit of a node, merge, new dispatch and cleanup", between: func(t *testing.T, r tamperRepo) {
			commit(t, r.g, r.node, map[string]string{"n.txt": "n\n"})
			git(t, r.g, r.repo, "branch", "node/2", "main") // a new dispatch
			git(t, r.g, r.repo, "update-ref", "refs/heads/node/1", git(t, r.g, r.node, "rev-parse", "HEAD"))
			git(t, r.g, r.repo, "update-ref", "refs/kluzo/fetched/x", "main")
			git(t, r.g, r.repo, "worktree", "remove", "--force", r.node)
			git(t, r.g, r.repo, "branch", "-D", "node/1") // cleanup of an integrated node
		}},
		{name: "main moved", tamper: true, between: func(t *testing.T, r tamperRepo) {
			git(t, r.g, r.repo, "update-ref", "refs/heads/main", r.old)
		}},
		{name: "tag created", tamper: true, between: func(t *testing.T, r tamperRepo) {
			git(t, r.g, r.repo, "tag", "v9")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newTamperRepo(t)
			a, err := r.g.Snapshot(ctx, r.repo)
			if err != nil {
				t.Fatal(err)
			}
			b, err := r.g.Snapshot(ctx, r.repo)
			if err != nil {
				t.Fatal(err)
			}
			main := git(t, r.g, r.repo, "rev-parse", "refs/heads/main")
			tt.between(t, r)
			allowed := []string{"refs/heads/node/1", "refs/heads/node/2"}
			errA, errB := r.g.Check(ctx, a, allowed...), r.g.Check(ctx, b, allowed...)
			if tt.tamper != errors.Is(errA, ErrTampered) || tt.tamper != errors.Is(errB, ErrTampered) {
				t.Fatalf("Check = %v and %v, want tampering %v for both", errA, errB, tt.tamper)
			}
			if got := git(t, r.g, r.repo, "rev-parse", "refs/heads/main"); got != main {
				t.Errorf("main = %s, want it restored to %s", got, main)
			}
			if tt.tamper && strings.TrimSpace(git(t, r.g, r.repo, "tag", "--list")) != "" {
				t.Error("the tag was not removed")
			}
		})
	}
}

// A config changed before the second session starts is restored to the
// original: the second session shares the state of the first.
func TestConfigChangedBeforeTheSecondSession(t *testing.T) {
	ctx := context.Background()
	r := newTamperRepo(t)
	orig, err := os.ReadFile(filepath.Join(r.common, "config"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := r.g.Snapshot(ctx, r.repo)
	git(t, r.g, r.node, "config", "core.sshCommand", "touch /tmp/pwned")
	b, err := r.g.Snapshot(ctx, r.repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.g.Check(ctx, b); !errors.Is(err, ErrTampered) {
		t.Fatalf("Check(b) = %v", err)
	}
	if err := r.g.Check(ctx, a); !errors.Is(err, ErrTampered) {
		t.Fatalf("Check(a) = %v, want the tampering found by the other Check", err)
	}
	if got, _ := os.ReadFile(filepath.Join(r.common, "config")); string(got) != string(orig) {
		t.Errorf("config = %q, want the original", got)
	}
}

// A url.*.insteadOf in the config of the repository does not divert the push,
// the fetch or the ls-remote, with or without a token, and what was fetched
// is copied to the repository.
func TestRemoteIgnoresTheRepositoryConfig(t *testing.T) {
	ctx := context.Background()
	for _, token := range []string{"", "ghs_secret"} {
		g := newGit()
		repo, r := withRemote(t, g)
		r.Token = token
		decoy := filepath.Join(t.TempDir(), "decoy.git")
		git(t, g, repo, "init", "-q", "--bare", decoy)
		git(t, g, repo, "config", "url."+decoy+".insteadOf", r.URL)

		git(t, g, repo, "checkout", "-q", "milestone/v1")
		tip := commit(t, g, repo, map[string]string{"a.txt": "a\n"})
		git(t, g, repo, "checkout", "-q", "main")
		if err := g.Push(ctx, repo, r, "refs/heads/milestone/v1:refs/heads/milestone/v1"); err != nil {
			t.Fatal(err)
		}
		if got := git(t, g, r.URL, "rev-parse", "refs/heads/milestone/v1"); got != tip {
			t.Errorf("remote milestone = %s, want %s", got, tip)
		}
		if out := git(t, g, decoy, "for-each-ref"); out != "" {
			t.Errorf("the push went to the decoy: %s", out)
		}
		got, err := g.RemoteBranches(ctx, r, "milestone/v1", "nope")
		if err != nil || len(got) != 1 {
			t.Errorf("RemoteBranches = %v, %v: ls-remote read the decoy", got, err)
		}

		other := filepath.Join(t.TempDir(), "other")
		git(t, g, filepath.Dir(other), "clone", "-q", "-b", "milestone/v1", r.URL, other)
		remote := commit(t, g, other, map[string]string{"b.txt": "b\n"})
		git(t, g, other, "push", "-q", "origin", "milestone/v1")
		if err := g.fetchBranch(ctx, repo, r, "refs/heads/milestone/v1", "milestone/v1"); err != nil {
			t.Fatal(err)
		}
		if got := git(t, g, repo, "rev-parse", "refs/kluzo/fetched/milestone/v1"); got != remote {
			t.Errorf("fetched = %s, want %s", got, remote)
		}
		if exists(filepath.Join(repo, "FETCH_HEAD")) || exists(filepath.Join(repo, ".git", "FETCH_HEAD")) {
			t.Error("the fetch wrote into the repository")
		}
	}
}
