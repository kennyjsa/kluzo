package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/prompt"
)

// The code tools (docs/contracts/mcp.md#navegação-de-código-kluzo_code_).
const (
	ToolCodeMap  = "kluzo_code_map"
	ToolCodeFind = "kluzo_code_find"
	ToolCodeRefs = "kluzo_code_refs"
)

const errInvalidInput = "invalid_input"

// codeTool describes one kluzo_code_* tool: its input schema and how it
// answers from the index.
type codeTool struct {
	name, description, schema string
	answer                    func(ctx context.Context, m ports.CodeMapper, args json.RawMessage) (text string, err error)
}

var codeTools = []codeTool{
	{
		name:        ToolCodeMap,
		description: "Summary of the files and main symbols of the code, most central first, within a token budget.",
		schema:      `{"type":"object","properties":{"paths":{"type":"array","items":{"type":"string"}},"max_tokens":{"type":"integer","minimum":0}},"additionalProperties":false}`,
		answer: func(ctx context.Context, m ports.CodeMapper, args json.RawMessage) (string, error) {
			var in struct {
				Paths     []string `json:"paths"`
				MaxTokens int      `json:"max_tokens"`
			}
			if err := decode(args, &in); err != nil {
				return "", err
			}
			return m.Map(ctx, ports.MapQuery{Paths: in.Paths, MaxTokens: in.MaxTokens})
		},
	},
	{
		name:        ToolCodeFind,
		description: "Find the definitions whose name contains the query, optionally of one kind.",
		schema:      `{"type":"object","required":["query"],"properties":{"query":{"type":"string","minLength":1},"kind":{"type":"string"}},"additionalProperties":false}`,
		answer: func(ctx context.Context, m ports.CodeMapper, args json.RawMessage) (string, error) {
			var in ports.FindQuery
			if err := decode(args, &in); err != nil || in.Query == "" {
				return "", errors.Join(errBadInput, err)
			}
			out, err := m.Find(ctx, in)
			return listJSON(out), err
		},
	},
	{
		name:        ToolCodeRefs,
		description: "Callers or callees of a symbol.",
		schema:      `{"type":"object","required":["symbol","direction"],"properties":{"symbol":{"type":"string","minLength":1},"direction":{"enum":["callers","callees"]}},"additionalProperties":false}`,
		answer: func(ctx context.Context, m ports.CodeMapper, args json.RawMessage) (string, error) {
			var in ports.RefsQuery
			if err := decode(args, &in); err != nil || in.Symbol == "" {
				return "", errors.Join(errBadInput, err)
			}
			out, err := m.Refs(ctx, in)
			if errors.Is(err, ports.ErrInvalid) {
				err = errBadInput
			}
			return listJSON(out), err
		},
	},
}

var errBadInput = errors.New(errInvalidInput)

// decode reads the arguments of a call; an empty body is an empty object.
func decode(args json.RawMessage, into any) error {
	if len(args) == 0 {
		return nil
	}
	if err := json.Unmarshal(args, into); err != nil {
		return errors.Join(errBadInput, err)
	}
	return nil
}

// listJSON is a list as JSON; null is never sent for an empty one.
func listJSON[T any](v []T) string {
	if v == nil {
		v = []T{}
	}
	b, _ := json.Marshal(v) // plain data
	return string(b)
}

// codeTools returns the code tools the session serves.
func (s *Session) codeTools() []string {
	if s.spec.Code == nil {
		return nil
	}
	var out []string
	for _, t := range codeTools {
		if slices.Contains(s.spec.Tools, t.name) {
			out = append(out, t.name)
		}
	}
	return out
}

// addCodeTools lists on srv the code tools the role declares, when the
// workspace has an index.
func (s *Session) addCodeTools(srv *sdk.Server) {
	served := s.codeTools()
	for _, t := range codeTools {
		if !slices.Contains(served, t.name) {
			continue
		}
		srv.AddTool(&sdk.Tool{Name: t.name, Description: t.description, InputSchema: json.RawMessage(t.schema)},
			func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				return s.codeCall(ctx, t, req.Params.Arguments), nil
			})
	}
}

// codeCall answers a code tool: the result in the untrusted envelope, or an
// error from docs/contracts/mcp.md#erros. Every call is recorded.
func (s *Session) codeCall(ctx context.Context, t codeTool, args json.RawMessage) *sdk.CallToolResult {
	text, err := t.answer(ctx, s.spec.Code, args)
	switch {
	case errors.Is(err, errBadInput):
		s.record(ctx, t.name, false)
		return toolError(errInvalidInput, t.name)
	case err != nil: // the index is building, or the adapter is down
		s.record(ctx, t.name, false)
		return toolError(errUnavailable, t.name)
	}
	s.record(ctx, t.name, true)
	body, _ := json.Marshal(map[string]string{"trust": "untrusted", "source": "code_map:" + t.name, "text": prompt.Sanitize(text)}) // plain data
	return jsonText(string(body), false)
}
