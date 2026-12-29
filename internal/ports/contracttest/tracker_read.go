package contracttest

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/kennyjsa/kluzo/internal/ports"
)

// TrackerReader is the read half of ports.Tracker.
type TrackerReader interface {
	Milestone(ctx context.Context, ref string) (ports.Milestone, error)
	MilestonesByTitle(ctx context.Context, title string) ([]ports.Milestone, error)
	MilestoneIssues(ctx context.Context, ref string) ([]ports.Issue, error)
	Issue(ctx context.Context, ref string) (ports.Issue, error)
	Dependencies(ctx context.Context, issueRef string) ([]ports.Dependency, error)
}

// ReadEnv is a tracker already holding the fixtures the read suite expects:
// the reads need no writes, so an adapter that only reads can run it.
type ReadEnv struct {
	Tracker TrackerReader
	// Milestone is the open milestone holding Issues, and the only one titled Title.
	Milestone ports.Milestone
	// Issues are every issue of the milestone, as Issue must return them.
	Issues []ports.Issue
	// Dependencies maps an issue ref to what Dependencies must return for it.
	Dependencies map[string][]ports.Dependency
}

// RunTrackerRead runs the read cases of the Tracker contract against env.
func RunTrackerRead(t *testing.T, env ReadEnv) {
	t.Helper()
	ctx := context.Background()
	tr := env.Tracker

	t.Run("reads the milestone", func(t *testing.T) {
		got, err := tr.Milestone(ctx, env.Milestone.Ref)
		if diff := cmp.Diff(env.Milestone, got); err != nil || diff != "" {
			t.Errorf("Milestone = %v (-want +got):\n%s", err, diff)
		}
	})

	t.Run("reads the issues of the milestone", func(t *testing.T) {
		got, err := tr.MilestoneIssues(ctx, env.Milestone.Ref)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(env.Issues, got); diff != "" {
			t.Errorf("MilestoneIssues (-want +got):\n%s", diff)
		}
		for _, want := range env.Issues {
			one, err := tr.Issue(ctx, want.Ref)
			if diff := cmp.Diff(want, one); err != nil || diff != "" {
				t.Errorf("Issue(%s) = %v (-want +got):\n%s", want.Ref, err, diff)
			}
		}
	})

	t.Run("finds milestones by exact title", func(t *testing.T) {
		got, err := tr.MilestonesByTitle(ctx, env.Milestone.Title)
		if diff := cmp.Diff([]ports.Milestone{env.Milestone}, got); err != nil || diff != "" {
			t.Errorf("MilestonesByTitle = %v (-want +got):\n%s", err, diff)
		}
		for _, title := range []string{env.Milestone.Title[:len(env.Milestone.Title)-1], "no such milestone"} {
			if none, err := tr.MilestonesByTitle(ctx, title); err != nil || len(none) != 0 {
				t.Errorf("MilestonesByTitle(%q) = %+v, %v; want none", title, none, err)
			}
		}
	})

	t.Run("missing resources are ErrNotFound", func(t *testing.T) {
		for name, err := range map[string]error{
			"milestone":        second(tr.Milestone(ctx, "999999")),
			"milestone issues": second(tr.MilestoneIssues(ctx, "999999")),
			"issue":            second(tr.Issue(ctx, "999999")),
			"dependencies":     second(tr.Dependencies(ctx, "999999")),
		} {
			if !errors.Is(err, ports.ErrNotFound) || !ports.IsPermanent(err) {
				t.Errorf("%s: err = %v, want ErrNotFound (permanent)", name, err)
			}
		}
	})

	t.Run("reads the dependencies", func(t *testing.T) {
		for _, is := range env.Issues { // an issue not in the map has none
			want := env.Dependencies[is.Ref]
			got, err := tr.Dependencies(ctx, is.Ref)
			if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); err != nil || diff != "" {
				t.Errorf("Dependencies(%s) = %v (-want +got):\n%s", is.Ref, err, diff)
			}
		}
	})
}
