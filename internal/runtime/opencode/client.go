package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Paths of the 2.x service. They are the only place the adapter names the
// API: a change of the service is a change here.
const (
	pathVersion  = "/v2/version"
	pathSessions = "/v2/sessions"
)

// client is the HTTP client of the local service.
type client struct {
	base string
	http *http.Client
}

// createRequest is the body that opens (or reopens) a session: the model, the
// system prompt, the tools, the MCP server of Kluzo and the guard hook. The
// service runs every tool call through the hook before it runs, and a hook
// that does not answer blocks the call.
type createRequest struct {
	ID        string   `json:"id"`
	Resume    bool     `json:"resume"`
	Directory string   `json:"directory"`
	Model     string   `json:"model"`
	System    string   `json:"system"`
	Tools     []string `json:"tools"`
	// BashAllow restricts bash to these commands (the test tool alone).
	BashAllow    []string `json:"bash_allow,omitempty"`
	MCP          endpoint `json:"mcp"`
	Hook         hook     `json:"hook"`
	Env          []string `json:"env"`
	MaxTurns     int      `json:"max_turns,omitempty"`
	MaxBudgetUSD float64  `json:"max_budget_usd,omitempty"`
}

type endpoint struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type hook struct {
	endpoint
	TimeoutSeconds int    `json:"timeout_seconds"`
	OnFailure      string `json:"on_failure"`
}

// fingerprintText is the part of the request a resume must keep the same.
func (r createRequest) fingerprintText() string {
	return strings.Join([]string{r.Directory, r.Model, strings.Join(r.Tools, ","), strings.Join(r.BashAllow, "\x01"), r.MCP.URL, r.Hook.URL, r.System}, "\x00")
}

func (c *client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(detail)))
	}
	return resp, nil
}

// post sends a JSON body and drops the answer.
func (c *client) post(ctx context.Context, path string, body any) error {
	resp, err := c.do(ctx, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func (c *client) version(ctx context.Context) (string, error) {
	resp, err := c.do(ctx, http.MethodGet, pathVersion, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var v struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return "", fmt.Errorf("read the version: %w", err)
	}
	return v.Version, nil
}

func sessionPath(id, leaf string) string { return pathSessions + "/" + url.PathEscape(id) + "/" + leaf }

// open creates or reopens the session.
func (c *client) open(ctx context.Context, req createRequest) error {
	return c.post(ctx, pathSessions, req)
}

// events opens the stream of the session: server-sent events, one JSON
// message per data line. The caller closes the body.
func (c *client) events(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := c.do(ctx, http.MethodGet, sessionPath(id, "events"), nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (c *client) message(ctx context.Context, id, text string) error {
	return c.post(ctx, sessionPath(id, "messages"), map[string]string{"text": text})
}

func (c *client) abort(ctx context.Context, id string) error {
	return c.post(ctx, sessionPath(id, "abort"), struct{}{})
}
