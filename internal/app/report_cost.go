package app

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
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
	ByRole      []ReportUsage   `json:"by_role"`
	ByModel     []ReportUsage   `json:"by_model"`
	TopSessions []ReportSession `json:"top_sessions"`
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
	issue, id := map[string]string{}, map[string]string{}
	for _, n := range snap.Nodes {
		issue[n.ID], id[n.IssueRef] = n.IssueRef, n.ID
	}
	byNode, byRole, byModel := map[string]*usageSum{}, map[string]*usageSum{}, map[string]*usageSum{}
	rework := map[string]int64{}
	sum := func(m map[string]*usageSum, k string) *usageSum {
		if m[k] == nil {
			m[k] = &usageSum{}
		}
		return m[k]
	}
	for _, s := range snap.Sessions {
		if s.NodeID != "" {
			sum(byNode, s.NodeID).add(s)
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
	}
	out.Cost = ReportCost{ByRole: sorted(byRole), ByModel: sorted(byModel), TopSessions: top(snap.Sessions, issue)}
	return nil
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
func top(sessions []store.SessionRow, issue map[string]string) []ReportSession {
	list := append([]store.SessionRow(nil), sessions...)
	sort.SliceStable(list, func(i, j int) bool { return list[i].CostUSDMicros > list[j].CostUSDMicros })
	if len(list) > topSessions {
		list = list[:topSessions]
	}
	out := []ReportSession{}
	for _, s := range list {
		r := ReportSession{ID: s.ID, Issue: issue[s.NodeID], Role: s.Role, Model: s.Model, Attempt: s.Attempt, Round: s.Round, CostUSD: config.USD(s.CostUSDMicros)}
		if hasTokens(s.Tokens) {
			t := s.Tokens
			r.Tokens, r.CacheRate = &t, cacheRate(t)
			r.Turns = &s.Turns
		}
		out = append(out, r)
	}
	return out
}
