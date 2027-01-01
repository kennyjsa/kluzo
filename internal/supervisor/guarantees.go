package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/guard"
	"github.com/kennyjsa/kluzo/internal/platform/redact"
	"github.com/kennyjsa/kluzo/internal/platform/text"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// configFile is the configuration the gates are frozen from.
const configFile = ".kluzo/kluzo.yaml"

// frozen reads kluzo.yaml at the commit an attempt started from: the
// milestone tip of the dispatch. The gates, their commands and the protected
// paths come from there, never from the worktree of the node (ADR 0020).
func (s *Supervisor) frozen(ctx context.Context, base string) (*config.Config, error) {
	if base == "" {
		return nil, fmt.Errorf("the attempt has no base commit to read the gates from")
	}
	data, err := s.d.Git.ReadAt(ctx, s.cfg.Repo, base, configFile)
	if err != nil {
		return nil, err
	}
	cfg, err := config.ParseConfig(configFile+" at "+base, data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", err, ports.ErrPermanent)
	}
	return cfg, nil
}

// checkWork runs the check after an implementer round on the work of the
// attempt (base..head), with the rules of guard: the violations that need a
// human become the changes of a proposal, the suppressions automatic
// findings. A change a person already approved for the node, on the same path
// with the same content, is an exception and passes (v0.1 item 10b). The
// tests the attempt replaced go to done.Replaced and, with the moved ones, to
// the guard.test_replaced event it returns, kept even when the round is a
// proposal (ADR 0027).
func (s *Supervisor) checkWork(ctx context.Context, n store.NodeRow, base, head string, done *core.SessionDone) ([]store.Event, error) {
	frozen, err := s.frozen(ctx, base)
	if err != nil {
		return nil, err
	}
	approved, err := s.exceptions(ctx, n.ID)
	if err != nil {
		return nil, err
	}
	files, err := s.d.Git.Diff(ctx, s.cfg.Repo, base, head)
	if err != nil {
		return nil, err
	}
	changes := make([]guard.Change, len(files))
	for i, f := range files {
		changes[i] = guard.Change{Path: f.Path, Deleted: f.Deleted, Created: f.Created}
		if strings.HasSuffix(f.Path, "_test.go") && !f.Deleted {
			content, err := s.d.Git.ReadAt(ctx, s.cfg.Repo, head, f.Path)
			if err != nil && !errors.Is(err, ports.ErrNotFound) {
				return nil, err
			}
			changes[i].Content = content
		}
		for _, l := range f.AddedText {
			changes[i].Added = append(changes[i].Added, guard.Line{N: l.N, Text: l.Text})
		}
		for _, l := range f.RemovedText {
			changes[i].Removed = append(changes[i].Removed, guard.Line{N: l.N, Text: l.Text})
		}
	}
	policy := guard.Policy{Workdir: s.cfg.Repo, ProtectedPaths: frozen.ProtectedPaths, TestsOff: frozen.Guard.TestsOff(), ContextDirs: []string{s.layout().Context()}}
	res := policy.CheckChanges(changes)
	for _, v := range res.Violations {
		if v.Proposal() {
			hash, err := s.contentHash(ctx, head, v.Path)
			if err != nil {
				return nil, err
			}
			if !approved[exception{v.Path, hash}] {
				done.Proposal = append(done.Proposal, core.ProposalChange{Path: v.Path, Rule: v.Rule, Line: v.Line, Reason: v.Reason, Hash: hash})
			}
			continue
		}
		done.Auto = append(done.Auto, core.Finding{Category: "style", File: v.Path, Line: v.Line, Message: v.Reason, Check: lintCheck(frozen)})
	}
	if len(res.Replaced) == 0 {
		return nil, nil
	}
	return []store.Event{testReplaced(n, res, done)}, nil
}

// lineMax is the longest line of a replaced test the journal keeps.
const lineMax = 300

// testReplaced is the guard.test_replaced of a round. Its lines are test
// code written by the agent: they are redacted, then cut. The round is the
// one the core counts the findings by. It leaves the files in done.Replaced.
func testReplaced(n store.NodeRow, res guard.Result, done *core.SessionDone) store.Event {
	redactor := redact.New()
	lines := func(in []string) []string {
		out := make([]string, len(in))
		for i, l := range in {
			out[i] = text.Clip(redactor.String(l), lineMax, text.Ellipsis)
		}
		return out
	}
	one := func(l string) string { return lines([]string{l})[0] }
	body := contracts.TestReplaced{Attempt: n.Attempt, Round: n.Round + 1, Files: []contracts.ReplacedFile{}, Moved: []contracts.MovedTest{}}
	for _, r := range res.Replaced {
		f := contracts.ReplacedFile{Path: r.Path, Form: r.Form, Removed: lines(r.Removed), Added: lines(r.Added)}
		body.Files = append(body.Files, f)
	}
	done.Replaced = body.Files
	for _, m := range res.Moved {
		body.Moved = append(body.Moved, contracts.MovedTest{From: m.From, To: m.To, Decl: one(m.Decl)})
	}
	payload, _ := json.Marshal(body) // plain data
	return store.Event{Kind: contracts.EventTestReplaced, Payload: payload}
}

// exception is a change a person approved: a path with a content.
type exception struct{ path, hash string }

// exceptions are the changes of the approved proposals of the node.
func (s *Supervisor) exceptions(ctx context.Context, node string) (map[exception]bool, error) {
	ps, err := s.d.DB.Proposals(ctx)
	if err != nil {
		return nil, err
	}
	out := map[exception]bool{}
	for _, p := range ps {
		if p.Node != node || p.Kind != contracts.ProposalChange || p.State != contracts.ProposalApproved {
			continue
		}
		var body core.ChangeProposal
		if err := json.Unmarshal(p.Payload, &body); err != nil {
			return nil, fmt.Errorf("proposal %s: %w", p.ID, err)
		}
		for _, c := range body.Changes {
			out[exception{c.Path, c.Hash}] = true
		}
	}
	return out, nil
}

// contentHash is the SHA-256 of path at the commit, in hex; "" when the
// commit does not have it (deleted).
func (s *Supervisor) contentHash(ctx context.Context, commit, path string) (string, error) {
	b, err := s.d.Git.ReadAt(ctx, s.cfg.Repo, commit, path)
	if errors.Is(err, ports.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// lintCheck is how to verify a suppression is gone: the fast gates, which
// hold the linter in the default configuration.
func lintCheck(cfg *config.Config) string {
	var names []string
	for _, g := range cfg.Gates {
		if g.Fast {
			names = append(names, g.Name)
		}
	}
	if len(names) == 0 {
		return "the suppression is gone from the diff"
	}
	return "the suppression is gone from the diff and the gates " + strings.Join(names, ", ") + " pass"
}

// hostCredentials lists the credentials of the host the sessions could use,
// unless security.allow_host_credentials is set (ADR 0020, item 6).
func (s *Supervisor) hostCredentials(ctx context.Context) ([]string, error) {
	if s.cfg.Project.Config.Security.AllowHostCredentials {
		return nil, nil
	}
	if s.d.HostCredentials == nil {
		return nil, fmt.Errorf("no check of the host credentials: %w", ports.ErrPermanent)
	}
	return s.d.HostCredentials(ctx)
}
