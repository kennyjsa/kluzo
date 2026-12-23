package contracttest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/ports"
)

// TrackerWriter is the part of ports.Tracker the write suite exercises: labels
// and comments.
type TrackerWriter interface {
	Issue(ctx context.Context, ref string) (ports.Issue, error)
	SetStateLabel(ctx context.Context, issueRef string, label string) error
	AddLabels(ctx context.Context, issueRef string, labels []string) error
	Comment(ctx context.Context, issueRef string, body string, idemKey string) (ports.CommentRef, error)
	CommentsSince(ctx context.Context, issueRef string, cursor string) ([]ports.Comment, string, error)
}

// WriteEnv is a tracker the write suite may change. An adapter that cannot
// create issues yet supplies NewIssue itself.
type WriteEnv struct {
	Tracker TrackerWriter
	// Prefix makes every name the suite creates unique.
	Prefix string
	// NewIssue creates an open issue and returns its ref.
	NewIssue func(t *testing.T, name string) string
}

// RunTrackerWrite runs the label and comment cases of the Tracker contract.
func RunTrackerWrite(t *testing.T, env WriteEnv) {
	t.Helper()
	ctx := context.Background()
	tr := env.Tracker

	t.Run("writes to a missing issue are ErrNotFound", func(t *testing.T) {
		for name, err := range map[string]error{
			"comment":    second(tr.Comment(ctx, "999999", "x", env.Prefix+"/missing")),
			"label":      tr.SetStateLabel(ctx, "999999", "orch/ready"),
			"add labels": tr.AddLabels(ctx, "999999", []string{env.Prefix + "-area"}),
		} {
			if !errors.Is(err, ports.ErrNotFound) || !ports.IsPermanent(err) {
				t.Errorf("%s: err = %v, want ErrNotFound (permanent)", name, err)
			}
		}
	})

	t.Run("one orch label per issue", func(t *testing.T) {
		ref := env.NewIssue(t, "labels")
		if err := tr.AddLabels(ctx, ref, []string{env.Prefix + "-area", env.Prefix + "-area"}); err != nil {
			t.Fatal(err)
		}
		for _, label := range []string{"orch/ready", "orch/running", "orch/running"} {
			if err := tr.SetStateLabel(ctx, ref, label); err != nil {
				t.Fatalf("SetStateLabel(%s): %v", label, err)
			}
		}
		got, err := tr.Issue(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		labels := slices.Clone(got.Labels)
		slices.Sort(labels)
		if want := []string{"orch/running", env.Prefix + "-area"}; !slices.Equal(labels, sorted(want)) {
			t.Errorf("labels = %v, want %v", labels, sorted(want))
		}
		if err := tr.SetStateLabel(ctx, ref, "bug"); !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("SetStateLabel(bug): err = %v, want ErrInvalid", err)
		}
		if err := tr.AddLabels(ctx, ref, []string{"orch/done"}); !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("AddLabels(orch/done): err = %v, want ErrInvalid", err)
		}
	})

	t.Run("a comment is posted once per key", func(t *testing.T) {
		ref := env.NewIssue(t, "comments")
		key := env.Prefix + "/comment/1"
		first, err := tr.Comment(ctx, ref, "node is running", key)
		if err != nil || first.ID == "" {
			t.Fatalf("Comment = %+v, %v", first, err)
		}
		again, err := tr.Comment(ctx, ref, "node is running", key)
		if err != nil || again.ID != first.ID {
			t.Fatalf("repeat = %+v, %v; want comment %s again", again, err, first.ID)
		}
		if _, err := tr.Comment(ctx, ref, "node is in review", env.Prefix+"/comment/2"); err != nil {
			t.Fatal(err)
		}

		all, cursor, err := tr.CommentsSince(ctx, ref, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := bodies(all); !slices.Equal(got, []string{"node is running", "node is in review"}) {
			t.Fatalf("comments = %q (hidden markers must not leak into the body)", got)
		}
		if all[0].Author == "" || all[0].CreatedAt.IsZero() {
			t.Errorf("comment = %+v, want author and time", all[0])
		}
		none, next, err := tr.CommentsSince(ctx, ref, cursor)
		if err != nil || len(none) != 0 || next != cursor {
			t.Errorf("after the cursor: %v, %q, %v; want nothing and the same cursor", bodies(none), next, err)
		}
		if _, err := tr.Comment(ctx, ref, "third", env.Prefix+"/comment/3"); err != nil {
			t.Fatal(err)
		}
		news, next, err := tr.CommentsSince(ctx, ref, cursor)
		if err != nil || !slices.Equal(bodies(news), []string{"third"}) || next == cursor {
			t.Errorf("new comments = %q, cursor %q -> %q, %v", bodies(news), cursor, next, err)
		}
	})
}

func bodies(cs []ports.Comment) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = strings.TrimSpace(c.Body)
	}
	return out
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}
