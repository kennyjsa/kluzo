// Package supervisor is the imperative shell of a workspace: it turns what
// happens (a ready node, a session that ended, gates that ran) into inputs of
// core.Apply, stores each decision in one transaction with its effects, and
// runs the effects of the outbox through the ports (ADRs 0012 and 0013).
package supervisor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/gitops"
	"github.com/kennyjsa/kluzo/internal/mcp"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/docker"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// Deps are the ports and services the supervisor drives.
type Deps struct {
	DB      *store.DB
	Clock   clock.Clock
	IDs     *ids.Generator
	Tracker ports.Tracker
	Runtime ports.Runtime
	// Others are the runtimes of the other harnesses a role may use (a role
	// on opencode falls back to claude-code, or the other way round), by
	// harness name; Runtime serves a role that names no other.
	Others   map[string]ports.Runtime
	MCP      *mcp.Server
	Git      *gitops.Git
	Gates    ports.Gates
	Notifier ports.Notifier
	// SCM creates the milestone branch on the remote, opens the PR
	// milestone → main and observes its merge.
	SCM ports.SCM
	// GitToken is the token of the bot for git fetch and push; nil when the
	// remote needs none (a local path).
	GitToken func(context.Context) (string, error)
	// Docker removes the Docker resources of nodes and workspaces (ADR 0025).
	Docker *docker.Docker
	Nonce  func() (string, error) // the envelope nonce of each prompt
	// CodeMap is the code index of the workspace (ADR 0021); nil, or
	// code_map.adapter none, means the kluzo_code_* tools are not served.
	CodeMap ports.CodeMapper
	// HostCredentials finds the credentials of the host visible to the
	// sessions (hostcred.Check with gitops.HostCredentialHelpers).
	HostCredentials func(context.Context) ([]string, error)
	Log             *slog.Logger
}

// missing names the required dependencies left out: all of them but
// GitToken (a remote that needs none), CodeMap (no index), Others (one harness) and Log (discarded
// when nil).
func (d Deps) missing() []string {
	var out []string
	for _, dep := range []struct {
		name string
		set  bool
	}{
		{"DB", d.DB != nil}, {"Clock", d.Clock != nil}, {"IDs", d.IDs != nil}, {"Tracker", d.Tracker != nil},
		{"Runtime", d.Runtime != nil}, {"MCP", d.MCP != nil}, {"Git", d.Git != nil}, {"Gates", d.Gates != nil},
		{"Notifier", d.Notifier != nil}, {"SCM", d.SCM != nil}, {"Docker", d.Docker != nil}, {"Nonce", d.Nonce != nil},
		{"HostCredentials", d.HostCredentials != nil},
	} {
		if !dep.set {
			out = append(out, dep.name)
		}
	}
	return out
}

// Config is the workspace the supervisor runs.
type Config struct {
	Project   *config.Project
	Workspace string // ws_<ulid>
	Milestone string // title of the milestone
	Repo      string // the main checkout
	Remote    string // the URL of the repository the bot pushes to
	Branch    string // the milestone branch, milestone/<name>
	Dir       string // the workspace directory: worktrees/, home/, cache/, logs/
	Downloads string // the shared download cache of the project (ADR 0025)
	// ParentEnv is the environment of Kluzo, read only for the env_allow of
	// worktree.setup.
	ParentEnv []string
	// Tag and TagMessage are the tag of the plan, set on the merge commit when
	// the milestone is merged on main; empty is no tag.
	Tag, TagMessage string
	// Criteria are the acceptance criteria of each node, by issue reference.
	Criteria map[string][]core.Criterion
	// Idle is how long Run waits when there is nothing to do (default 5 s).
	Idle time.Duration
	// Version is the Kluzo version, for the session manifest.
	Version string
}

