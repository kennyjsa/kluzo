package app

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// ReportTokens are the tokens of the sessions: input, output, cache read and
// cache written.
type ReportTokens = contracts.Tokens

// topSessions is how many of the most expensive sessions the report lists.
const topSessions = 5

// ReportCost is the cost and context part of kluzo report --json. Fields a
// journal from before they existed cannot fill are null (printed as n/d).
type ReportCost struct {
	ByRole  []ReportUsage `json:"by_role"`
	ByModel []ReportUsage `json:"by_model"`
	// ByHarness compares the harnesses a node ran on: cost, turns and how the
	// sessions ended (an opencode node that failed retries on claude-code).
	ByHarness   []ReportHarness `json:"by_harness"`
	TopSessions []ReportSession `json:"top_sessions"`
	// NodeTargetUSD is budget.node_target_usd of the plan; absent without one.
	NodeTargetUSD *float64 `json:"node_target_usd,omitempty"`
}

// ReportUsage is what the sessions of a node, role or model spent.
type ReportUsage struct {
	// Key is the role or the model; empty for a node.
	Key      string  `json:"key,omitempty"`
	Sessions int     `json:"sessions"`
	CostUSD  float64 `json:"cost_usd"`
	// Tokens is null when no session recorded tokens.
	Tokens *ReportTokens `json:"tokens"`
	// CacheRate is cache_read / (input + cache_read + cache_creation); null
	// without tokens.
	CacheRate *float64 `json:"cache_rate"`
	// Prompt is the size of the prompts sent, from the manifest; null without
	// manifests. Only the by-role list fills it.
	Prompt *ReportPrompt `json:"prompt,omitempty"`
}

// ReportHarness is what the sessions of one harness cost and delivered.
type ReportHarness struct {
	Key      string  `json:"key"`
	Sessions int     `json:"sessions"`
	Finished int     `json:"finished"` // sessions that delivered an accepted result
	Failed   int     `json:"failed"`   // sessions that ended failed, cancelled or timed out
	Turns    int64   `json:"turns"`
	CostUSD  float64 `json:"cost_usd"`
}

// ReportPrompt is the size in bytes of the prompts sent.
type ReportPrompt struct {
	Prompts int     `json:"prompts"`
	Avg     float64 `json:"avg_bytes"`
	Max     int     `json:"max_bytes"`
}

// ReportSession is one of the most expensive sessions.
type ReportSession struct {
	ID        string        `json:"id"`
	Issue     string        `json:"issue,omitempty"`
	Role      string        `json:"role"`
	Model     string        `json:"model"`
	Attempt   int           `json:"attempt"`
	Round     int           `json:"round"`
	CostUSD   float64       `json:"cost_usd"`
	Tokens    *ReportTokens `json:"tokens"`
	Turns     *int64        `json:"turns"`
	CacheRate *float64      `json:"cache_rate"`
	// AvgTurnCostUSD is the cost over the turns; null without turns.
	AvgTurnCostUSD *float64 `json:"avg_turn_cost_usd"`
	// FirstContext and LastContext are the tokens the model read (input, cache
	// read and cache written) in the first and in the last turn; null when the
	// journal has no turn events of the session.
	FirstContext *int64 `json:"first_context_tokens"`
	LastContext  *int64 `json:"last_context_tokens"`
	// TopTools are the tools whose responses brought the most bytes.
	TopTools []ReportToolBytes `json:"top_tools"`
	// ReadTurns are the turns that called Read, Grep or Glob and no editing
	// tool; EditTurns the turns that edited or ran a command (Edit, Write,
	// NotebookEdit, Bash). Null without turn events.
	ReadTurns *int `json:"read_turns"`
	EditTurns *int `json:"edit_turns"`
}

// ReportToolBytes is the size of the responses of a tool in a session.
type ReportToolBytes struct {
	Tool  string `json:"tool"`
	Calls int    `json:"calls"`
	Bytes int    `json:"bytes"`
}

// topTools is how many tools the report lists per session.
const topTools = 5

// Tools of a turn that read or search, and tools that edit or run commands.
var (
	readTools = []string{"Read", "Grep", "Glob"}
	editTools = []string{"Edit", "Write", "NotebookEdit", "Bash"}
)

// sessionTurns is what the turn events of a session show.
type sessionTurns struct {
	first, last int64
	read, edit  int
	bytes       map[string]*ReportToolBytes
}

