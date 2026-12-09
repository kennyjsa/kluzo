package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// The sync of main (ADR 0003): a hotfix that enters main reaches the milestone
// between two integrations, at the start of one (never in the middle), with
// the gates of the milestone right after. The merge is a commit made off the
// branch: a conflict or a red gate leaves the milestone as it was.

// syncMain reconciles the milestone branch with its remote and brings main in
// when it has commits the branch lacks: merge commit "sync main <sha7>", the
// full gates on it, then the move and the push of the branch and
// milestone.synced. It returns the tip the integration of n goes on from, and
// false when the sync paused the workspace (a conflict, or red gates): the
// branch is untouched and n is not integrated.
func (s *Supervisor) syncMain(ctx context.Context, n store.NodeRow) (string, bool, error) {
	tip, err := s.syncMilestone(ctx)
	if err != nil {
		return "", false, err
	}
	r, err := s.remote(ctx)
	if err != nil {
		return "", false, err
	}
	m, err := s.d.Git.MergeMain(ctx, s.cfg.Repo, r, s.mainBranch(), s.cfg.Branch)
	if err != nil {
		return "", false, err
	}
	if m.Commit == "" && m.Conflict == nil {
		return tip, true, nil // main has nothing the milestone lacks
	}
	if m.Tip != tip {
		return "", false, fmt.Errorf("the milestone moved from %s to %s during the sync of main", tip, m.Tip) // run again
	}
	if m.Conflict != nil {
		return "", false, s.pauseSync(ctx, contracts.MilestoneSyncFailed{MainSHA: m.Main, Cause: contracts.SyncConflict, Files: m.Conflict},
			"Merging "+s.mainBranch()+" into "+s.cfg.Branch+" conflicts in: "+strings.Join(m.Conflict, ", ")+". The milestone was not touched; merge it by hand, then resume.")
	}
	failed, err := s.syncGates(ctx, n, m.Commit)
	if err != nil {
		return "", false, err
	}
	if len(failed) > 0 {
		return "", false, s.pauseSync(ctx, contracts.MilestoneSyncFailed{MainSHA: m.Main, Cause: contracts.SyncGates, Detail: strings.Join(failed, ", ")},
			"The gates failed on the milestone after merging "+s.mainBranch()+" ("+strings.Join(failed, ", ")+"). The milestone was not touched; fix main, then resume.")
	}
	if err := s.d.Git.AdvanceBranch(ctx, s.cfg.Repo, m, s.cfg.Branch); err != nil {
		return "", false, err
	}
	if err := s.push(ctx, branchRef(s.cfg.Branch)+":"+branchRef(s.cfg.Branch)); err != nil {
		// Refused: undo the move, so the next run syncs the branch and merges main again.
		if rerr := s.d.Git.ResetBranch(ctx, s.cfg.Repo, s.cfg.Branch, m.Tip, m.Commit); rerr != nil {
			return "", false, errors.Join(err, rerr)
		}
		return "", false, err
	}
	body, _ := json.Marshal(contracts.MilestoneSynced{BeforeSHA: m.Tip, AfterSHA: m.Commit, MainSHA: m.Main}) // plain data
	return m.Commit, true, s.append(ctx, store.Event{Kind: contracts.EventMilestoneSynced, Payload: body})
}

// syncGates runs the full gates, with the definitions of the merge commit, on
// the merge commit, in the gates checkout of n, and returns the failed ones.
func (s *Supervisor) syncGates(ctx context.Context, n store.NodeRow, commit string) ([]string, error) {
	frozen, err := s.frozen(ctx, commit)
	if err != nil {
		return nil, err
	}
	results, events, err := s.runGates(ctx, n, core.Run{Base: commit, Head: commit}, core.FlowStep{}, s.flow.FullGates(), frozen, branchRef(s.branch(n)))
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		e.NodeID = n.ID
		if err := s.append(ctx, e); err != nil {
			return nil, err
		}
	}
	return failedGates(results), nil
}

// pauseSync pauses the workspace for a sync that did not go through: the
// event and the notification with the cause, and the pause, in one
// transaction. A workspace a person already paused stays as it is.
func (s *Supervisor) pauseSync(ctx context.Context, failed contracts.MilestoneSyncFailed, body string) error {
	h, err := s.header()
	if err != nil {
		return err
	}
	notify, err := s.effectSpecs(h, "", "", []core.Effect{{Kind: core.EffectNotify, Key: "notify", Title: "Workspace paused: sync with " + s.mainBranch(), Body: body, Priority: ports.PriorityHigh}})
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(failed) // plain data
	err = s.d.DB.Tx(ctx, func(t *store.Tx) error {
		if _, err := t.Append(store.Event{Header: h, Kind: contracts.EventMilestoneSyncFailed, Payload: payload}, notify...); err != nil {
			return err
		}
		th, err := s.header()
		if err != nil {
			return err
		}
		return s.transitionWorkspace(t, core.TriggerPause, th, "")
	})
	if errors.Is(err, core.ErrInvalidTransition) {
		return nil
	}
	return err
}