// Supervisor runs one workspace. The loop (Step, Run) is one goroutine; the
// sessions and the gates it starts run in goroutines of their own, up to
// scheduler.max_parallel at a time (ADR 0028, D2).
type Supervisor struct {
	d    Deps
	cfg  Config
	flow core.Flow
	// polled is when the merge on main was last observed.
	polled time.Time
	// labelsPolled and labelCursor pace and position the read of the label
	// changes that decide proposals.
	labelsPolled time.Time
	labelCursor  string
	// answersPolled is when the comments of the questions were last read, and
	// cursors the last comment read of each issue.
	answersPolled time.Time
	cursors       map[string]string
	// impasse is the body of the last impasse notified; empty when none.
	impasse string
	// queueWarned are the nodes (ids) already warned for the wait they are
	// in; a node that stops waiting leaves the set.
	queueWarned map[string]bool

	// indexed is the commit the code index reflects, under indexMu.
	indexMu sync.Mutex
	indexed string

	mu sync.Mutex
	// flying are the effects running in a goroutine; its size is the
	// semaphore of the sessions and gates. failed is the first error of one.
	flying map[string]struct{}
	failed error
	wg     sync.WaitGroup
	// wake tells the loop that a goroutine ended.
	wake chan struct{}
}

// New checks the node flow and returns the supervisor.
func New(d Deps, cfg Config) (*Supervisor, error) {
	flow, err := nodeFlow(cfg.Project)
	if err != nil {
		return nil, err
	}
	if missing := d.missing(); len(missing) > 0 || cfg.Remote == "" {
		if cfg.Remote == "" {
			missing = append(missing, "the remote")
		}
		return nil, fmt.Errorf("supervisor: missing %s", strings.Join(missing, ", "))
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Idle == 0 {
		cfg.Idle = 5 * time.Second
	}
	return &Supervisor{d: d, cfg: cfg, flow: flow, flying: map[string]struct{}{}, wake: make(chan struct{}, 1)}, nil
}

// nodeFlow converts flows/node.yaml to the flow of the core.
func nodeFlow(p *config.Project) (core.Flow, error) {
	f := p.Flows["node"]
	if f == nil {
		return core.Flow{}, fmt.Errorf("%w: flows/node.yaml is missing", core.ErrFlowShape)
	}
	fast := map[string]bool{}
	for _, g := range p.Config.Gates {
		fast[g.Name] = g.Fast
	}
	index := func(id string, def int) int {
		if i := slices.IndexFunc(f.Steps, func(s config.Step) bool { return s.ID == id }); i >= 0 {
			return i
		}
		return def
	}
	var out core.Flow
	for _, s := range f.Steps {
		st := core.FlowStep{ID: s.ID}
		switch {
		case s.Role != "":
			st.Kind, st.Role, st.Phase = core.StepRole, s.Role, core.NodeState(s.Phase)
			st.OnReject, st.MaxRounds = index(s.OnReject, -1), s.MaxRounds
		case len(s.Gate) > 0:
			st.Kind, st.Gates, st.OnFail, st.MaxRetries = core.StepGate, s.Gate, index(s.OnFail, 0), s.MaxRetries
			st.Fast = !slices.ContainsFunc(s.Gate, func(g string) bool { return !fast[g] })
			if st.Fast && st.MaxRetries == 0 {
				st.MaxRetries = core.DefaultFastRetries
			}
		case s.MergeQueue != "":
			st.Kind = core.StepMergeQueue
		default:
			return core.Flow{}, fmt.Errorf("%w: step %q is not a role, gate or merge_queue step", core.ErrFlowShape, s.ID)
		}
		out.Steps = append(out.Steps, st)
	}
	for _, r := range p.Config.Triage.Rules {
		out.Triage = append(out.Triage, core.TriageRule{Name: r.Name, Action: r.Action, Max: r.Max, Match: core.TriageMatch(r.Match)})
	}
	out.AskTriage = p.Roles[contracts.TriageRole] != nil
	out.Fallbacks = map[string]string{}
	for name, ro := range p.Roles {
		if ro.Fallback.Model != "" {
			out.Fallbacks[name] = ro.Fallback.Model
		}
	}
	return out, out.Validate()
}

// Run repeats Step until ctx ends, waiting Idle when there is nothing to do.
// It returns only after every session and gate it started has ended.
func (s *Supervisor) Run(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer func() { cancel(); s.wg.Wait() }()
	s.cleanLogs()
	for {
		busy, err := s.Step(ctx)
		if parent.Err() != nil {
			return nil // stopping: what was in flight stays pending for the restart
		}
		if err != nil {
			return err
		}
		if busy {
			continue
		}
		if done, err := s.over(ctx); err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(s.cfg.Idle):
		}
	}
}

// over reports whether the workspace is over (merged, cancelled, failed
// or archived) with nothing left in the outbox: Run then returns.
func (s *Supervisor) over(ctx context.Context) (bool, error) {
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil || snap.Workspace == nil || snap.Workspace.State.Active() {
		return false, err
	}
	pending, err := s.d.DB.PendingEffects(ctx, farFuture, 1)
	return len(pending) == 0, err
}

