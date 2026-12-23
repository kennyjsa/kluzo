package mcp

import (
	"context"
	"encoding/json"
	"slices"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// ToolPropose is kluzo_propose_node (docs/contracts/mcp.md#kluzo_propose_node).
const ToolPropose = "kluzo_propose_node"

// Proposal kinds of kluzo_propose_node.
const (
	ProposeNewNode = "new_node"
	ProposeSplit   = "split"
	ProposeEdge    = "edge"
)

// Proposal is the validated input of kluzo_propose_node, and the payload of
// the proposal.created it becomes.
type Proposal struct {
	Kind     string    `json:"kind"`
	Title    string    `json:"title,omitempty"`
	Why      string    `json:"why"`
	Areas    []string  `json:"areas,omitempty"`
	Blocking bool      `json:"blocking,omitempty"`
	Subtasks []Subtask `json:"subtasks_as_nodes,omitempty"` // split
	From     string    `json:"from,omitempty"`              // edge
	To       string    `json:"to,omitempty"`                // edge
	EdgeKind string    `json:"edge_kind,omitempty"`         // edge
}

// Subtask is a node a split proposal would create.
type Subtask struct {
	Title string `json:"title"`
	Why   string `json:"why,omitempty"`
}

// Proposer stores a proposal of the session as pending and returns its id.
// Nothing is created in the tracker: that waits for a human decision.
type Proposer func(ctx context.Context, p Proposal) (id string, err error)

const proposeSchema = `{
  "type": "object",
  "required": ["kind", "why"],
  "properties": {
    "kind": {"enum": ["new_node", "split", "edge"]},
    "title": {"type": "string", "minLength": 1},
    "why": {"type": "string", "minLength": 1},
    "areas": {"type": "array", "items": {"type": "string", "minLength": 1}},
    "blocking": {"type": "boolean"},
    "subtasks_as_nodes": {"type": "array", "minItems": 1, "items": {
      "type": "object", "required": ["title"], "additionalProperties": false,
      "properties": {"title": {"type": "string", "minLength": 1}, "why": {"type": "string"}}}},
    "from": {"type": "string", "minLength": 1},
    "to": {"type": "string", "minLength": 1},
    "edge_kind": {"enum": ["blocks", "contract", "conflict"]}
  },
  "additionalProperties": false,
  "allOf": [
    {"if": {"properties": {"kind": {"const": "new_node"}}, "required": ["kind"]}, "then": {"required": ["title"], "not": {"anyOf": [{"required": ["subtasks_as_nodes"]}, {"required": ["from"]}, {"required": ["to"]}, {"required": ["edge_kind"]}]}}},
    {"if": {"properties": {"kind": {"const": "split"}}, "required": ["kind"]}, "then": {"required": ["title", "subtasks_as_nodes"], "not": {"anyOf": [{"required": ["from"]}, {"required": ["to"]}, {"required": ["edge_kind"]}]}}},
    {"if": {"properties": {"kind": {"const": "edge"}}, "required": ["kind"]}, "then": {"required": ["from", "to", "edge_kind"], "not": {"anyOf": [{"required": ["title"]}, {"required": ["areas"]}, {"required": ["subtasks_as_nodes"]}]}}}
  ]
}`

// proposeInput is the compiled input schema of kluzo_propose_node.
var proposeInput = func() *jsonschema.Schema {
	s, err := compile([]byte(proposeSchema))
	if err != nil {
		panic("kluzo_propose_node schema: " + err.Error()) // a constant: a bug, caught by every test
	}
	return s
}()

// proposeTool answers kluzo_propose_node: it validates the input, stores the
// proposal as pending through the session's Proposer and, when it blocks, ends
// the session: the node waits for the decision (reason proposal).
func (s *Session) proposeTool(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	var p Proposal
	if res := s.intake(ctx, ToolPropose, proposeInput, req.Params.Arguments, &p); res != nil {
		return res, nil
	}
	id, err := s.spec.Propose(ctx, p)
	if err != nil {
		s.record(ctx, ToolPropose, false)
		return toolError(errUnavailable, ToolPropose), nil
	}
	if p.Blocking {
		s.endBlocking(func(o *Outcome) { o.Proposed = true })
	}
	s.record(ctx, ToolPropose, true)
	body, _ := json.Marshal(map[string]string{"proposal_id": id, "state": contracts.ProposalPending}) // plain data
	return jsonText(string(body), false), nil
}

// intake is what the tools that act on the world share: refuse a closed
// session, validate the arguments against the schema and decode them into v.
// A non-nil result is the refusal to answer with, already recorded.
func (s *Session) intake(ctx context.Context, tool string, schema *jsonschema.Schema, args json.RawMessage, v any) *sdk.CallToolResult {
	s.mu.Lock()
	closed := s.finished
	s.mu.Unlock()
	if closed {
		s.record(ctx, tool, false)
		return toolError(errSessionClosed, tool)
	}
	if errs := validateWith(schema, args); len(errs) > 0 {
		s.record(ctx, tool, false)
		return invalidInput(tool, errs)
	}
	if err := json.Unmarshal(args, v); err != nil { // the schema passed: plain data
		s.record(ctx, tool, false)
		return invalidInput(tool, []string{"$: " + err.Error()})
	}
	return nil
}

// endBlocking ends the session with no result, marking in the outcome why: the
// node waits for a person.
func (s *Session) endBlocking(mark func(*Outcome)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.finished {
		mark(&s.outcome)
		s.finish()
	}
}

// invalidInput is the invalid_input error with what is wrong in the input.
func invalidInput(tool string, errs []string) *sdk.CallToolResult {
	body, _ := json.Marshal(map[string]any{"error": errInvalidInput, "tool": tool, "errors": errs}) // plain data
	return jsonText(string(body), true)
}

// proposes reports whether the session serves kluzo_propose_node: the role
// declares it and the supervisor gave the session a place to store proposals.
func (s *Session) proposes() bool {
	return s.spec.Propose != nil && slices.Contains(s.spec.Tools, ToolPropose)
}
