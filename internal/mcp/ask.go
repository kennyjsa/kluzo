package mcp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/guard"
)

// ToolAsk is kluzo_ask (docs/contracts/mcp.md#kluzo_ask).
const ToolAsk = "kluzo_ask"

// maxSnippetLines bounds the code a question quotes.
const maxSnippetLines = 60

// Question is the validated input of kluzo_ask. Snippet.Text is filled by the
// session from the worktree, redacted: the agent only names the range.
type Question struct {
	Question string             `json:"question"`
	Why      string             `json:"why"`
	Options  []string           `json:"options,omitempty"`
	Snippet  *contracts.Snippet `json:"snippet,omitempty"`
	Blocking bool               `json:"blocking,omitempty"`
}

// Asker escalates a question of the session to a person and returns its id:
// it records question.asked and publishes the comment on the issue.
type Asker func(ctx context.Context, q Question) (id string, err error)

const askSchema = `{
  "type": "object",
  "required": ["question", "why"],
  "properties": {
    "question": {"type": "string", "minLength": 1},
    "why": {"type": "string", "minLength": 1},
    "options": {"type": "array", "items": {"type": "string", "minLength": 1}},
    "snippet": {"type": "object", "required": ["file", "start", "end"], "additionalProperties": false,
      "properties": {"file": {"type": "string", "minLength": 1}, "start": {"type": "integer", "minimum": 1}, "end": {"type": "integer", "minimum": 1}}},
    "blocking": {"type": "boolean"}
  },
  "additionalProperties": false
}`

// askInput is the compiled input schema of kluzo_ask.
var askInput = func() *jsonschema.Schema {
	s, err := compile([]byte(askSchema))
	if err != nil {
		panic("kluzo_ask schema: " + err.Error()) // a constant: a bug, caught by every test
	}
	return s
}()

// askTool answers kluzo_ask: it validates the input, quotes the snippet from
// the worktree (redacted), escalates through the session's Asker and, when it
// blocks, ends the session: the node waits for the answer (reason question).
func (s *Session) askTool(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	var q Question
	if res := s.intake(ctx, ToolAsk, askInput, req.Params.Arguments, &q); res != nil {
		return res, nil
	}
	if q.Snippet != nil {
		text, problem := s.quote(*q.Snippet)
		if problem != "" {
			s.record(ctx, ToolAsk, false)
			return invalidInput(ToolAsk, []string{"$.snippet: " + problem}), nil
		}
		q.Snippet.Text = text
	}
	id, err := s.spec.Ask(ctx, q)
	if err != nil {
		s.record(ctx, ToolAsk, false)
		return toolError(errUnavailable, ToolAsk), nil
	}
	if q.Blocking {
		s.endBlocking(func(o *Outcome) { o.Asked = true })
	}
	s.record(ctx, ToolAsk, true)
	body, _ := json.Marshal(map[string]string{"question_id": id, "state": contracts.ProposalPending}) // plain data
	return jsonText(string(body), false), nil
}

// quote reads the lines of the snippet from the worktree and masks the
// secrets in them. A secret path, a file outside the worktree or a range that
// does not exist is a problem for the agent to fix.
func (s *Session) quote(sn contracts.Snippet) (text, problem string) {
	call, _ := json.Marshal(map[string]string{"file_path": sn.File}) // plain data
	if d := s.spec.Guard.Check(guard.Call{Tool: "Read", Input: call}); !d.Allowed {
		return "", d.Reason
	}
	if sn.End < sn.Start || sn.End-sn.Start >= maxSnippetLines {
		return "", "the range must be at most 60 lines, from start to end"
	}
	root, err := os.OpenRoot(s.spec.Guard.Workdir)
	if err != nil {
		return "", "the worktree is not readable"
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(sn.File)
	if err != nil {
		return "", sn.File + " is not a file of the worktree"
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(f)
	if err != nil {
		return "", sn.File + " is not readable"
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if sn.End > len(lines) {
		return "", sn.File + " has only " + strconv.Itoa(len(lines)) + " lines"
	}
	return s.redact.String(strings.Join(lines[sn.Start-1:sn.End], "\n")), ""
}

// asks reports whether the session serves kluzo_ask: the role declares it and
// the supervisor gave the session a place to escalate to.
func (s *Session) asks() bool {
	return s.spec.Ask != nil && slices.Contains(s.spec.Tools, ToolAsk)
}
