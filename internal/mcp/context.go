package mcp

import (
	"context"
	"encoding/json"
	"slices"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kennyjsa/kluzo/internal/prompt"
)

// ToolContext is kluzo_context (docs/contracts/mcp.md#kluzo_context).
const ToolContext = "kluzo_context"

// Untrusted is the envelope of a field with text from outside Kluzo
// (docs/contracts/mcp.md, docs/contracts/prompt.md).
type Untrusted struct {
	Trust  string `json:"trust"`
	Source string `json:"source"`
	Text   string `json:"text"`
}

// Wrap puts text from the given source in the untrusted envelope, sanitized.
func Wrap(source, text string) Untrusted {
	return Untrusted{Trust: "untrusted", Source: source, Text: prompt.Sanitize(text)}
}

// WorkContext is the output of kluzo_context. The supervisor builds it when it
// opens the session; every field with external text is an Untrusted.
type WorkContext struct {
	Workspace WorkspaceInfo `json:"workspace"`
	Node      NodeInfo      `json:"node"`
	Neighbors Neighbors     `json:"neighbors"`
	Previous  Previous      `json:"previous"`
	// Decisions are those the milestone took so far, by any node.
	Decisions []DecisionInfo `json:"decisions"`
	Budget    BudgetInfo     `json:"budget"`
	// Answers are the answers of people to the questions of this node, read
	// when the tool is called.
	Answers []AnswerInfo `json:"answers"`
}

// AnswersFn reads the answers of the node.
type AnswersFn func(ctx context.Context) ([]AnswerInfo, error)

// AnswerInfo is the answer of a person to a question of the node, in the
// untrusted envelope because a person wrote it.
type AnswerInfo struct {
	QuestionID string    `json:"question_id"`
	By         string    `json:"by"`
	Answer     Untrusted `json:"answer"`
}

// WorkspaceInfo names the milestone and its branch.
type WorkspaceInfo struct {
	Milestone string `json:"milestone"`
	Branch    string `json:"branch"`
}

// NodeInfo is the node the session works on.
type NodeInfo struct {
	Issue      string      `json:"issue"`
	Title      Untrusted   `json:"title"`
	Body       Untrusted   `json:"body"`
	Acceptance []Untrusted `json:"acceptance"`
	Areas      []string    `json:"areas"`
	Attempt    int         `json:"attempt"`
	Round      int         `json:"round"`
}

// Neighbors are the nodes around this one in the graph.
type Neighbors struct {
	BlockedBy  []Neighbor `json:"blocked_by"`
	Contracts  []Neighbor `json:"contracts"`
	Dependents []Neighbor `json:"dependents"`
}

// Neighbor is a node linked to this one.
type Neighbor struct {
	Issue string    `json:"issue"`
	State string    `json:"state"`
	Title Untrusted `json:"title"`
}

// Previous is why the current attempt or round exists.
type Previous struct {
	ReviewFindings []Untrusted `json:"review_findings"`
	GateFailures   []Untrusted `json:"gate_failures"`
	TriageNote     *Untrusted  `json:"triage_note"`
}

// DecisionInfo is a decision of the milestone: who took it and why, in the
// untrusted envelope because an agent wrote it.
type DecisionInfo struct {
	Issue     string    `json:"issue"`
	Role      string    `json:"role"`
	Title     Untrusted `json:"title"`
	Rationale Untrusted `json:"rationale"`
}

// BudgetInfo is what the node may still spend.
type BudgetInfo struct {
	RemainingUSDMicros int64 `json:"remaining_usd_micros"`
	RemainingMinutes   int   `json:"remaining_minutes"`
}

// contextTool answers kluzo_context from the context of the session. Slices
// are never null in the answer.
func (s *Session) contextTool(ctx context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	c := *s.spec.Context
	if s.spec.Answers != nil {
		var err error
		if c.Answers, err = s.spec.Answers(ctx); err != nil {
			s.record(ctx, ToolContext, false)
			return toolError(errUnavailable, ToolContext), nil
		}
	}
	c.Answers = nonNil(c.Answers)
	c.Node.Acceptance = nonNil(c.Node.Acceptance)
	c.Node.Areas = nonNil(c.Node.Areas)
	c.Neighbors.BlockedBy = nonNil(c.Neighbors.BlockedBy)
	c.Neighbors.Contracts = nonNil(c.Neighbors.Contracts)
	c.Neighbors.Dependents = nonNil(c.Neighbors.Dependents)
	c.Previous.ReviewFindings = nonNil(c.Previous.ReviewFindings)
	c.Previous.GateFailures = nonNil(c.Previous.GateFailures)
	c.Decisions = nonNil(c.Decisions)
	body, _ := json.Marshal(c) // plain data
	s.record(ctx, ToolContext, true)
	return jsonText(string(body), false), nil
}

func nonNil[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return slices.Clone(v)
}
