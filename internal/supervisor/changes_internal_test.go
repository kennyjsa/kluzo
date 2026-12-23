package supervisor

import (
	"slices"
	"testing"

	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/mcp"
	"github.com/kennyjsa/kluzo/internal/store"
)

// AC1: active_in_my_areas lists the other nodes at work that share an area,
// with the areas they share.
func TestActiveInMyAreas(t *testing.T) {
	me := store.NodeRow{ID: "a", Areas: []string{"ui", "shared"}}
	nodes := []store.NodeRow{
		me,
		{ID: "b", IssueRef: "2", State: core.NodeRunning, Areas: []string{"shared", "billing"}},
		{ID: "c", IssueRef: "3", State: core.NodeRunning, Areas: []string{"billing"}},
		{ID: "d", IssueRef: "4", State: core.NodeIntegrated, Areas: []string{"ui"}},
		{ID: "e", IssueRef: "5", State: core.NodePlanned, Areas: []string{"ui"}},
	}
	got := activeIn(me, nodes)
	want := []mcp.Active{{Issue: "2", State: "running", Areas: []string{"shared"}}}
	if len(got) != 1 || got[0].Issue != want[0].Issue || got[0].State != want[0].State || !slices.Equal(got[0].Areas, want[0].Areas) {
		t.Errorf("activeIn = %+v, want %+v", got, want)
	}
}
