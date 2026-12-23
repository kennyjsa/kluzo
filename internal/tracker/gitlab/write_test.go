package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/platform/redact/redacttest"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/contracttest"
)

func (h *harness) writeEnv() contracttest.WriteEnv {
	ms := h.f.addMilestone("write", "active")
	return contracttest.WriteEnv{
		Tracker: h.a,
		Prefix:  "kt",
		NewIssue: func(t *testing.T, name string) string {
			t.Helper()
			return itoa(h.f.addIssue(ms, name, "body of "+name, "opened"))
		},
	}
}

func TestAdapterPassesTheWriteContract(t *testing.T) {
	contracttest.RunTrackerWrite(t, newHarness(t).writeEnv())
}

// The notes GitLab writes for its own events are not comments, and the marker
// stays out of what a reader gets.
func TestCommentsLeaveOutSystemNotesAndMarkers(t *testing.T) {
	h := newHarness(t)
	env := h.writeEnv()
	ctx := context.Background()
	ref := env.NewIssue(t, "notes")
	if err := h.a.SetStateLabel(ctx, ref, "orch/ready"); err != nil { // leaves a system note
		t.Fatal(err)
	}
	if _, err := h.a.Comment(ctx, ref, "hello", "kt/1"); err != nil {
		t.Fatal(err)
	}
	got, cursor, err := h.a.CommentsSince(ctx, ref, "")
	if err != nil || len(got) != 1 || got[0].Body != "hello" || got[0].Author != "kluzo-bot" {
		t.Fatalf("CommentsSince = %+v, %v", got, err)
	}
	if _, _, err := h.a.CommentsSince(ctx, ref, "x"); err == nil {
		t.Error("a cursor that is not a number must fail")
	}
	if err := h.a.SetStateLabel(ctx, ref, "orch/running"); err != nil { // a later system note
		t.Fatal(err)
	}
	if more, next, err := h.a.CommentsSince(ctx, ref, cursor); err != nil || len(more) != 0 || next != cursor {
		t.Errorf("after a system note: %+v, %q, %v; want nothing and the same cursor", more, next, err)
	}
}

func TestStateLabelIsOneRequestAndRepeatsAreFree(t *testing.T) {
	h := newHarness(t)
	ref := h.writeEnv().NewIssue(t, "swap")
	ctx := context.Background()
	if err := h.a.AddLabels(ctx, ref, []string{"area/web"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"orch/ready", "orch/running"} {
		if err := h.a.SetStateLabel(ctx, ref, l); err != nil {
			t.Fatal(err)
		}
	}
	before := len(h.f.requests)
	if err := h.a.SetStateLabel(ctx, ref, "orch/running"); err != nil {
		t.Fatal(err)
	}
	if puts := h.f.requests[before:]; len(puts) != 1 || !strings.Contains(puts[0], "/issues/"+ref) {
		t.Errorf("a repeat made %v; want only the read of the issue", puts)
	}
	is, _ := h.a.Issue(ctx, ref)
	if slices.Sort(is.Labels); !slices.Equal(is.Labels, []string{"area/web", "orch/running"}) {
		t.Errorf("labels = %v", is.Labels)
	}
}

// Whatever the server echoes back, no operation exposes the token.
func TestWriteErrorsNeverCarryTheToken(t *testing.T) {
	h := newHarness(t)
	ref := h.writeEnv().NewIssue(t, "leak")
	ign := func(_ any, err error) error { return err }
	calls := map[string]func(context.Context) error{
		"SetStateLabel": func(ctx context.Context) error { return h.a.SetStateLabel(ctx, ref, "orch/ready") },
		"AddLabels":     func(ctx context.Context) error { return h.a.AddLabels(ctx, ref, []string{"bug"}) },
		"Comment":       func(ctx context.Context) error { return ign(h.a.Comment(ctx, ref, "b", "k")) },
		"CommentsSince": func(ctx context.Context) error { _, _, err := h.a.CommentsSince(ctx, ref, ""); return err },
		"Milestone":     func(ctx context.Context) error { return ign(h.a.Milestone(ctx, "100")) },
		"Issue":         func(ctx context.Context) error { return ign(h.a.Issue(ctx, ref)) },
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusInternalServerError} {
		h.f.mu.Lock()
		h.f.echo = fmt.Sprintf("rejected %s", fakeToken)
		h.f.failWith = status
		h.f.mu.Unlock()
		for name, call := range calls {
			t.Run(fmt.Sprintf("%d/%s", status, name), func(t *testing.T) {
				err := call(context.Background())
				if err == nil {
					t.Fatal("want an error")
				}
				if found := redacttest.Leaks(err, []string{fakeToken}); len(found) > 0 {
					t.Errorf("leak: %v\nerror: %v", found, err)
				}
				if status == http.StatusNotFound && !ports.IsPermanent(err) {
					t.Errorf("err = %v, want a permanent error", err)
				}
			})
		}
	}
}