// Step does one round of work: it starts an approved workspace once its
// milestone branch is ready (or pauses it when the branch failed for good),
// marks ready the planned nodes whose dependencies are integrated, gives the
// merge queue to the next queued node, closes the workspace when every node
// is integrated, dispatches a ready node while fewer than max_parallel nodes
// are in work, observes the merge on main of a workspace ready to merge, and
// runs the next pending effect: a session or the gates start in a goroutine
// (at most max_parallel at once) and Step goes on; the other effects run in
// the loop. With nothing else to do, Step waits for a goroutine to end. A
// workspace that is not
// running, or whose milestone branch is not ready, starts no session, no gate
// and no integration, but its labels, comments, notifications and cleanups
// still go out. It reports whether it did anything.
func (s *Supervisor) Step(ctx context.Context) (bool, error) {
	if err := s.takeFailure(); err != nil {
		return false, err
	}
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil || snap.Workspace == nil {
		return false, err
	}
	w := snap.Workspace
	if trigger, ok := core.MilestoneTrigger(w.State, w.Milestone); ok {
		return true, s.moveWorkspace(ctx, trigger)
	}
	s.watchProposalLabels(ctx, w)
	if w.State.Active() {
		if answered, err := s.watchAnswers(ctx); answered || err != nil {
			return answered, err
		}
	}
	work := core.WorkOf(w.State, w.Milestone, w.PauseReason)
	var busy bool
	switch {
	case work != core.WorkNone:
		busy, err = s.schedule(ctx, snap, work)
		if errors.Is(err, core.ErrInvalidTransition) {
			// A person moved the node meanwhile (kluzo node): a later step
			// reads it again, after the idle wait.
			s.d.Log.Warn("scheduling refused: the node moved", "workspace", s.cfg.Workspace, "err", err)
			return false, nil
		}
	case w.State == core.WorkspaceReadyToMerge:
		busy, err = s.watchMerge(ctx, w)
	}
	if busy || err != nil {
		return busy, err
	}
	// Read before the outbox: an effect that ends in between is settled
	// there already, so it is skipped either way.
	flying := s.inFlight()
	f, ok, err := s.next(ctx, work, w.Milestone == core.MilestoneDone, flying)
	if err != nil {
		return false, err
	}
	switch {
	case !ok:
		return s.await(ctx, len(flying) > 0)
	case longEffect(core.EffectKind(f.Kind)):
		s.launch(ctx, f)
		return true, nil
	}
	return true, s.execute(ctx, f)
}

// longEffect reports whether an effect runs in a goroutine: a session or
// gates, which take minutes (ADR 0028, D2).
func longEffect(k core.EffectKind) bool {
	return k == core.EffectSession || k == core.EffectTriage || k == core.EffectGates
}

// maxParallel is how many nodes work at once, and how many sessions and
// gates run at once: scheduler.max_parallel, at least 1.
func (s *Supervisor) maxParallel() int { return max(1, s.cfg.Project.Config.Scheduler.MaxParallel) }

// launch runs the session or gates effect in a goroutine. The effect stays
// pending in the outbox, as for any effect, until the goroutine settles it.
func (s *Supervisor) launch(ctx context.Context, f store.Effect) {
	s.mu.Lock()
	s.flying[f.ID] = struct{}{}
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		err := s.execute(ctx, f)
		s.mu.Lock()
		delete(s.flying, f.ID)
		if err != nil && ctx.Err() == nil && s.failed == nil {
			s.failed = err
		}
		s.mu.Unlock()
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}()
}

// takeFailure returns the error a goroutine ended with, once.
func (s *Supervisor) takeFailure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.failed
	s.failed = nil
	return err
}

// inFlight is the effects running in a goroutine now.
func (s *Supervisor) inFlight() map[string]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.flying)
}

// await is the end of a Step with nothing to start. If a goroutine was
// running when the Step looked at the outbox, it reports busy, since what the
// goroutine ended may have queued work; while one still runs it first waits
// for one to end, or for Idle.
func (s *Supervisor) await(ctx context.Context, hadFlying bool) (bool, error) {
	if !hadFlying {
		return false, nil
	}
	if len(s.inFlight()) == 0 {
		return true, nil
	}
	select {
	case <-ctx.Done():
	case <-s.wake:
	case <-time.After(s.cfg.Idle):
	}
	return true, nil
}

