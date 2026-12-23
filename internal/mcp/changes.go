package mcp

import (
	"context"
	"encoding/json"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolChanges is kluzo_changes (docs/contracts/mcp.md#kluzo_changes).
const ToolChanges = "kluzo_changes"

// Changes is the output of kluzo_changes: what the milestone integrated since
// the worktree of the node was created, and who works in the same areas now.
type Changes struct {
	Since           string       `json:"since"`
	Tip             string       `json:"tip"`
	Integrated      []Integrated `json:"integrated"`
	ActiveInMyAreas []Active     `json:"active_in_my_areas"`
}

// Integrated is a node that reached the milestone after Since. Symbols is empty
// without a CodeMapper.
type Integrated struct {
	Issue   string    `json:"issue"`
	Title   string    `json:"title"`
	Files   []string  `json:"files"`
	Symbols []string  `json:"symbols"`
	Summary Untrusted `json:"summary"`
}

// Active is a node still running that touches areas of this one.
type Active struct {
	Issue string   `json:"issue"`
	State string   `json:"state"`
	Areas []string `json:"areas"`
}

// ChangesFn computes the answer of kluzo_changes at the time of the call: what
// was integrated is read when the agent asks, not when the session opened.
type ChangesFn func(ctx context.Context) (Changes, error)

// changesTool answers kluzo_changes. Slices are never null in the answer.
func (s *Session) changesTool(ctx context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	c, err := s.spec.Changes(ctx)
	if err != nil {
		s.record(ctx, ToolChanges, false)
		return toolError(errUnavailable, ToolChanges), nil
	}
	c.Integrated = nonNil(c.Integrated)
	for i := range c.Integrated {
		c.Integrated[i].Files = nonNil(c.Integrated[i].Files)
		c.Integrated[i].Symbols = nonNil(c.Integrated[i].Symbols)
	}
	c.ActiveInMyAreas = nonNil(c.ActiveInMyAreas)
	body, _ := json.Marshal(c) // plain data
	s.record(ctx, ToolChanges, true)
	return jsonText(string(body), false), nil
}
