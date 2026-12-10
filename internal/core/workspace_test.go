package core

import (
	"errors"
	"slices"
	"testing"
)

func TestNextWorkspace(t *testing.T) {
	tests := []struct {
		from    WorkspaceState
		trigger WorkspaceTrigger
		want    WorkspaceState
		wantErr bool
	}{
		{WorkspaceNone, TriggerCreate, WorkspaceRefining, false},
		{WorkspaceNone, TriggerCreateWithPlan, WorkspaceAwaitingApproval, false},
		{WorkspaceRefining, TriggerPlanProposed, WorkspaceAwaitingApproval, false},
		{WorkspaceAwaitingApproval, TriggerPlanRejected, WorkspaceRefining, false},
		{WorkspaceAwaitingApproval, TriggerPlanApproved, WorkspaceApproved, false},
		{WorkspaceApproved, TriggerStart, WorkspaceRunning, false},
		{WorkspaceApproved, TriggerMilestoneFailed, WorkspacePaused, false},
		{WorkspaceRunning, TriggerMilestoneFailed, WorkspacePaused, false},
		{WorkspaceRunning, TriggerPause, WorkspacePaused, false},
		{WorkspaceRunning, TriggerBudget, WorkspacePaused, false},
		{WorkspacePaused, TriggerBudget, WorkspacePaused, true},
		{WorkspacePaused, TriggerResume, WorkspaceRunning, false},
		{WorkspaceRunning, TriggerAllIntegrated, WorkspaceClosing, false},
		{WorkspaceClosing, TriggerClosingDone, WorkspaceReadyToMerge, false},
		{WorkspaceClosing, TriggerE2EFailed, WorkspaceRunning, false},
		{WorkspaceReadyToMerge, TriggerMergedToMain, WorkspaceMerged, false},
		{WorkspaceMerged, TriggerArchive, WorkspaceArchived, false},
		{WorkspacePaused, TriggerCancelAll, WorkspaceCancelled, false},
		{WorkspaceClosing, TriggerFatal, WorkspaceFailed, false},
		// Forbidden moves.
		{WorkspaceRefining, TriggerPlanApproved, WorkspaceRefining, true},
		{WorkspaceApproved, TriggerPause, WorkspaceApproved, true},
		{WorkspaceRefining, TriggerMilestoneFailed, WorkspaceRefining, true},
		{WorkspacePaused, TriggerMilestoneFailed, WorkspacePaused, true},
		{WorkspaceMerged, TriggerCancelAll, WorkspaceMerged, true},
		{WorkspaceCancelled, TriggerFatal, WorkspaceCancelled, true},
		{WorkspaceNone, TriggerCancelAll, WorkspaceNone, true},
	}
	for _, tt := range tests {
		got, err := NextWorkspace(tt.from, tt.trigger)
		if (err != nil) != tt.wantErr || (err != nil && !errors.Is(err, ErrInvalidTransition)) {
			t.Errorf("%q + %s: err = %v, wantErr %v", tt.from, tt.trigger, err, tt.wantErr)
		}
		if got != tt.want {
			t.Errorf("%q + %s = %q, want %q", tt.from, tt.trigger, got, tt.want)
		}
	}
}

func TestWorkspaceEffects(t *testing.T) {
	for _, tt := range []struct {
		from, to  WorkspaceState
		trigger   WorkspaceTrigger
		milestone MilestoneState
		want      EffectKind
	}{
		{WorkspaceNone, WorkspaceAwaitingApproval, TriggerCreateWithPlan, MilestonePending, EffectEnsureMilestone},
		{WorkspaceNone, WorkspaceRefining, TriggerCreate, MilestonePending, EffectEnsureMilestone},
		{WorkspaceRunning, WorkspaceClosing, TriggerAllIntegrated, MilestoneDone, EffectOpenPR},
		{WorkspaceReadyToMerge, WorkspaceMerged, TriggerMergedToMain, MilestoneDone, EffectCleanupWorkspace},
		{WorkspaceRunning, WorkspaceCancelled, TriggerCancelAll, MilestoneDone, EffectCleanupWorkspace},
		{WorkspaceApproved, WorkspacePaused, TriggerMilestoneFailed, MilestoneFailed, EffectNotify},
		{WorkspaceRunning, WorkspacePaused, TriggerMilestoneFailed, MilestoneFailed, EffectNotify},
		// resume queues the milestone branch again only after it failed.
		{WorkspacePaused, WorkspaceRunning, TriggerResume, MilestoneFailed, EffectEnsureMilestone},
		{WorkspacePaused, WorkspaceRunning, TriggerResume, MilestoneDone, ""},
		{WorkspacePaused, WorkspaceRunning, TriggerResume, MilestonePending, ""},
		{WorkspaceApproved, WorkspaceRunning, TriggerStart, MilestoneDone, ""},
		{WorkspaceRunning, WorkspacePaused, TriggerPause, MilestoneDone, ""},
		{WorkspaceRunning, WorkspacePaused, TriggerBudget, MilestoneDone, ""},
		{WorkspaceClosing, WorkspaceReadyToMerge, TriggerClosingDone, MilestoneDone, ""},
		{WorkspaceMerged, WorkspaceArchived, TriggerArchive, MilestoneDone, ""},
	} {
		got := WorkspaceEffects(WorkspaceMove{From: tt.from, To: tt.to, Trigger: tt.trigger, Milestone: tt.milestone})
		if (tt.want == "") != (len(got) == 0) || (len(got) > 0 && (len(got) != 1 || got[0].Kind != tt.want)) {
			t.Errorf("%q → %q (%s, milestone %s): %+v, want %q", tt.from, tt.to, tt.trigger, tt.milestone, got, tt.want)
		}
	}
}