// next picks the effect to run: the oldest that is due, except that the
// labels and comments of an issue go out in order (an older one waiting for
// its backoff holds the newer ones, so a stale label never wins), a
// workspace starts only the work its core.Work allows (a pause for the budget
// starts no session, and goes on with gates and integrations), a session or
// gate waits while max_parallel of them run, an effect running in a goroutine
// is skipped (flying), and the plan is committed only once the milestone
// branch is ready.
func (s *Supervisor) next(ctx context.Context, work core.Work, milestone bool, flying map[string]struct{}) (store.Effect, bool, error) {
	now := s.d.Clock.Now()
	pending, err := s.d.DB.PendingEffects(ctx, farFuture, pendingBatch)
	if err != nil {
		return store.Effect{}, false, err
	}
	held := map[string]bool{} // issues with an earlier tracker effect pending
	for _, f := range pending {
		k := core.EffectKind(f.Kind)
		tracker := k == core.EffectLabel || k == core.EffectComment
		var p effectPayload
		_ = json.Unmarshal(f.Payload, &p) // a bad payload fails in execute
		_, going := flying[f.ID]
		switch {
		case going, longEffect(k) && len(flying) >= s.maxParallel():
			continue
		case tracker && held[p.Issue]:
			continue
		case f.NextAt.After(now), !work.Allows(k), !milestone && k == core.EffectCommitPlan:
			held[p.Issue] = held[p.Issue] || tracker
			continue
		}
		return f, true, nil
	}
	return store.Effect{}, false, nil
}

// snapshotGraph is the graph of the nodes of a snapshot, named by issue.
func snapshotGraph(snap store.Snapshot) (core.Graph, error) {
	g := core.Graph{Nodes: map[string]core.GraphNode{}}
	for _, n := range snap.Nodes {
		g.Nodes[n.IssueRef] = core.GraphNode{ID: n.IssueRef, Title: n.Title, State: n.State, Areas: n.Areas}
	}
	for _, e := range snap.Edges {
		from, err := snap.Node(e.From)
		if err != nil {
			return g, err
		}
		to, err := snap.Node(e.To)
		if err != nil {
			return g, err
		}
		g.Edges = append(g.Edges, core.Edge{From: from.IssueRef, To: to.IssueRef, Kind: contracts.EdgeKind(e.Kind)})
	}
	return g, nil
}

// farFuture lists every pending effect, due or not.
var farFuture = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// pendingBatch is how many pending effects Step looks at to find one it may run.
const pendingBatch = 200

// schedule applies Ready to the planned nodes the graph says are ready,
// QueueTurn to the queued node whose turn it is, closes the workspace when
// every node is integrated, and applies Dispatch to the next ready node: one
// node per turn, while fewer than max_parallel nodes hold a slot.
//
// A workspace paused for its budget (core.WorkFinish) only gives the merge
// queue its turn: nothing else would start a session.
func (s *Supervisor) schedule(ctx context.Context, snap store.Snapshot, work core.Work) (bool, error) {
	g, err := snapshotGraph(snap)
	if err != nil {
		return false, err
	}
	s.warnQueueWaits(ctx, snap, g)
	// The graph names its nodes by issue: every ref it returns is a node of
	// the snapshot.
	byRef := func(ref string) store.NodeRow { n, _ := snap.NodeByIssue(ref); return n }
	if work == core.WorkAll {
		for _, ref := range g.Ready() {
			if n := byRef(ref); n.State == core.NodePlanned {
				return true, s.decide(ctx, n, core.Ready{}, nil)
			}
		}
	}
	if ref, ok := g.NextToIntegrate(); ok {
		return true, s.decide(ctx, byRef(ref), core.QueueTurn{}, nil)
	}
	if work != core.WorkAll {
		return false, nil
	}
	if core.AllIntegrated(nodeStates(snap.Nodes, func(n store.NodeRow) core.NodeState { return n.State })) {
		return true, s.moveWorkspace(ctx, core.TriggerAllIntegrated)
	}
	// NextToDispatch frees the slot of a blocked node but keeps its areas.
	if next := g.NextToDispatch(s.maxParallel()); len(next) > 0 {
		return true, s.decide(ctx, byRef(next[0]), core.Dispatch{}, nil)
	}
	s.warnImpasse(ctx, g)
	return false, nil
}