// turnsBySession reads the turn events of the journal. A session without
// them (a journal from before they existed) is not in the map.
func turnsBySession(events []store.Event) (map[string]*sessionTurns, error) {
	out := map[string]*sessionTurns{}
	for _, e := range events {
		if e.Kind != contracts.EventTurn {
			continue
		}
		var p contracts.Turn
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, fmt.Errorf("event %s: %w", e.ID, err)
		}
		s := out[e.SessionID]
		if s == nil {
			s = &sessionTurns{first: p.Context(), bytes: map[string]*ReportToolBytes{}}
			out[e.SessionID] = s
		}
		s.last = p.Context()
		var read, edit bool
		for _, t := range p.Tools {
			b := s.bytes[t.Name]
			if b == nil {
				b = &ReportToolBytes{Tool: t.Name}
				s.bytes[t.Name] = b
			}
			b.Calls++
			b.Bytes += t.Bytes
			read, edit = read || slices.Contains(readTools, t.Name), edit || slices.Contains(editTools, t.Name)
		}
		switch {
		case edit:
			s.edit++
		case read:
			s.read++
		}
	}
	return out, nil
}

// nodeTarget reads the cost per node the plan aims at from workspace.created;
// nil when the plan has none.
func nodeTarget(events []store.Event) (*float64, error) {
	for _, e := range events {
		if e.Kind != contracts.EventWorkspaceCreated {
			continue
		}
		var p contracts.WorkspaceCreated
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, fmt.Errorf("event %s: %w", e.ID, err)
		}
		if p.NodeTargetUSDMicros == 0 {
			return nil, nil
		}
		v := config.USD(p.NodeTargetUSDMicros)
		return &v, nil
	}
	return nil, nil
}

// usageSum accumulates the sessions of one key.
type usageSum struct {
	n          int
	micros     int64
	tokens     contracts.Tokens
	hasTokens  bool
	prompts    int
	promptSum  int
	promptPeak int
}

func (u *usageSum) add(s store.SessionRow) {
	u.n++
	u.micros += s.CostUSDMicros
	if hasTokens(s.Tokens) {
		u.hasTokens = true
		u.tokens.Input += s.Tokens.Input
		u.tokens.Output += s.Tokens.Output
		u.tokens.CacheRead += s.Tokens.CacheRead
		u.tokens.CacheCreation += s.Tokens.CacheCreation
	}
}

func (u *usageSum) report(key string) ReportUsage {
	r := ReportUsage{Key: key, Sessions: u.n, CostUSD: config.USD(u.micros)}
	if u.hasTokens {
		t := u.tokens
		r.Tokens, r.CacheRate = &t, cacheRate(t)
	}
	if u.prompts > 0 {
		r.Prompt = &ReportPrompt{Prompts: u.prompts, Avg: float64(u.promptSum) / float64(u.prompts), Max: u.promptPeak}
	}
	return r
}

func hasTokens(t contracts.Tokens) bool {
	return t.Input != 0 || t.Output != 0 || t.CacheRead != 0 || t.CacheCreation != 0
}

// cacheRate is cache_read / (input + cache_read + cache_creation).
func cacheRate(t contracts.Tokens) *float64 {
	total := t.Input + t.CacheRead + t.CacheCreation
	if total == 0 {
		return nil
	}
	r := float64(t.CacheRead) / float64(total)
	return &r
}

// promptSizes reads the size of every prompt sent, per role, from the
// manifests of the session.started events. A resumed session has one event
// per run, so it counts one prompt per run.
func promptSizes(events []store.Event) (map[string][]int, error) {
	out := map[string][]int{}
	for _, e := range events {
		if e.Kind != contracts.EventSessionStarted {
			continue
		}
		var p contracts.SessionStarted
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, fmt.Errorf("event %s: %w", e.ID, err)
		}
		if len(p.Manifest) == 0 {
			continue
		}
		var m struct {
			Sizes *struct{ Protocol, Role, Rules, Task int } `json:"sizes"`
		}
		if err := json.Unmarshal(p.Manifest, &m); err != nil {
			return nil, fmt.Errorf("event %s manifest: %w", e.ID, err)
		}
		if m.Sizes != nil {
			out[p.Role] = append(out[p.Role], m.Sizes.Protocol+m.Sizes.Role+m.Sizes.Rules+m.Sizes.Task)
		}
	}
	return out, nil
}