// The milestone branch effect gates the workspace (state-machine.md): an
// approved workspace starts once it is done and pauses when it failed; a
// running one pauses when it failed again after a resume; nothing is
// dispatched until it is done.
func TestMilestoneGate(t *testing.T) {
	for _, tt := range []struct {
		ws       WorkspaceState
		m        MilestoneState
		trigger  WorkspaceTrigger // "": none
		dispatch bool
	}{
		{WorkspaceApproved, MilestonePending, "", false},
		{WorkspaceApproved, MilestoneDone, TriggerStart, false},
		{WorkspaceApproved, MilestoneFailed, TriggerMilestoneFailed, false},
		{WorkspaceRunning, MilestonePending, "", false},
		{WorkspaceRunning, MilestoneDone, "", true},
		{WorkspaceRunning, MilestoneFailed, TriggerMilestoneFailed, false},
		{WorkspacePaused, MilestoneFailed, "", false},
		{WorkspacePaused, MilestoneDone, "", false},
		{WorkspaceRefining, MilestoneFailed, "", false},
		{WorkspaceAwaitingApproval, MilestoneDone, "", false},
		{WorkspaceClosing, MilestoneDone, "", false},
	} {
		got, ok := MilestoneTrigger(tt.ws, tt.m)
		if got != tt.trigger || ok != (tt.trigger != "") {
			t.Errorf("%s, milestone %s: trigger %q %v, want %q", tt.ws, tt.m, got, ok, tt.trigger)
		}
		if d := WorkOf(tt.ws, tt.m, ""); (d == WorkAll) != tt.dispatch {
			t.Errorf("%s, milestone %s: work %v", tt.ws, tt.m, d)
		}
		if ok {
			if _, err := NextWorkspace(tt.ws, got); err != nil {
				t.Errorf("%s + %s: %v", tt.ws, got, err)
			}
		}
	}
}

func TestAllIntegrated(t *testing.T) {
	for _, tt := range []struct {
		nodes []NodeState
		want  bool
	}{
		{nil, false},
		{[]NodeState{NodeIntegrated}, true},
		{[]NodeState{NodeIntegrated, NodeCancelled}, true},
		{[]NodeState{NodeCancelled}, false},
		{[]NodeState{NodeIntegrated, NodeQueued}, false},
		{[]NodeState{NodeIntegrated, NodeFailed}, false},
	} {
		if got := AllIntegrated(tt.nodes); got != tt.want {
			t.Errorf("AllIntegrated(%v) = %v", tt.nodes, got)
		}
	}
}