// warnImpasse notifies, once per impasse, that queued and blocked nodes wait
// for each other's areas, naming the nodes and the areas, so the loop is never
// still without saying why.
func (s *Supervisor) warnImpasse(ctx context.Context, g core.Graph) {
	im, ok := g.Deadlock(s.maxParallel())
	if !ok {
		s.impasse = ""
		return
	}
	body := fmt.Sprintf("queued #%s wait for blocked #%s over the areas %s: kluzo node retry or unblock the blocked one",
		strings.Join(im.Queued, ", #"), strings.Join(im.Blocked, ", #"), strings.Join(im.Areas, ", "))
	if body == s.impasse {
		return
	}
	s.impasse = body
	if err := s.d.Notifier.Notify(ctx, ports.Notification{Title: "Workspace stuck: nodes wait for each other", Body: body, Priority: ports.PriorityHigh, Group: s.cfg.Workspace}); err != nil {
		s.d.Log.Warn("notify failed", "err", err)
	}
}

// nodeStates lists the state of each node, however the caller holds them.
func nodeStates[N any](nodes []N, state func(N) core.NodeState) []core.NodeState {
	states := make([]core.NodeState, len(nodes))
	for i, n := range nodes {
		states[i] = state(n)
	}
	return states
}

// effectPayload is what an effect of the node flow carries in the outbox.
type effectPayload struct {
	Node  string      `json:"node"`
	Issue string      `json:"issue"`
	Do    core.Effect `json:"do"`
}

// header is a new journal entry header.
func (s *Supervisor) header() (store.Header, error) {
	now := s.d.Clock.Now()
	id, err := s.d.IDs.New(ids.Event, now)
	return store.Header{ID: id, TS: now}, err
}

// run decodes the run of a node.
func run(n store.NodeRow) (core.Run, error) {
	var r core.Run
	if len(n.Flow) == 0 {
		return r, nil
	}
	if err := json.Unmarshal(n.Flow, &r); err != nil {
		return r, fmt.Errorf("node %s: bad flow: %w", n.ID, err)
	}
	return r, nil
}

// limits are the node limits for the core.
func (s *Supervisor) limits(n store.NodeRow) core.Limits {
	attempts := n.Budget.Attempts
	if attempts == 0 {
		attempts = s.cfg.Project.Config.Budgets.Node.Attempts
	}
	return core.Limits{MaxAttempts: attempts}
}

// settleFn records, in the transaction of a decision, what happens to the
// effect whose run produced the input: done, or retried later.
type settleFn func(t *store.Tx, at time.Time) error

// completed marks the effect done.
func completed(f store.Effect) settleFn {
	return func(t *store.Tx, at time.Time) error { return t.CompleteEffect(f.ID, at) }
}

// retried schedules the next run of the effect after the wait.
func retried(f store.Effect, wait time.Duration, why string) settleFn {
	return func(t *store.Tx, at time.Time) error { return t.RetryEffect(f.ID, why, at.Add(wait)) }
}

// decide applies an input to a node and stores the decision in one
// transaction: the journal entries of what happened (extra), the moves, the
// workspace trigger, the new run with its effects, and what happens to the
// effect whose run produced the input, if any.
//
// The decision is taken on the node as read before the transaction; when
// another process moved the node in between (kluzo node, kluzo proposal, or
// the loop of kluzo run), the transaction is refused and the decision is
// taken again on the node as it is now.
func (s *Supervisor) decide(ctx context.Context, n store.NodeRow, in core.Input, settle settleFn, extra ...store.Event) error {
	_, dispatch := in.(core.Dispatch)
	return s.decideRetrying(ctx, n, in, settle, dispatch, extra...)
}

// decideRetrying is decide; with slot, the transaction also refuses to leave
// the node in work while another node holds the work slot or the merge queue,
// or takes an area of the node (the dispatch of the loop and the retry of a
// person).
func (s *Supervisor) decideRetrying(ctx context.Context, n store.NodeRow, in core.Input, settle settleFn, slot bool, extra ...store.Event) error {
	for tries := 1; ; tries++ {
		err := s.decideOnce(ctx, n, in, settle, slot, extra...)
		if !errors.Is(err, errNodeMoved) || tries == decideTries {
			return err
		}
		if n, err = s.node(ctx, n.ID); err != nil {
			return err
		}
	}
}