// addCost fills the cost of the nodes and the cost part of the report.
func addCost(out *ReportOutput, snap store.Snapshot, events []store.Event) error {
	sizes, err := promptSizes(events)
	if err != nil {
		return err
	}
	turns, err := turnsBySession(events)
	if err != nil {
		return err
	}
	target, err := nodeTarget(events)
	if err != nil {
		return err
	}
	issue, id := map[string]string{}, map[string]string{}
	for _, n := range snap.Nodes {
		issue[n.ID], id[n.IssueRef] = n.IssueRef, n.ID
	}
	byNode, byRole, byModel := map[string]*usageSum{}, map[string]*usageSum{}, map[string]*usageSum{}
	rework, nodeTurns, nodeCalls := map[string]int64{}, map[string]int64{}, map[string]int{}
	sum := func(m map[string]*usageSum, k string) *usageSum {
		if m[k] == nil {
			m[k] = &usageSum{}
		}
		return m[k]
	}
	for _, s := range snap.Sessions {
		if s.NodeID != "" {
			sum(byNode, s.NodeID).add(s)
			nodeTurns[s.NodeID] += s.Turns
			if t := turns[s.ID]; t != nil {
				nodeCalls[s.NodeID] += t.calls()
			}
			if s.Attempt > 1 || s.Round > 0 {
				rework[s.NodeID] += s.CostUSDMicros
			}
		}
		sum(byRole, s.Role).add(s)
		sum(byModel, s.Model).add(s)
	}
	for role, list := range sizes {
		u := sum(byRole, role)
		for _, n := range list {
			u.prompts++
			u.promptSum += n
			if n > u.promptPeak {
				u.promptPeak = n
			}
		}
	}
	for i := range out.Nodes {
		n := &out.Nodes[i]
		u := byNode[id[n.Issue]]
		if u == nil {
			u = &usageSum{}
		}
		n.Cost = u.report("")
		n.ReworkCostUSD = config.USD(rework[id[n.Issue]])
		n.Turns, n.ToolCalls = nodeTurns[id[n.Issue]], nodeCalls[id[n.Issue]]
	}
	out.Cost = ReportCost{ByRole: sorted(byRole), ByModel: sorted(byModel), ByHarness: byHarness(snap.Sessions), TopSessions: top(snap.Sessions, issue, turns), NodeTargetUSD: target}
	return nil
}

// byHarness sums the sessions per harness, by name.
func byHarness(sessions []store.SessionRow) []ReportHarness {
	sums := map[string]*ReportHarness{}
	micros := map[string]int64{}
	for _, s := range sessions {
		h := sums[s.Harness]
		if h == nil {
			h = &ReportHarness{Key: s.Harness}
			sums[s.Harness] = h
		}
		h.Sessions++
		h.Turns += s.Turns
		micros[s.Harness] += s.CostUSDMicros
		switch s.State {
		case ports.StateFinished:
			h.Finished++
		case ports.StateFailed, ports.StateCancelled, ports.StateTimeout:
			h.Failed++
		}
	}
	out := []ReportHarness{}
	for _, k := range slices.Sorted(maps.Keys(sums)) {
		sums[k].CostUSD = config.USD(micros[k])
		out = append(out, *sums[k])
	}
	return out
}

// sorted lists the sums by key.
func sorted(m map[string]*usageSum) []ReportUsage {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []ReportUsage{}
	for _, k := range keys {
		out = append(out, m[k].report(k))
	}
	return out
}

// top lists the most expensive sessions, the dearest first.
func top(sessions []store.SessionRow, issue map[string]string, turns map[string]*sessionTurns) []ReportSession {
	list := append([]store.SessionRow(nil), sessions...)
	sort.SliceStable(list, func(i, j int) bool { return list[i].CostUSDMicros > list[j].CostUSDMicros })
	if len(list) > topSessions {
		list = list[:topSessions]
	}
	out := []ReportSession{}
	for _, s := range list {
		r := ReportSession{TopTools: []ReportToolBytes{}, ID: s.ID, Issue: issue[s.NodeID], Role: s.Role, Model: s.Model, Attempt: s.Attempt, Round: s.Round, CostUSD: config.USD(s.CostUSDMicros)}
		if hasTokens(s.Tokens) {
			t := s.Tokens
			r.Tokens, r.CacheRate = &t, cacheRate(t)
			r.Turns = &s.Turns
			if s.Turns > 0 {
				avg := config.USD(s.CostUSDMicros) / float64(s.Turns)
				r.AvgTurnCostUSD = &avg
			}
		}
		if t := turns[s.ID]; t != nil {
			r.FirstContext, r.LastContext, r.ReadTurns, r.EditTurns = &t.first, &t.last, &t.read, &t.edit
			r.TopTools = t.heaviest()
		}
		out = append(out, r)
	}
	return out
}

// calls is how many tools the session called.
func (s *sessionTurns) calls() int {
	n := 0
	for _, b := range s.bytes {
		n += b.Calls
	}
	return n
}

// heaviest lists the tools with the most response bytes, the heaviest first.
func (s *sessionTurns) heaviest() []ReportToolBytes {
	list := []ReportToolBytes{}
	for _, b := range s.bytes {
		list = append(list, *b)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Bytes != list[j].Bytes {
			return list[i].Bytes > list[j].Bytes
		}
		return list[i].Tool < list[j].Tool
	})
	return list[:min(len(list), topTools)]
}
