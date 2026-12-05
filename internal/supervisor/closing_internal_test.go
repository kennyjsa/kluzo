package supervisor

import (
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/store"
)

// The PR milestone → main lists the nodes not delivered, each with why: who
// cancelled it and the failure or block it had before.
func TestPRBodyListsTheNodesNotDelivered(t *testing.T) {
	body := prBody("v0.1", []store.NodeRow{
		{IssueRef: "1", Title: "A", State: core.NodeIntegrated, MergedSHA: "0123456789abcdef"},
		{IssueRef: "2", Title: "B", State: core.NodeCancelled, BlockedDetail: "cancelled by kenny; it was failed: the session changed the repository outside its branch"},
		{IssueRef: "3", Title: "C", State: core.NodeCancelled, BlockedDetail: "cancelled by kenny"},
		{IssueRef: "4", Title: "D", State: core.NodeCancelled},
	})
	for _, want := range []string{
		"- Closes #1 A (merge 0123456789ab)\n",
		"### Not delivered\n\n" +
			"- #2 B: cancelled by kenny; it was failed: the session changed the repository outside its branch\n" +
			"- #3 C: cancelled by kenny\n" +
			"- #4 D: cancelled\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body:\n%s\nwant:\n%s", body, want)
		}
	}
	if strings.Contains(body, "Closes #2") || strings.Contains(body, "Closes #3") || strings.Contains(body, "Closes #4") {
		t.Errorf("a cancelled node must not be closed by the merge:\n%s", body)
	}
	if body := prBody("v0.1", []store.NodeRow{{IssueRef: "1", Title: "A", State: core.NodeIntegrated}}); strings.Contains(body, "Not delivered") {
		t.Errorf("a milestone delivered whole has no section of the nodes not delivered:\n%s", body)
	}
}