// decideTries is how many times a decision is taken again on a node another
// process keeps moving.
const decideTries = 3

// errNodeMoved means the node changed between the read a decision was taken
// on and its transaction.
var errNodeMoved = errors.New("the node moved meanwhile")

// decideOnce is one try of decide.
func (s *Supervisor) decideOnce(ctx context.Context, n store.NodeRow, in core.Input, settle settleFn, slot bool, extra ...store.Event) error {
	r, err := run(n)
	if err != nil {
		return err
	}
	node := core.Node{State: n.State, PrevState: n.PrevState, BlockedReason: n.BlockedReason, Attempt: n.Attempt, Round: n.Round}
	d, err := core.Apply(core.NodeFlow{Node: node, Run: r}, in, s.flow, s.limits(n))
	if errors.Is(err, core.ErrStaleInput) && settle != nil {
		s.d.Log.Warn("stale effect result dropped", "node", n.ID, "err", err)
		return s.d.DB.Tx(ctx, func(t *store.Tx) error { return settle(t, s.d.Clock.Now()) })
	}
	if err != nil {
		return fmt.Errorf("node %s: %w", n.ID, err)
	}
	if p, ok, err := s.proposal(d, in); err != nil || ok {
		if err != nil {
			return err
		}
		extra = append(extra, store.Event{Kind: contracts.EventProposalCreated, Payload: createdBody(p)})
		d.Effects = append(slices.Clone(d.Effects), proposalEffect(p))
	}
	if tr := d.Triage; tr != nil {
		body, _ := json.Marshal(tr) // plain data
		extra = append(extra, store.Event{Kind: contracts.EventTriageDecided, Payload: body})
	}
	if sw := d.Next.Run.Switched; sw != nil && (r.Switched == nil || *r.Switched != *sw) {
		from := r.ModelFor(sw.Role, s.roleModel(s.cfg.Project.Roles[sw.Role]))
		body, _ := json.Marshal(contracts.ModelSwitched{Role: sw.Role, From: from, To: sw.Model}) // plain data
		extra = append(extra, store.Event{Kind: contracts.EventModelSwitched, Payload: body})
	}
	if f := d.Freshness; f != nil {
		body, _ := json.Marshal(contracts.MergeFreshness{ReviewedSHA: f.Reviewed, TipSHA: f.Tip, Rerun: f.Rerun}) // plain data
		extra = append(extra, store.Event{Kind: contracts.EventMergeFreshness, Payload: body})
	}
	return s.d.DB.Tx(ctx, func(t *store.Tx) error {
		if now, err := t.Node(n.ID); err != nil || now != node {
			return cmp.Or(err, fmt.Errorf("node %s: %w", n.ID, errNodeMoved))
		}
		if slot {
			nodes, err := t.NodeSlots()
			if err != nil {
				return err
			}
			if err := slotFree(nodes, n.ID, d.Next.Node.State, s.maxParallel()); err != nil {
				return err
			}
		}
		for _, e := range extra {
			h, err := s.header()
			if err != nil {
				return err
			}
			e.Header, e.NodeID = h, n.ID
			if _, err := t.Append(e); err != nil {
				return err
			}
		}
		for _, m := range d.Moves {
			h, err := s.header()
			if err != nil {
				return err
			}
			got, err := t.TransitionNode(n.ID, m.Event, m.Limits, m.Detail, h)
			if err != nil {
				return err
			}
			if got.State != m.To {
				return fmt.Errorf("node %s: the store reached %s, the core decided %s", n.ID, got.State, m.To)
			}
		}
		if d.Workspace != "" {
			h, err := s.header()
			if err != nil {
				return err
			}
			// A pause the session asks for is moot when the workspace is
			// paused already (for its budget, while the session ran).
			err = s.transitionWorkspace(t, d.Workspace, h, "")
			if err != nil && (d.Workspace != core.TriggerPause || !errors.Is(err, core.ErrInvalidTransition)) {
				return err
			}
		}
		h, err := s.header()
		if err != nil {
			return err
		}
		specs, err := s.effectSpecs(h, n.ID, n.IssueRef, d.Effects)
		if err != nil {
			return err
		}
		runJSON, _ := json.Marshal(d.Next.Run) // plain data, cannot fail
		flow, _ := json.Marshal(contracts.NodeFlow{Step: d.Next.Run.Step, Run: runJSON})
		if _, err := t.Append(store.Event{Header: h, Kind: contracts.EventNodeFlow, NodeID: n.ID, Payload: flow}, specs...); err != nil {
			return err
		}
		if settle != nil {
			return settle(t, h.TS)
		}
		return nil
	})
}

