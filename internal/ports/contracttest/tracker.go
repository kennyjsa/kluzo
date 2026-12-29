package contracttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// RunTracker runs the Tracker contract against env.Tracker.
func RunTracker(t *testing.T, env Env) {
	t.Helper()
	ctx := context.Background()
	tr := env.Tracker

	newIssue := func(t *testing.T, name string) ports.Issue {
		t.Helper()
		is, err := tr.CreateIssue(ctx, ports.NewIssue{Title: env.Prefix + " " + name, Body: "body of " + name, MilestoneRef: env.Milestone}, env.Prefix+"/create/"+name)
		if err != nil {
			t.Fatalf("CreateIssue(%s): %v", name, err)
		}
		return is
	}

	t.Run("says who Kluzo is", func(t *testing.T) {
		login, err := tr.Whoami(ctx)
		if err != nil || login == "" {
			t.Fatalf("Whoami = %q, %v; want a login", login, err)
		}
		if again, _ := tr.Whoami(ctx); again != login {
			t.Errorf("Whoami changed between calls: %q then %q", login, again)
		}
	})

	t.Run("reads the milestone and its issues", func(t *testing.T) {
		a, b := newIssue(t, "read-a"), newIssue(t, "read-b")
		m, err := tr.Milestone(ctx, env.Milestone)
		if err != nil || m.Ref != env.Milestone || m.Title == "" || m.State != "open" {
			t.Fatalf("Milestone = %+v, %v", m, err)
		}
		issues, err := tr.MilestoneIssues(ctx, env.Milestone)
		if err != nil {
			t.Fatal(err)
		}
		refs := map[string]ports.Issue{}
		for _, is := range issues {
			refs[is.Ref] = is
		}
		for _, want := range []ports.Issue{a, b} {
			got, ok := refs[want.Ref]
			if !ok || got.Title != want.Title || got.Body != want.Body || got.State != "open" || got.MilestoneRef != env.Milestone {
				t.Errorf("MilestoneIssues[%s] = %+v, want %+v", want.Ref, got, want)
			}
		}
		byTitle, err := tr.MilestonesByTitle(ctx, m.Title)
		if err != nil || len(byTitle) != 1 || byTitle[0].Ref != env.Milestone || byTitle[0].Title != m.Title || byTitle[0].State != "open" {
			t.Errorf("MilestonesByTitle(%q) = %+v, %v; want the milestone %s only", m.Title, byTitle, err, env.Milestone)
		}
		for _, title := range []string{m.Title[:len(m.Title)-1], env.Prefix + " no such milestone"} {
			if none, err := tr.MilestonesByTitle(ctx, title); err != nil || len(none) != 0 {
				t.Errorf("MilestonesByTitle(%q) = %+v, %v; want none (only exact titles match)", title, none, err)
			}
		}
		one, err := tr.Issue(ctx, a.Ref)
		if err != nil || one.Ref != a.Ref || one.Body != "body of read-a" {
			t.Errorf("Issue = %+v, %v", one, err)
		}
	})

	t.Run("missing resources are ErrNotFound", func(t *testing.T) {
		for name, err := range map[string]error{
			"milestone": second(tr.Milestone(ctx, "999999")),
			"issue":     second(tr.Issue(ctx, "999999")),
			"close":     tr.CloseMilestone(ctx, "999999"),
		} {
			if !errors.Is(err, ports.ErrNotFound) || !ports.IsPermanent(err) {
				t.Errorf("%s: err = %v, want ErrNotFound (permanent)", name, err)
			}
		}
	})

	t.Run("CreateIssue is idempotent", func(t *testing.T) {
		first := newIssue(t, "idem-issue")
		again, err := tr.CreateIssue(ctx, ports.NewIssue{Title: "other title", Body: "other", MilestoneRef: env.Milestone}, env.Prefix+"/create/idem-issue")
		if err != nil || again.Ref != first.Ref {
			t.Fatalf("repeat = %+v, %v; want issue %s again", again, err, first.Ref)
		}
		if _, err := tr.CreateIssue(ctx, ports.NewIssue{Title: "x", Labels: []string{"orch/ready"}}, env.Prefix+"/create/bad-label"); !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("orch/* label at creation: err = %v, want ErrInvalid", err)
		}
	})

	RunTrackerWrite(t, WriteEnv{Tracker: tr, Prefix: env.Prefix, NewIssue: func(t *testing.T, name string) string { return newIssue(t, name).Ref }})

	t.Run("dependencies", func(t *testing.T) {
		a, b, c := newIssue(t, "dep-a"), newIssue(t, "dep-b"), newIssue(t, "dep-c")
		deps := []ports.Dependency{
			{FromRef: a.Ref, ToRef: c.Ref, Kind: contracts.EdgeBlocks},
			{FromRef: b.Ref, ToRef: c.Ref, Kind: contracts.EdgeContract},
		}
		for range 2 { // setting twice changes nothing
			if err := tr.SetDependencies(ctx, c.Ref, deps); err != nil {
				t.Fatal(err)
			}
		}
		got, err := tr.Dependencies(ctx, c.Ref)
		if err != nil {
			t.Fatal(err)
		}
		want := []ports.Dependency{
			{FromRef: a.Ref, ToRef: c.Ref, Kind: contracts.EdgeBlocks, Source: ports.SourceNative},
			{FromRef: b.Ref, ToRef: c.Ref, Kind: contracts.EdgeContract, Source: ports.SourceDescription},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("Dependencies (-want +got):\n%s", diff)
		}

		if err := tr.SetDependencies(ctx, c.Ref, deps[:1]); err != nil {
			t.Fatal(err)
		}
		got, _ = tr.Dependencies(ctx, c.Ref)
		if diff := cmp.Diff(want[:1], got); diff != "" {
			t.Errorf("after dropping the contract (-want +got):\n%s", diff)
		}
		if err := tr.SetDependencies(ctx, c.Ref, nil); err != nil {
			t.Fatal(err)
		}
		if got, _ = tr.Dependencies(ctx, c.Ref); len(got) != 0 {
			t.Errorf("after clearing: %+v", got)
		}
		if body := mustIssue(t, tr, c.Ref).Body; body != c.Body {
			t.Errorf("body after clearing = %q, want the original %q", body, c.Body)
		}

		self := []ports.Dependency{{FromRef: c.Ref, ToRef: c.Ref, Kind: contracts.EdgeBlocks}}
		if err := tr.SetDependencies(ctx, c.Ref, self); !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("self dependency: err = %v, want ErrInvalid", err)
		}
		ghost := []ports.Dependency{{FromRef: "999999", ToRef: c.Ref, Kind: contracts.EdgeBlocks}}
		if err := tr.SetDependencies(ctx, c.Ref, ghost); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("unknown blocker: err = %v, want ErrNotFound", err)
		}
	})

	t.Run("dependencies read the contract line of the description", func(t *testing.T) {
		a, b := newIssue(t, "line-a"), newIssue(t, "line-b")
		for i, form := range []string{"Contrato", "Contract", "contract"} {
			body := fmt.Sprintf("Does the thing.\n%s: #%s, #%s\nMore text.", form, a.Ref, b.Ref)
			is, err := tr.CreateIssue(ctx, ports.NewIssue{Title: fmt.Sprintf("%s line-%d", env.Prefix, i), Body: body, MilestoneRef: env.Milestone}, fmt.Sprintf("%s/create/line-%d", env.Prefix, i))
			if err != nil {
				t.Fatal(err)
			}
			got, err := tr.Dependencies(ctx, is.Ref)
			if err != nil {
				t.Fatal(err)
			}
			want := []ports.Dependency{
				{FromRef: a.Ref, ToRef: is.Ref, Kind: contracts.EdgeContract, Source: ports.SourceDescription},
				{FromRef: b.Ref, ToRef: is.Ref, Kind: contracts.EdgeContract, Source: ports.SourceDescription},
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("%q line (-want +got):\n%s", form, diff)
			}
		}
		// A line without any #n is ignored here: the core reports it as a problem of the plan.
		is, err := tr.CreateIssue(ctx, ports.NewIssue{Title: env.Prefix + " line-none", Body: "Contract: soon", MilestoneRef: env.Milestone}, env.Prefix+"/create/line-none")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := tr.Dependencies(ctx, is.Ref); err != nil || len(got) != 0 {
			t.Errorf("Dependencies of a line without reference = %+v, %v; want none", got, err)
		}
	})

	t.Run("changes follow the label events of the milestone", func(t *testing.T) {
		is := newIssue(t, "changes")
		env.settle(t)
		none, cursor, err := tr.Changes(ctx, env.Milestone, "")
		if err != nil || len(none) != 0 || cursor == "" {
			t.Fatalf("first poll = %v, %q, %v; want no changes and a cursor", none, cursor, err)
		}
		if err := tr.SetStateLabel(ctx, is.Ref, "orch/ready"); err != nil {
			t.Fatal(err)
		}
		if err := tr.SetStateLabel(ctx, is.Ref, "orch/running"); err != nil {
			t.Fatal(err)
		}
		env.settle(t)
		changes, next, err := tr.Changes(ctx, env.Milestone, cursor)
		if err != nil {
			t.Fatal(err)
		}
		me, err := tr.Whoami(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, c := range changes {
			if c.IssueRef == is.Ref {
				if c.Actor != me || c.At.IsZero() {
					t.Errorf("change %+v: want the actor %q (Whoami) and a time", c, me)
				}
				got = append(got, c.Kind+" "+c.Label)
			}
		}
		// Within one swap the tracker may order "unlabeled old" and "labeled new" either way.
		want := []string{"labeled orch/ready", "labeled orch/running", "unlabeled orch/ready"}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("changes = %q, want %q", got, want)
		}
		again, _, err := tr.Changes(ctx, env.Milestone, next)
		if err != nil || len(again) != 0 {
			t.Errorf("after the cursor: %v, %v; want nothing", again, err)
		}
	})

	// Last: it closes the milestone the other cases use.
	t.Run("CloseMilestone closes the milestone and a repeat is a success", func(t *testing.T) {
		for i := range 2 {
			if err := tr.CloseMilestone(ctx, env.Milestone); err != nil {
				t.Fatalf("CloseMilestone #%d: %v", i+1, err)
			}
			if m, err := tr.Milestone(ctx, env.Milestone); err != nil || m.State != "closed" {
				t.Fatalf("Milestone after CloseMilestone #%d = %+v, %v; want closed", i+1, m, err)
			}
		}
	})
}

func second[T any](_ T, err error) error { return err }

func mustIssue(t *testing.T, tr ports.Tracker, ref string) ports.Issue {
	t.Helper()
	is, err := tr.Issue(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	return is
}