// The merge on main closes the tracker milestone only when every node was
// integrated: a cancelled node leaves an open issue in it.
func TestWorkspaceEffectsCloseMilestone(t *testing.T) {
	for _, tt := range []struct {
		name  string
		to    WorkspaceState
		nodes []NodeState
		want  []EffectKind
	}{
		{"all integrated", WorkspaceMerged, []NodeState{NodeIntegrated, NodeIntegrated}, []EffectKind{EffectCloseMilestone, EffectCleanupWorkspace}},
		{"one cancelled", WorkspaceMerged, []NodeState{NodeIntegrated, NodeCancelled}, []EffectKind{EffectCleanupWorkspace}},
		{"no nodes", WorkspaceMerged, nil, []EffectKind{EffectCleanupWorkspace}},
		{"cancelled workspace", WorkspaceCancelled, []NodeState{NodeIntegrated}, []EffectKind{EffectCleanupWorkspace}},
	} {
		var got []EffectKind
		for _, e := range WorkspaceEffects(WorkspaceMove{From: WorkspaceReadyToMerge, To: tt.to, Trigger: TriggerMergedToMain, Milestone: MilestoneDone, Nodes: tt.nodes}) {
			got = append(got, e.Kind)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: effects = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// A merged workspace tags the merge commit when the plan has a tag, before the
// cleanup, whether or not the milestone closes; without a tag only the cleanup
// of the branches happens (a cancelled workspace never tags).
func TestWorkspaceEffectsTag(t *testing.T) {
	for _, tt := range []struct {
		name  string
		to    WorkspaceState
		tag   string
		nodes []NodeState
		want  []EffectKind
	}{
		{"tag", WorkspaceMerged, "v1.0.0", []NodeState{NodeIntegrated}, []EffectKind{EffectTagMilestone, EffectCloseMilestone, EffectCleanupWorkspace}},
		{"tag with a cancelled node", WorkspaceMerged, "v1.0.0", []NodeState{NodeIntegrated, NodeCancelled}, []EffectKind{EffectTagMilestone, EffectCleanupWorkspace}},
		{"no tag", WorkspaceMerged, "", []NodeState{NodeIntegrated}, []EffectKind{EffectCloseMilestone, EffectCleanupWorkspace}},
		{"cancelled", WorkspaceCancelled, "v1.0.0", []NodeState{NodeIntegrated}, []EffectKind{EffectCleanupWorkspace}},
	} {
		effects := WorkspaceEffects(WorkspaceMove{From: WorkspaceReadyToMerge, To: tt.to, Trigger: TriggerMergedToMain, Milestone: MilestoneDone,
			Nodes: tt.nodes, Tag: tt.tag, TagMessage: "Release", MergeSHA: "abc"})
		var got []EffectKind
		for _, e := range effects {
			got = append(got, e.Kind)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: effects = %v, want %v", tt.name, got, tt.want)
		}
		if tt.tag != "" && tt.to == WorkspaceMerged {
			if e := effects[0]; e.Title != "v1.0.0" || e.Body != "Release" || e.Ref != "abc" || e.Key != "tag" {
				t.Errorf("%s: tag effect = %+v", tt.name, e)
			}
		}
	}
}

// A milestone paused for its budget starts no session and no review round,
// and its gates and integration go on; a person's pause stops all of it.
func TestWorkOfBudgetPause(t *testing.T) {
	for _, tt := range []struct {
		ws      WorkspaceState
		m       MilestoneState
		reason  PauseReason
		work    Work
		session bool
		gates   bool
		keeps   bool
	}{
		{WorkspaceRunning, MilestoneDone, "", WorkAll, true, true, true},
		{WorkspacePaused, MilestoneDone, PauseBudget, WorkFinish, false, true, true},
		{WorkspacePaused, MilestoneDone, PauseReason(TriggerPause), WorkNone, false, false, false},
		{WorkspacePaused, MilestoneFailed, PauseBudget, WorkNone, false, false, true},
		{WorkspaceClosing, MilestoneDone, "", WorkNone, false, false, false},
	} {
		w := WorkOf(tt.ws, tt.m, tt.reason)
		if w != tt.work {
			t.Errorf("%s/%s/%q: work %v, want %v", tt.ws, tt.m, tt.reason, w, tt.work)
		}
		if w.Allows(EffectSession) != tt.session || w.Allows(EffectGates) != tt.gates || w.Allows(EffectMerge) != tt.gates || w.Allows(EffectRebase) != tt.gates {
			t.Errorf("%s/%s/%q: allows session %v gates %v", tt.ws, tt.m, tt.reason, w.Allows(EffectSession), w.Allows(EffectGates))
		}
		if !w.Allows(EffectNotify) {
			t.Errorf("%s/%s/%q: a notification is held", tt.ws, tt.m, tt.reason)
		}
		if k := KeepsSessions(tt.ws, tt.reason); k != tt.keeps {
			t.Errorf("%s/%q: keeps sessions %v, want %v", tt.ws, tt.reason, k, tt.keeps)
		}
	}
}

// The budget is reached at the limit, not before; no budget never is.
func TestBudgetReached(t *testing.T) {
	for _, tt := range []struct {
		spent, limit int64
		want         bool
	}{{99, 100, false}, {100, 100, true}, {101, 100, true}, {500, 0, false}} {
		if got := BudgetReached(tt.spent, tt.limit); got != tt.want {
			t.Errorf("BudgetReached(%d, %d) = %v", tt.spent, tt.limit, got)
		}
	}
}