// effectSpecs are the outbox rows of effects of a node ("" for the workspace).
func (s *Supervisor) effectSpecs(h store.Header, node, issue string, effects []core.Effect) ([]store.EffectSpec, error) {
	specs := make([]store.EffectSpec, len(effects))
	for i, e := range effects {
		id, err := s.d.IDs.New(ids.Effect, h.TS)
		if err != nil {
			return nil, err
		}
		body, _ := json.Marshal(effectPayload{Node: node, Issue: issue, Do: e}) // plain data, cannot fail
		specs[i] = store.EffectSpec{ID: id, Kind: string(e.Kind), Key: e.Key, Payload: body}
	}
	return specs, nil
}

// proposal is the proposal.created of a decision that blocks the node for a
// proposal: the changes of the session wait for a human (ADR 0020).
func (s *Supervisor) proposal(d core.Decision, in core.Input) (contracts.ProposalCreated, bool, error) {
	done, ok := in.(core.SessionDone)
	if !ok || len(done.Proposal) == 0 || !slices.ContainsFunc(d.Moves, func(m core.Move) bool { return m.Event.Reason == core.BlockedProposal }) {
		return contracts.ProposalCreated{}, false, nil
	}
	id, err := s.d.IDs.New(ids.Proposal, s.d.Clock.Now())
	if err != nil {
		return contracts.ProposalCreated{}, false, err
	}
	payload, _ := json.Marshal(core.ChangeProposal{Changes: done.Proposal}) // plain data
	return contracts.ProposalCreated{ProposalID: id, Kind: contracts.ProposalChange, State: contracts.ProposalPending, Blocking: true, Payload: payload}, true, nil
}

// proposalEffect is the comment on the issue that announces a new proposal;
// its key makes a repeat post it once.
func proposalEffect(p contracts.ProposalCreated) core.Effect {
	return core.Effect{Kind: core.EffectComment, Key: "proposal-" + p.ProposalID, Body: core.ProposalComment(p)}
}

// createdBody is the payload of the proposal.created event.
func createdBody(p contracts.ProposalCreated) json.RawMessage {
	body, _ := json.Marshal(p) // plain data
	return body
}

// node reads the current row of a node.
func (s *Supervisor) node(ctx context.Context, id string) (store.NodeRow, error) {
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil {
		return store.NodeRow{}, err
	}
	return snap.Node(id)
}

// effectRuns is how many runs an effect gets (docs/contracts/data-model.md).
const effectRuns = 8

// sessionRuns is how many runs a session effect gets for a retryable cause:
// the first and at most 2 new sessions in the same attempt (ADR 0024, item 7).
const sessionRuns = 3

// backoff is the wait after the n-th failed run: 1 s doubling, at most 5 min,
// without jitter.
func backoff(n int) time.Duration {
	d := time.Second << min(n-1, 9)
	return min(d, 5*time.Minute)
}

// sessionBackoff is the wait after the n-th failed run of a session: the
// quota of the model is shared by the sessions, so a rate limit waits minutes
// (60 s doubling, at most 10 min), the other causes as any effect (ADR 0028).
func sessionBackoff(c ports.Cause, n int) time.Duration {
	if c != ports.CauseRateLimit {
		return backoff(n)
	}
	return min(time.Minute<<min(n-1, 9), 10*time.Minute)
}

