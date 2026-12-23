package mcp

import (
	"context"
	"encoding/json"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// ToolDecision is kluzo_decision (docs/contracts/mcp.md#kluzo_decision).
const ToolDecision = "kluzo_decision"

// Decision is the validated input of kluzo_decision.
type Decision struct {
	Title     string `json:"title"`
	Rationale string `json:"rationale"`
}

// Decider records a decision of the session (decision.recorded) and returns
// its id.
type Decider func(ctx context.Context, d Decision) (id string, err error)

const decisionSchema = `{
  "type": "object",
  "required": ["title", "rationale"],
  "properties": {
    "title": {"type": "string", "minLength": 1},
    "rationale": {"type": "string", "minLength": 1}
  },
  "additionalProperties": false
}`

// decisionInput is the compiled input schema of kluzo_decision.
var decisionInput = func() *jsonschema.Schema {
	s, err := compile([]byte(decisionSchema))
	if err != nil {
		panic("kluzo_decision schema: " + err.Error()) // a constant: a bug, caught by every test
	}
	return s
}()

// decisionTool answers kluzo_decision: it records the decision and answers its
// id. The session goes on.
func (s *Session) decisionTool(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	var d Decision
	if res := s.intake(ctx, ToolDecision, decisionInput, req.Params.Arguments, &d); res != nil {
		return res, nil
	}
	id, err := s.spec.Decide(ctx, d)
	if err != nil {
		s.record(ctx, ToolDecision, false)
		return toolError(errUnavailable, ToolDecision), nil
	}
	s.record(ctx, ToolDecision, true)
	body, _ := json.Marshal(map[string]string{"decision_id": id}) // plain data
	return jsonText(string(body), false), nil
}
