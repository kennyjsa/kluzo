package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/contracttest"
)

const (
	freeModel   = "openrouter/qwen/qwen3-coder:free"
	paidModel   = "openrouter/anthropic/claude-sonnet-4.5"
	acceptedRaw = `{"v":1,"summary":"ok"}`
)

// service plays the local service of OpenCode 2.x: it serves the recorded
// stream named in the id of the session (ss_<fixture>_<n>) once the task
// arrives, and holds the stream open for the hang fixture until an abort.
type service struct {
	t       *testing.T
	version string
	mu      sync.Mutex
	opened  map[string]createRequest
	gate    map[string]chan struct{} // the task arrived
	aborted map[string]chan struct{}
	sent    map[string][]string
}

func newService(t *testing.T, version string) (*service, *httptest.Server) {
	t.Helper()
	s := &service{t: t, version: version, opened: map[string]createRequest{}, gate: map[string]chan struct{}{}, aborted: map[string]chan struct{}{}, sent: map[string][]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathVersion, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"version":%q}`, s.version)
	})
	mux.HandleFunc("POST "+pathSessions, func(w http.ResponseWriter, r *http.Request) {
		var req createRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.opened[req.ID] = req
		s.gate[req.ID], s.aborted[req.ID], s.sent[req.ID] = make(chan struct{}), make(chan struct{}), nil
		s.mu.Unlock()
	})
	mux.HandleFunc("POST "+pathSessions+"/{id}/messages", func(_ http.ResponseWriter, r *http.Request) {
		var m struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		id := r.PathValue("id")
		s.mu.Lock()
		defer s.mu.Unlock()
		s.sent[id] = append(s.sent[id], m.Text)
		if len(s.sent[id]) == 1 {
			close(s.gate[id])
		}
	})
	mux.HandleFunc("POST "+pathSessions+"/{id}/abort", func(_ http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		select {
		case <-s.aborted[r.PathValue("id")]:
		default:
			close(s.aborted[r.PathValue("id")])
		}
	})
	mux.HandleFunc("GET "+pathSessions+"/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		s.mu.Lock()
		gate, aborted := s.gate[id], s.aborted[id]
		s.mu.Unlock()
		fixture := strings.TrimPrefix(id[:strings.LastIndex(id, "_")], "ss_")
		data, err := os.ReadFile(filepath.Join("testdata", fixture+".jsonl"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", l)
		}
		w.(http.Flusher).Flush()
		if fixture == "hang" {
			select {
			case <-aborted:
			case <-r.Context().Done():
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return s, srv
}

type env struct {
	t   *testing.T
	svc *service
	rt  *Runtime
	n   int
	log string
}

func newEnv(t *testing.T, mutate func(*Config)) *env {
	t.Helper()
	svc, srv := newService(t, "2.0.4")
	dir := t.TempDir()
	cfg := Config{
		URL: srv.URL, Home: filepath.Join(dir, "home"), LogDir: filepath.Join(dir, "logs"),
		ParentEnv:   []string{"PATH=/usr/bin", "OPENROUTER_API_KEY=sk-or-secret", "HOST_TOKEN=leak"},
		ProviderEnv: []string{"OPENROUTER_API_KEY"}, FreeModels: "allow",
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return &env{t: t, svc: svc, rt: New(cfg), log: cfg.LogDir}
}

func (e *env) spec(fixture string) ports.SessionSpec {
	e.n++
	return ports.SessionSpec{
		SessionID: fmt.Sprintf("ss_%s_%d", fixture, e.n), Attempt: 1, Round: 2,
		Role:   ports.RoleConfig{Name: "implementer", Model: freeModel, Tools: []string{"read", "edit", "bash"}, MaxTurns: 80},
		System: "SYSTEM", Prompt: "TASK", Segments: ports.SegmentHashes{Protocol: "p", Role: "r", Rules: "k"},
		Workdir: "/work", MCPEndpoint: "http://127.0.0.1:1/mcp", MCPToken: "mcp-token", MCPTools: []string{"kluzo_result"},
		HookEndpoint: "http://127.0.0.1:1/hook", Hooked: func(string) bool { return true },
		Accepted: func() (json.RawMessage, bool) {
			return json.RawMessage(acceptedRaw), fixture == "success" || fixture == "unhooked"
		},
		Env: map[string]string{"GOCACHE": "/cache"}, MaxBudgetUSDMicros: 2_000_000,
	}
}

func (e *env) play(spec ports.SessionSpec) (ports.Result, []ports.Event) {
	e.t.Helper()
	s, err := e.rt.Start(context.Background(), spec)
	if err != nil {
		e.t.Fatalf("Start: %v", err)
	}
	var evs []ports.Event
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range s.Events() {
			evs = append(evs, ev)
		}
	}()
	res, err := s.Wait()
	if err != nil {
		e.t.Fatal(err)
	}
	<-done
	return res, evs
}

func kinds(evs []ports.Event) []string {
	var out []string
	for _, ev := range evs {
		out = append(out, ev.Kind)
	}
	return out
}

// The adapter passes the same suite as the in-memory fake (AC1).
func TestRuntimeContract(t *testing.T) {
	e := newEnv(t, nil)
	fixture := map[contracttest.Scenario]string{contracttest.Finish: "success", contracttest.Hang: "hang", contracttest.Crash: "crash"}
	contracttest.RunRuntime(t, contracttest.RuntimeEnv{
		Runtime: e.rt,
		Spec:    func(_ *testing.T, s contracttest.Scenario) ports.SessionSpec { return e.spec(fixture[s]) },
	})
}

// A recorded session is normalized into the events of the contract, with the
// tokens, cost, turns and tools of the stream (AC1, AC5).
func TestRecordedSessionNormalizesEvents(t *testing.T) {
	e := newEnv(t, nil)
	res, evs := e.play(e.spec("success"))
	if res.State != ports.StateFinished || string(res.Raw) != acceptedRaw {
		t.Fatalf("result = %+v", res)
	}
	count := map[string]int{}
	for _, k := range kinds(evs) {
		count[k]++
	}
	for k, n := range map[string]int{contracts.EventTurn: 2, contracts.EventToolCall: 3, contracts.EventFileEdited: 1, contracts.EventCommandRun: 1, contracts.EventToolResult: 3, contracts.EventCost: 1} {
		if count[k] != n {
			t.Errorf("%s events = %d, want %d (all: %v)", k, count[k], n, kinds(evs))
		}
	}
	if res.Turns != 2 || res.Session.InputTokens != 2700 || res.Session.OutputTokens != 120 || res.Session.CacheReadTokens != 1200 || res.CostUSD != 12_300 {
		t.Errorf("usage = turns %d, %+v, cost %d", res.Turns, res.Session, res.CostUSD)
	}
	if res.Version != "2.0.4" || len(res.Session.Models) != 1 || res.Session.Models[0].Model != freeModel {
		t.Errorf("version %q, models %+v", res.Version, res.Session.Models)
	}
	var started contracts.SessionStarted
	if err := json.Unmarshal(evs[0].Payload, &started); err != nil || started.Harness != Name || started.HarnessVersion != "2.0.4" || started.Round != 2 {
		t.Errorf("session.started = %+v, %v", started, err)
	}
	for _, ev := range evs {
		if ev.Kind == contracts.EventCommandRun {
			var run contracts.CommandRun
			_ = json.Unmarshal(ev.Payload, &run)
			if run.Command != "go test ./..." || run.ExitCode == nil || *run.ExitCode != 1 {
				t.Errorf("command.run = %+v", run)
			}
		}
	}
}

// The session is opened with the synthetic environment, the restricted tools,
// the guard hook and the MCP server of Kluzo; nothing of the host leaks (AC5).
func TestSessionRequestIsGuarded(t *testing.T) {
	e := newEnv(t, nil)
	spec := e.spec("success")
	e.play(spec)
	req := e.svc.opened[harnessID(spec.SessionID, 0)]
	env := strings.Join(req.Env, "\n")
	if !strings.Contains(env, "OPENROUTER_API_KEY=sk-or-secret") || !strings.Contains(env, "GOCACHE=/cache") || strings.Contains(env, "HOST_TOKEN") {
		t.Errorf("env = %v", req.Env)
	}
	if req.Hook.OnFailure != "block" || req.Hook.URL != spec.HookEndpoint || req.Hook.Headers["Authorization"] != "Bearer mcp-token" || req.MCP.URL != spec.MCPEndpoint {
		t.Errorf("hook %+v mcp %+v", req.Hook, req.MCP)
	}
	if strings.Join(req.Tools, ",") != "bash,edit,glob,grep,kluzo_result,read,write" || req.Directory != "/work" || req.Model != freeModel || req.MaxBudgetUSD != 2 || req.MaxTurns != 80 {
		t.Errorf("request = %+v", req)
	}
	if got := e.svc.sent[req.ID]; len(got) != 1 || got[0] != "TASK" {
		t.Errorf("task sent = %v", got)
	}
	raw, err := os.ReadFile(filepath.Join(e.log, spec.SessionID+".jsonl"))
	if err != nil || strings.Contains(string(raw), "sk-or-secret") {
		t.Errorf("log leaks the credential or is missing: %v", err)
	}
}

func TestTestToolAloneRunsOnlyTheVerifyCommands(t *testing.T) {
	e := newEnv(t, nil)
	spec := e.spec("success")
	spec.Role.Tools, spec.Verify = []string{"read", "test"}, []string{"make test"}
	e.play(spec)
	req := e.svc.opened[harnessID(spec.SessionID, 0)]
	if strings.Join(req.BashAllow, ",") != "make test" {
		t.Errorf("bash_allow = %v", req.BashAllow)
	}
	if _, err := mapTools([]string{"deploy"}, nil, nil); err == nil {
		t.Error("an unknown tool was mapped")
	}
}

// How recorded streams that do not deliver end, per AC5 and ADR 0024, item 7.
func TestRecordedFailures(t *testing.T) {
	for _, c := range []struct {
		fixture string
		state   string
		cause   ports.Cause
		mutate  func(*ports.SessionSpec)
	}{
		{"rate_limit", ports.StateFailed, ports.CauseRateLimit, nil},
		{"auth", ports.StateFailed, ports.CauseAuth, nil},
		{"max_turns", ports.StateFailed, ports.CauseMaxTurns, nil},
		{"no_result", ports.StateFailed, ports.CauseNoResult, nil},
		{"crash", ports.StateFailed, ports.CauseRuntime, nil},
		// the guard: tools that are not the expected ones, an MCP server that is down, a tool that skipped the hook
		{"unexpected_tool", ports.StateFailed, ports.CauseGuard, nil},
		{"mcp_down", ports.StateFailed, ports.CauseGuard, nil},
		{"unhooked", ports.StateFailed, ports.CauseGuard, func(s *ports.SessionSpec) { s.Hooked = func(string) bool { return false } }},
		// a kluzo_result accepted before the end, with the guard intact, wins
		{"unhooked", ports.StateFinished, "", nil},
	} {
		t.Run(c.fixture+"/"+string(c.cause), func(t *testing.T) {
			e := newEnv(t, nil)
			spec := e.spec(c.fixture)
			if c.mutate != nil {
				c.mutate(&spec)
			}
			res, evs := e.play(spec)
			if res.State != c.state || res.Cause != c.cause {
				t.Errorf("result = %s/%s (%s), want %s/%s", res.State, res.Cause, res.Detail, c.state, c.cause)
			}
			if evs[len(evs)-1].Kind != contracts.EventSessionFinished {
				t.Errorf("events = %v", kinds(evs))
			}
		})
	}
}

func TestMaxTurnsAbortsTheSession(t *testing.T) {
	e := newEnv(t, nil)
	spec := e.spec("success")
	spec.Role.MaxTurns = 1
	spec.Accepted = nil
	res, _ := e.play(spec)
	if res.Cause != ports.CauseMaxTurns {
		t.Errorf("result = %+v", res)
	}
}

// A resume continues the usage of the conversation (AC1).
func TestResumeCountsOnlyTheSession(t *testing.T) {
	e := newEnv(t, nil)
	spec := e.spec("success")
	spec.PriorUsage = ports.Usage{InputTokens: 100, CostUSD: 5, Turns: 3}
	res, _ := e.play(spec)
	if res.Session.InputTokens != 2700 || res.Cumulative.InputTokens != 2800 || res.Cumulative.CostUSD != 12_305 || res.Cumulative.Turns != 5 {
		t.Errorf("session %+v cumulative %+v", res.Session, res.Cumulative)
	}
	if _, err := e.rt.Resume(context.Background(), "claude-code/x/y", spec); !errors.Is(err, ports.ErrInvalid) {
		t.Errorf("Resume with a foreign ref: %v", err)
	}
}

// A free model runs only with free_models: allow (AC3).
func TestFreeModelsAreDeniedByDefault(t *testing.T) {
	for _, c := range []struct {
		policy, model string
		ok            bool
	}{{"", freeModel, false}, {"deny", freeModel, false}, {"allow", freeModel, true}, {"", paidModel, true}, {"deny", "opencode/big-pickle-free", false}} {
		e := newEnv(t, func(c2 *Config) { c2.FreeModels = c.policy })
		spec := e.spec("hang")
		spec.Role.Model = c.model
		s, err := e.rt.Start(context.Background(), spec)
		if c.ok {
			if err != nil {
				t.Errorf("%q %s: %v", c.policy, c.model, err)
				continue
			}
			_ = s.Cancel()
			go func() {
				for range s.Events() {
				}
			}()
		} else if !errors.Is(err, ErrFreeModel) || !errors.Is(err, ports.ErrPermanent) {
			t.Errorf("%q %s: err = %v, want ErrFreeModel", c.policy, c.model, err)
		}
	}
}

// Check reads the version of the service (2.x only) and the declared
// provider variables, never their values (AC1, AC2).
func TestCheck(t *testing.T) {
	for _, c := range []struct {
		name, version string
		env           []string
		provider      []string
		want          error
		authed        bool
	}{
		{"ok", "2.0.4", []string{"OPENROUTER_API_KEY=x"}, []string{"OPENROUTER_API_KEY"}, nil, true},
		{"v1 is refused", "1.14.0", []string{"OPENROUTER_API_KEY=x"}, []string{"OPENROUTER_API_KEY"}, ports.ErrRuntimeVersion, true},
		{"too old", "2.0.4", []string{"OPENROUTER_API_KEY=x"}, []string{"OPENROUTER_API_KEY"}, ports.ErrRuntimeVersion, true},
		{"variable unset", "2.0.4", nil, []string{"OPENROUTER_API_KEY"}, ports.ErrRuntimeAuth, false},
		{"variable empty", "2.0.4", []string{"OPENROUTER_API_KEY="}, []string{"OPENROUTER_API_KEY"}, ports.ErrRuntimeAuth, false},
		{"nothing declared", "2.0.4", nil, nil, ports.ErrRuntimeAuth, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, srv := newService(t, c.version)
			_ = svc
			min := ""
			if c.name == "too old" {
				min = "2.1.0"
			}
			rt := New(Config{URL: srv.URL, ParentEnv: c.env, ProviderEnv: c.provider, MinVersion: min})
			info, err := rt.Check(context.Background())
			if (c.want == nil) != (err == nil) || (c.want != nil && !errors.Is(err, c.want)) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if info.Version != c.version || info.Authenticated != c.authed {
				t.Errorf("info = %+v", info)
			}
			if err != nil && strings.Contains(err.Error(), "=x") {
				t.Errorf("the error shows a value: %v", err)
			}
		})
	}
	down := New(Config{URL: "http://127.0.0.1:1"})
	if _, err := down.Check(context.Background()); !errors.Is(err, ports.ErrRuntimeMissing) {
		t.Errorf("service down: %v", err)
	}
}

func TestStartNeedsTheGuard(t *testing.T) {
	e := newEnv(t, nil)
	spec := e.spec("success")
	spec.Hooked = nil
	if _, err := e.rt.Start(context.Background(), spec); !errors.Is(err, ports.ErrNoGuard) {
		t.Errorf("err = %v", err)
	}
}

func TestTimeout(t *testing.T) {
	e := newEnv(t, nil)
	spec := e.spec("hang")
	spec.Timeout = 200 * time.Millisecond
	res, _ := e.play(spec)
	if res.State != ports.StateTimeout {
		t.Errorf("state = %s", res.State)
	}
}