// execute runs one effect of the outbox.
func (s *Supervisor) execute(ctx context.Context, f store.Effect) error {
	n, err := s.d.DB.BeginEffect(ctx, f.ID)
	if err != nil {
		return err
	}
	var p effectPayload
	if err := json.Unmarshal(f.Payload, &p); err != nil {
		return s.settle(ctx, f, n, fmt.Errorf("bad payload: %w: %w", err, ports.ErrPermanent))
	}
	log := s.d.Log.With("workspace", s.cfg.Workspace, "node", p.Node, "effect", f.ID, "kind", f.Kind, "run", n)
	switch core.EffectKind(f.Kind) {
	case core.EffectLabel:
		err = s.d.Tracker.SetStateLabel(ctx, p.Issue, p.Do.Label)
	case core.EffectComment:
		_, err = s.d.Tracker.Comment(ctx, p.Issue, p.Do.Body, f.IdemKey)
	case core.EffectNotify:
		title := p.Do.Title
		if p.Issue != "" {
			title += " · #" + p.Issue
		}
		err = s.d.Notifier.Notify(ctx, ports.Notification{Title: title, Body: p.Do.Body, Priority: p.Do.Priority, Group: s.cfg.Workspace})
	case core.EffectSession:
		err = s.session(ctx, f, n, p)
		if err == nil {
			return nil // the session stored its own outcome
		}
		if st := new(stopped); errors.As(err, &st) {
			log.Info("session cancelled", "workspace_state", st.state)
			return s.stoppedSession(ctx, f, st.state)
		}
	case core.EffectTriage:
		err = s.triageSession(ctx, f, n, p)
		if err == nil {
			return nil // the session stored its own outcome
		}
		if st := new(stopped); errors.As(err, &st) {
			log.Info("triage session cancelled", "workspace_state", st.state)
			return s.stoppedSession(ctx, f, st.state)
		}
	case core.EffectGates:
		err = s.gates(ctx, f, p)
		if err == nil {
			return nil
		}
	case core.EffectRebase:
		err = s.rebase(ctx, f, p)
		if err == nil {
			return nil
		}
	case core.EffectMerge:
		err = s.merge(ctx, f, p)
		if err == nil {
			return nil
		}
	case core.EffectOpenPR:
		err = s.openPR(ctx, f)
		if err == nil {
			return nil
		}
	case core.EffectCleanupNode:
		err = s.cleanupNode(ctx, p)
	case core.EffectEnsureMilestone:
		err = s.ensureMilestone(ctx)
	case core.EffectCloseMilestone:
		err = s.closeMilestone(ctx)
	case core.EffectTagMilestone:
		err = s.tagMilestone(ctx, f, p)
		if err == nil {
			return nil // completed with the event of the tag
		}
	case core.EffectCleanupWorkspace:
		err = s.cleanupWorkspace(ctx, f)
		if err == nil {
			return nil // completed with the notification it queued
		}
	case core.EffectCommitPlan:
		err = s.commitPlan(ctx, p)
	case core.EffectSetDependencies:
		err = s.setDependencies(ctx, p)
	default:
		err = fmt.Errorf("unknown effect kind %q: %w", f.Kind, ports.ErrPermanent)
	}
	if err != nil {
		log.Warn("effect failed", "err", err)
	}
	return s.settle(ctx, f, n, err)
}

// settle records how the n-th run of an effect ended: done, retried after the
// backoff, or failed (a permanent error, or the last run) with effect.failed
// in the journal and a notification.
func (s *Supervisor) settle(ctx context.Context, f store.Effect, n int, err error) error {
	now := s.d.Clock.Now()
	switch {
	case err == nil:
		return s.d.DB.Tx(ctx, func(t *store.Tx) error { return completed(f)(t, now) })
	case ctx.Err() != nil:
		return ctx.Err() // stopping: the effect stays pending
	case !ports.IsPermanent(err) && n < effectRuns:
		return s.d.DB.Tx(ctx, func(t *store.Tx) error { return retried(f, backoff(n), err.Error())(t, now) })
	}
	var p effectPayload
	_ = json.Unmarshal(f.Payload, &p) // best effort: the node of the event
	h, herr := s.header()
	if herr != nil {
		return herr
	}
	body, _ := json.Marshal(contracts.EffectFailed{EffectID: f.ID, Kind: f.Kind, Attempts: n, LastError: err.Error()})
	if err := s.d.DB.Tx(ctx, func(t *store.Tx) error {
		if _, err := t.Append(store.Event{Header: h, Kind: contracts.EventEffectFailed, NodeID: p.Node, Payload: body}); err != nil {
			return err
		}
		return t.FailEffect(f.ID, err.Error())
	}); err != nil {
		return err
	}
	if nerr := s.d.Notifier.Notify(ctx, ports.Notification{
		Title: "Kluzo effect failed: " + f.Kind, Body: err.Error() + " (after " + strconv.Itoa(n) + " runs); once the cause is fixed: kluzo effect retry " + f.ID,
		Priority: ports.PriorityHigh, Group: s.cfg.Workspace,
	}); nerr != nil {
		s.d.Log.Warn("notify failed", "err", nerr)
	}
	return nil
}
