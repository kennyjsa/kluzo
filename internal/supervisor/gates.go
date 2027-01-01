package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// gates runs the gates of a gate step through the Gates port, against the
// last commit of the implementer, with the definitions frozen at the base of
// the attempt, and stores them as GatesDone with their gate.started and
// gate.finished events. With Freshness it runs the full gates again on the
// rebased branch of an integrating node. The node branch is pushed, with the
// credentials of the bot, before a gate that reads the CI of the tracker.
// Green gates that lead to the merge queue come with the check of the areas
// (ADR 0011). A gate that could not run is an error: the outbox runs the
// effect again.
func (s *Supervisor) gates(ctx context.Context, f store.Effect, p effectPayload) error {
	n, err := s.node(ctx, p.Node)
	if err != nil {
		return err
	}
	r, err := run(n)
	if err != nil {
		return err
	}
	if r.Step != p.Do.Step || (p.Do.Freshness && n.State != core.NodeIntegrating) {
		return s.decide(ctx, n, core.GatesDone{Step: p.Do.Step}, completed(f)) // stale: dropped by the core
	}
	st := s.flow.Steps[r.Step]
	names := st.Gates
	if p.Do.Freshness {
		names = s.flow.FullGates()
	}
	frozen, err := s.frozen(ctx, r.Base)
	if err != nil {
		return err
	}
	in := core.GatesDone{Step: r.Step, Freshness: p.Do.Freshness}
	results, events, err := s.runGates(ctx, n, r, st, names, frozen, branchRef(s.branch(n)))
	if err != nil {
		return err
	}
	in.Results = results
	green := len(failedGates(in.Results)) == 0
	switch {
	case p.Do.Freshness && !green:
		if in.Changed, err = s.changedSince(ctx, r.Base, r.Tip); err != nil {
			return err
		}
	case !p.Do.Freshness && green && s.flow.Steps[r.Step+1].Kind == core.StepMergeQueue:
		areas, err := s.areaCheck(ctx, n, r)
		if err != nil {
			return err
		}
		events = append(events, areas...)
	}
	// The finished gates are journaled with the decision they lead to.
	return s.decide(ctx, n, in, completed(f), events...)
}

// runGates runs the gates in names, in a clean checkout of the commit r.Head,
// never in the worktree of the node: ignored files, index flags and caches
// there are the agent's (ADR 0020). It uses the definitions of frozen: each gate journals gate.started
// now and returns its gate.finished event with the results. A gate that reads
// the CI of the tracker gets the commit pushed to pushRef first.
func (s *Supervisor) runGates(ctx context.Context, n store.NodeRow, r core.Run, st core.FlowStep, names []string, frozen *config.Config, pushRef string) ([]ports.GateResult, []store.Event, error) {
	dir := s.gatesCheckout(n)
	if err := s.d.Git.Checkout(ctx, s.cfg.Repo, dir, r.Head); err != nil {
		return nil, nil, err
	}
	if err := s.setup(ctx, n, dir, gatesPlace); err != nil {
		return nil, nil, fmt.Errorf("prepare the checkout of the gates: %w", err)
	}
	var results []ports.GateResult
	var events []store.Event
	pushed := false
	for _, g := range names {
		i := slices.IndexFunc(frozen.Gates, func(d config.Gate) bool { return d.Name == g })
		if i < 0 {
			return nil, nil, fmt.Errorf("gate %s is not in %s at %s: %w", g, configFile, r.Base, ports.ErrPermanent)
		}
		def := frozen.Gates[i]
		if def.Source == "tracker" && !pushed {
			if err := s.push(ctx, "+"+r.Head+":"+pushRef); err != nil {
				return nil, nil, err
			}
			pushed = true
		}
		started, _ := json.Marshal(contracts.GateRun{Gate: g, SHA: r.Head}) // plain data
		if err := s.append(ctx, store.Event{Kind: contracts.EventGateStarted, NodeID: n.ID, Payload: started}); err != nil {
			return nil, nil, err
		}
		run, err := s.gateRun(n, r, st, def, dir)
		if err != nil {
			return nil, nil, err
		}
		res, err := s.d.Gates.Run(ctx, run)
		if err != nil {
			return nil, nil, err
		}
		res.Gate = g
		results = append(results, res)
		finished, _ := json.Marshal(contracts.GateRun{Gate: g, SHA: r.Head, State: res.State, LogRef: res.LogRef, Findings: len(res.Failures)})
		events = append(events, store.Event{Kind: contracts.EventGateFinished, Payload: finished})
	}
	return results, events, nil
}

// baseSHAEnv names the variable that carries the base commit of the node to
// its gates.
const baseSHAEnv = "KLUZO_BASE_SHA"

// gateRun is the run of one gate in the checkout dir: its frozen definition,
// and an environment with only its env_allow, the caches,
// COMPOSE_PROJECT_NAME and KLUZO_BASE_SHA, the commit the attempt started from,
// so a gate can look at the diff of the node alone (ADR 0020, ADR 0025).
func (s *Supervisor) gateRun(n store.NodeRow, r core.Run, st core.FlowStep, def config.Gate, dir string) (ports.GateRun, error) {
	env, err := s.env(n, gatesPlace, def.EnvAllow)
	if err != nil {
		return ports.GateRun{}, err
	}
	var secrets []string
	for _, kv := range env {
		if k, v, _ := strings.Cut(kv, "="); slices.Contains(def.EnvAllow, k) {
			secrets = append(secrets, v)
		}
	}
	return ports.GateRun{
		Workspace: s.cfg.Workspace, Node: n.ID, Gate: def.Name, SHA: r.Head, Workdir: dir, Fast: st.Fast,
		Command: def.Run, Tracker: def.Source == "tracker", RequiredChecks: def.RequiredChecks, Timeout: def.Timeout, Report: def.Report, Format: def.Format, FailOn: def.FailOn,
		Env: append(env, baseSHAEnv+"="+r.Base), Secrets: secrets,
	}, nil
}

// failedGates lists the names of the gates that did not pass.
func failedGates(results []ports.GateResult) []string {
	var out []string
	for _, g := range results {
		if g.State != ports.GatePassed {
			out = append(out, g.Gate)
		}
	}
	return out
}
