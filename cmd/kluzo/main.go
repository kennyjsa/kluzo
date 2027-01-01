// Command kluzo orchestrates a whole milestone with coding agents.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/kennyjsa/kluzo/internal/app"
	"github.com/kennyjsa/kluzo/internal/contracts"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// Exit codes follow docs/product/features/F29-cli.md.
const (
	exitOK            = 0
	exitUsage         = 1
	exitInvalidConfig = 2
	exitIntegration   = 3
)

// exitError carries the exit code of a command that failed.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit %d", e.code) }

// run executes the CLI and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	root := newRoot(stdout, stderr)
	root.SetArgs(args)
	err := root.Execute()
	var ee exitError
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &ee):
		return ee.code
	}
	printf(stderr, "kluzo: %v\n", err)
	return code(err)
}

// code is the exit code of an error of a use case: invalid configuration or
// plan, a doctor that is not green or a failed integration, or a usage error
// (no such workspace, a move the workspace refuses).
func code(err error) int {
	switch {
	case errors.Is(err, app.ErrInvalid):
		return exitInvalidConfig
	case errors.Is(err, app.ErrDoctor):
		return exitIntegration
	case errors.Is(err, app.ErrNoWorkspace), errors.Is(err, app.ErrWorkspaceExists), errors.Is(err, app.ErrRefused), errors.Is(err, app.ErrNoAttempts), errors.Is(err, app.ErrNotOperator),
		errors.Is(err, app.ErrRetryUsage), isUsage(err):
		return exitUsage
	}
	return exitIntegration
}

// moveWorkspace pauses or resumes a milestone and prints its new state.
func moveWorkspace(ctx context.Context, w io.Writer, h app.Host, in app.MoveWorkspaceInput) error {
	state, err := app.MoveWorkspace{Host: h}.Execute(ctx, in)
	if err != nil {
		return err
	}
	printf(w, "workspace %s: %s\n", in.Milestone, state)
	return nil
}

// byFlag adds --by to a command of a human decision: who decides, a login of
// tracker.operators (plan.md).
func byFlag(c *cobra.Command) *string {
	return c.Flags().String("by", "", "who decides: a login of tracker.operators (default: the only operator)")
}

// usageError is a mistake on the command line.
type usageError struct{ error }

func isUsage(err error) bool { return errors.As(err, new(usageError)) }

// newRoot builds the command tree. Each command parses its flags, calls one
// use case of internal/app and formats the result: no business logic here.
func newRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "kluzo",
		Short:         "Kluzo runs a whole milestone with coding agents",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		RunE:          group(stderr),
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetVersionTemplate("kluzo {{.Version}}\n")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	dir := root.PersistentFlags().String("dir", app.DefaultConfigDir, "configuration directory")
	host := func() app.Host {
		return app.Host{Log: slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))}
	}
	args := func(n int) cobra.PositionalArgs {
		return func(cmd *cobra.Command, a []string) error {
			if len(a) != n {
				return usageError{fmt.Errorf("%s takes %d argument(s), got %d", cmd.Name(), n, len(a))}
			}
			return nil
		}
	}

	root.AddCommand(&cobra.Command{
		Use: "version", Short: "print the kluzo version", Args: args(0),
		Run: func(*cobra.Command, []string) { printf(stdout, "kluzo %s\n", version) },
	})

	initCmd := &cobra.Command{
		Use: "init", Short: "create the default .kluzo/ configuration", Args: args(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			tracker, _ := cmd.Flags().GetString("tracker")
			out, err := app.InitConfig{}.Execute(cmd.Context(), app.InitConfigInput{Dir: *dir, Tracker: tracker})
			if err != nil {
				return usageError{err}
			}
			for _, f := range out.Files {
				printf(stdout, "created %s/%s\n", *dir, f)
			}
			printf(stdout, "\nEdit the items marked TODO, then run `kluzo roles check`.\n")
			return nil
		},
	}
	initCmd.Flags().String("tracker", "github", "the tracker of the project: github or gitlab")
	root.AddCommand(initCmd)

	roles := &cobra.Command{Use: "roles", Short: "work with the roles", Args: cobra.ArbitraryArgs, RunE: group(stderr)}
	roles.AddCommand(&cobra.Command{
		Use: "check", Short: "validate the roles against the protocol of this binary", Args: args(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			out, err := app.CheckRoles{}.Execute(cmd.Context(), app.CheckRolesInput{Dir: *dir})
			if err != nil {
				return usageError{err}
			}
			if len(out.Problems) > 0 {
				for _, p := range out.Problems {
					printf(stderr, "%s\n", p)
				}
				printf(stderr, "\n%d problem(s) found\n", len(out.Problems))
				return exitError{exitInvalidConfig}
			}
			printf(stdout, "%d roles valid\n", len(out.Roles))
			return nil
		},
	})
	root.AddCommand(roles)

	doctorCmd := &cobra.Command{
		Use: "doctor", Short: "check the CLIs, the token, the configuration and the credentials of the host", Args: args(0),
	}
	strict := doctorCmd.Flags().Bool("strict", false, "treat credentials present but unused by the configured authentication as errors")
	doctorCmd.RunE = func(cmd *cobra.Command, _ []string) error {
		out, err := app.Doctor{Host: host()}.Execute(cmd.Context(), app.DoctorInput{Dir: *dir})
		if err != nil {
			return err
		}
		return report(stdout, stderr, out, *strict)
	}
	root.AddCommand(doctorCmd)

	planCmd := &cobra.Command{
		Use: "plan <milestone>", Short: "create the workspace of a milestone from .kluzo/plans/<milestone>.yaml", Args: args(1),
	}
	ref := planCmd.Flags().String("ref", "", "the number of the milestone in the tracker, when more than one has its title")
	planRef := planCmd.Flags().String("plan-ref", "", "a branch or a full commit id of the repository of the tracker to read the plan file from, instead of the checkout")
	planCmd.RunE = func(cmd *cobra.Command, a []string) error {
		out, err := app.PlanWorkspace{Host: host()}.Execute(cmd.Context(), app.PlanWorkspaceInput{ConfigDir: *dir, Milestone: a[0], Ref: *ref, PlanRef: *planRef})
		if err != nil {
			return err
		}
		printPlan(stdout, stderr, out)
		return nil
	}
	root.AddCommand(planCmd)

	approveCmd := &cobra.Command{
		Use: "approve <milestone>", Short: "approve the plan: it is committed on the milestone branch", Args: args(1),
	}
	by := byFlag(approveCmd)
	approveCmd.RunE = func(cmd *cobra.Command, a []string) error {
		if err := (app.ApprovePlan{Host: host()}).Execute(cmd.Context(), app.ApprovePlanInput{ConfigDir: *dir, Milestone: a[0], By: *by}); err != nil {
			return err
		}
		printf(stdout, "plan of %s approved; run `kluzo run %s`.\n", a[0], a[0])
		return nil
	}
	root.AddCommand(approveCmd)

	rootEnv := env{stdout: stdout, stderr: stderr, dir: dir, host: host, args: args}
	addRunCommands(root, rootEnv)
	addDecisionCommands(root, rootEnv)

	root.SetContext(context.Background())
	return root
}

// printClean prints what kluzo clean found, and whether it removed it.
func printClean(w io.Writer, out app.CleanOutput) {
	verb := "would remove"
	if out.Removed {
		verb = "removed"
	}
	for _, group := range []struct {
		what  string
		items []string
	}{
		{"checkout", out.Checkouts}, {"leftover", out.Leftovers}, {"compose project", out.Projects}, {"image", out.Images},
	} {
		for _, i := range group.items {
			printf(w, "%s %s %s\n", verb, group.what, i)
		}
	}
	if out.Dangling {
		printf(w, "%s the dangling images\n", verb)
	}
	for _, u := range out.Unsure {
		printf(w, "left alone (its journal cannot be read): %s\n", u)
	}
	if out.Docker != "" {
		printf(w, "docker not checked: %s\n", out.Docker)
	}
	printf(w, "the workspaces and caches of the project took %s\n", app.HumanSize(out.Disk))
	n := len(out.Checkouts) + len(out.Leftovers) + len(out.Projects) + len(out.Images)
	switch {
	case n == 0:
		printf(w, "nothing to clean\n")
	case !out.Removed:
		printf(w, "\n%d item(s); run `kluzo clean --yes` to remove them\n", n)
	}
}

// group is the run of a command that only groups others: without a
// subcommand it prints its usage, and an unknown one is a usage error.
func group(stderr io.Writer) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, a []string) error {
		if len(a) > 0 {
			return usageError{fmt.Errorf("unknown command %q (see %s --help)", a[0], cmd.CommandPath())}
		}
		cmd.SetOut(stderr)
		_ = cmd.Usage()
		return exitError{exitUsage}
	}
}

// report prints what the doctor found and returns its exit code: 2 for an
// invalid configuration, 3 for integrations or credentials of the host.
func report(stdout, stderr io.Writer, out app.DoctorOutput, strict bool) error {
	if len(out.Invalid) > 0 {
		for _, p := range out.Invalid {
			printf(stderr, "%s\n", p)
		}
		return exitError{exitInvalidConfig}
	}
	for _, p := range out.Passed {
		printf(stdout, "ok: %s\n", p)
	}
	for _, w := range out.Warnings {
		printf(stdout, "warning: %s\n", w)
	}
	for _, u := range out.Unused {
		if strict {
			printf(stderr, "problem: %s\n", u)
		} else {
			printf(stdout, "warning: %s\n", u)
		}
	}
	for _, p := range out.Problems {
		printf(stderr, "problem: %s\n", p)
	}
	for _, r := range out.Refused {
		printf(stderr, "refused: %s\n", r)
	}
	if len(out.Refused) > 0 {
		printf(stderr, "\nKluzo will not start sessions while credentials of the host are visible to them (ADR 0020).\nRun Kluzo as a dedicated user, in a container or a VM, or set security.allow_host_credentials: true.\n")
	}
	if !out.OK() || (strict && len(out.Unused) > 0) {
		return exitError{exitIntegration}
	}
	return nil
}

// followPrinter prints each status of status --follow: one compact JSON object
// per line (JSON Lines) with --json, the text for a person otherwise.
func followPrinter(w io.Writer, asJSON bool) func(app.StatusOutput) error {
	enc := json.NewEncoder(w)
	return func(s app.StatusOutput) error {
		if asJSON {
			return enc.Encode(s)
		}
		printStatus(w, s)
		return nil
	}
}

// printPlan reports the workspace created; the warnings about the areas go to
// stderr, one per issue, and do not change the exit code.
func printPlan(stdout, stderr io.Writer, out app.PlanWorkspaceOutput) {
	for _, w := range out.Warnings {
		printf(stderr, "warning: %s\n", w)
	}
	printf(stdout, "workspace of %s created with %d node(s) in %s\nReview the plan, then run `kluzo approve %s`.\n", out.Milestone, out.Nodes, out.Dir, out.Milestone)
}

// printWorkspaces prints the workspaces of the project, one per line.
func printWorkspaces(w io.Writer, items []app.WorkspaceItem) {
	if len(items) == 0 {
		printf(w, "no workspaces\n")
	}
	for _, it := range items {
		cost := fmt.Sprintf("US$ %.2f", it.CostUSD)
		if it.BudgetUSD > 0 {
			cost += fmt.Sprintf(" of US$ %.2f", it.BudgetUSD)
		}
		states := make([]string, 0, len(it.Nodes))
		for s, n := range it.Nodes {
			states = append(states, fmt.Sprintf("%s %d", s, n))
		}
		slices.Sort(states)
		printf(w, "%s  %-10s %s  nodes: %s\n", it.Milestone, it.State, cost, strings.Join(states, ", "))
	}
}

// printProposal prints a proposal in full for a person.
func printProposal(w io.Writer, p app.ShownProposal) {
	printf(w, "proposal %s: %s\nmilestone %s, node #%s %s\n", p.ID, p.State, p.Milestone, p.Issue, p.Title)
	if p.DecidedBy != "" {
		printf(w, "decided by %s at %s\n", p.DecidedBy, p.DecidedAt)
	}
	if p.WorktreeCleaned {
		printf(w, "the worktree of the node was cleaned: no lines to show\n")
	}
	for _, c := range p.Changes {
		printf(w, "\nrule: %s\nat: %s\nreason: %s\n", c.Rule, c.At, c.Reason)
		for _, l := range c.Snippet {
			printf(w, "  %s\n", l)
		}
	}
}

// printStatus prints the status for a person.
func printStatus(w io.Writer, s app.StatusOutput) {
	printf(w, "milestone %s (%s): %s", s.Milestone, s.Workspace, s.State)
	if s.PauseReason != "" {
		printf(w, " (%s)", s.PauseReason)
	}
	printf(w, "\n")
	printf(w, "branch %s: %s\n", s.Branch, s.BranchOK)
	if s.PlanSource != "" {
		printf(w, "plan: %s\n", s.PlanSource)
	}
	if s.PR != "" {
		printf(w, "PR: %s\n", s.PR)
	}
	printf(w, "cost US$ %.2f", s.CostUSD)
	if s.BudgetUSD > 0 {
		printf(w, " of US$ %.2f", s.BudgetUSD)
	}
	printf(w, "\ndisk: workspace %s, caches %s", app.HumanSize(s.Disk.Workspace), app.HumanSize(s.Disk.Caches))
	if s.Disk.Docker == "" {
		printf(w, ", images %s, docker build cache %s", app.HumanSize(s.Disk.Images), app.HumanSize(s.Disk.BuildCache))
	} else {
		printf(w, " (docker: %s)", s.Disk.Docker)
	}
	printf(w, "\n\n")
	for _, n := range s.Nodes {
		state := n.State
		if n.Blocked != "" {
			state += " (" + n.Blocked + ")"
		}
		printf(w, "#%-5s %-14s attempt %d round %d  US$ %.2f  %s\n", n.Issue, state, n.Attempt, n.Round, n.CostUSD, n.Title)
		if len(n.AreaDeviation) > 0 {
			printf(w, "       areas: %s; deviation: %s\n", strings.Join(n.Areas, ", "), strings.Join(n.AreaDeviation, ", "))
		}
		if n.Detail != "" {
			printf(w, "       %s\n", n.Detail)
		}
	}
	if len(s.Proposals) > 0 {
		printf(w, "\npending proposals (`kluzo proposal show <id>`):\n")
	}
	for _, p := range s.Proposals {
		printf(w, "%s  %-9s from #%s%s\n", p.ID, p.Kind, p.Issue, map[bool]string{true: " (blocking)", false: ""}[p.Blocking])
	}
	if len(s.Failed) > 0 {
		printf(w, "\nfailed effects (fix the cause, then `kluzo effect retry <id>`):\n")
	}
	for _, f := range s.Failed {
		printf(w, "%s  %-18s %s\n", f.ID, f.Kind, f.LastError)
	}
}

// printEval prints the arms prepared, or the A/B per node and in total.
func printEval(w io.Writer, o app.EvalOutput) {
	for _, a := range o.Prepared {
		printf(w, "%-8s %s  code_map.adapter: %s  milestone: %s\n", a.Arm, a.Dir, a.Adapter, a.Milestone)
	}
	if o.Comparison == nil {
		return
	}
	printf(w, "%-34s %-8s %9s %6s %12s %6s %8s %s\n", "node", "arm", "cost US$", "turns", "cache read", "tools", "time", "review")
	row := func(name, arm string, m app.EvalMetrics, passed string) {
		printf(w, "%-34s %-8s %9.2f %6d %12d %6d %8s %s\n", name, arm, m.CostUSD, m.Turns, m.CacheReadTokens, m.ToolCalls, time.Duration(m.Seconds)*time.Second, passed)
	}
	for _, n := range o.Comparison.Nodes {
		name := fmt.Sprintf("#%s %s", n.Issue, n.Title)
		if len(name) > 34 {
			name = name[:31] + "..."
		}
		for _, arm := range []struct {
			name string
			m    *app.EvalMetrics
		}{{app.ArmBaseline, n.Baseline}, {app.ArmIndexed, n.Indexed}} {
			if arm.m == nil {
				printf(w, "%-34s %-8s n/d\n", name, arm.name)
			} else {
				row(name, arm.name, *arm.m, map[bool]string{true: "passed", false: "not passed"}[arm.m.Passed])
			}
			name = ""
		}
	}
	for _, t := range []struct {
		arm string
		app.EvalTotal
	}{{app.ArmBaseline, o.Comparison.BaselineTotal}, {app.ArmIndexed, o.Comparison.IndexedTotal}} {
		row("total", t.arm, t.EvalMetrics, fmt.Sprintf("%d of %d passed", t.PassedNodes, t.Nodes))
	}
}

// printReport prints the report for a person.
func printReport(w io.Writer, r app.ReportOutput) {
	if r.MigratedFrom != 0 {
		printf(w, "note: the journal was read from a copy migrated from schema version %d to %d\n", r.MigratedFrom, r.MigratedTo)
	}
	printf(w, "milestone %s (%s): %s\n", r.Milestone, r.Workspace, r.State)
	printf(w, "from %s to %s (%s)\n", r.StartedAt, r.EndedAt, time.Duration(r.DurationSeconds)*time.Second)
	printf(w, "cost US$ %.2f", r.CostUSD)
	if r.BudgetUSD > 0 {
		printf(w, " of US$ %.2f", r.BudgetUSD)
	}
	for _, b := range r.BudgetRaises {
		printf(w, "\nbudget raised by %s at %s: US$ %.2f -> US$ %.2f", b.By, b.At, b.FromUSD, b.USD)
	}
	if len(r.BudgetRaises) > 0 {
		printf(w, "\noriginal budget US$ %.2f", r.OriginalBudgetUSD)
	}
	printf(w, "\nnodes:")
	for _, c := range r.NodesByState {
		printf(w, " %s %d", c.State, c.Nodes)
	}
	printf(w, "\n")
	for _, n := range r.Nodes {
		printf(w, "\n#%s %s: %s, %d attempt(s), %d review round(s)\n", n.Issue, n.Title, n.State, n.Attempts, n.Rounds)
		printf(w, "  cost %s, rework US$ %.2f\n", usageText(n.Cost), n.ReworkCostUSD)
		if r.Cost.NodeTargetUSD != nil {
			printf(w, "  node cost %s\n", targetText(n.Cost.CostUSD, *r.Cost.NodeTargetUSD))
		}
		for _, t := range n.Time {
			state := t.State
			if t.Reason != "" {
				state += " (" + t.Reason + ")"
			}
			printf(w, "  %-22s %s\n", state, time.Duration(t.Seconds)*time.Second)
		}
		for _, v := range n.Returns {
			printf(w, "  %s %s -> %s: %s", v.At, v.From, v.To, v.Kind)
			for _, x := range [][]string{v.Findings, v.Gates} {
				if len(x) > 0 {
					printf(w, " %s", strings.Join(x, ","))
				}
			}
			for _, x := range []string{v.Cause, v.Reason, v.Detail} {
				if x != "" {
					printf(w, " | %s", x)
				}
			}
			if v.Kind != app.ReturnPause {
				printf(w, " | signature %s", signatureText(v.Signature))
			}
			printf(w, "\n")
		}
		for _, v := range n.QueueWarnings {
			printf(w, "  %s waited %d min for the areas %s, held by #%s\n", v.At, v.WaitedMS/60000, strings.Join(v.Areas, ", "), strings.Join(v.Held, ", #"))
		}
		for _, v := range n.Triage {
			printf(w, "  %s triage: %s -> %s (%s", v.At, v.Cause, v.Action, ruleText(v.Rule))
			if v.Count > 0 {
				printf(w, ", use %d", v.Count)
			}
			printf(w, ")\n")
		}
	}
	printCost(w, r.Cost)
	printRouting(w, r)
	printFailures(w, r.Failures)
	if len(r.Decisions) > 0 {
		printf(w, "\ndecisions:\n")
	}
	for _, d := range r.Decisions {
		printf(w, "  #%s %s: %s | %s\n", d.Issue, d.Role, d.Title, d.Rationale)
	}
	if len(r.Syncs) > 0 {
		printf(w, "\nmain synced into the milestone:\n")
	}
	for _, s := range r.Syncs {
		printf(w, "  %s\n", s.Line())
	}
	if r.Tag != nil {
		printf(w, "\ntag %s on %s\n", r.Tag.Tag, r.Tag.SHA)
	}
	if len(r.DeletedBranches) > 0 {
		printf(w, "\nbranches deleted from the remote: %s\n", strings.Join(r.DeletedBranches, ", "))
	}
	if len(r.Gates) > 0 {
		printf(w, "\ngates:\n")
	}
	for _, g := range r.Gates {
		printf(w, "  %-20s %d run(s), %d passed, %d failure(s), %d finding(s), %.1fs on average\n", g.Gate, g.Runs, g.Passed, g.Failures, g.Findings, g.AvgSeconds)
	}
}

// printRouting prints how the suggestions of the router compare with what the
// nodes did, and what the router cost against what it would have saved.
func printRouting(w io.Writer, r app.ReportOutput) {
	t := r.Routing
	if t == nil {
		return
	}
	printf(w, "\nrouting: %d node(s) routed, %d suggestion(s), %d failure(s)\n", t.Nodes, t.Suggestions, t.Failures)
	for _, n := range r.Nodes {
		v := n.Route
		if v == nil {
			continue
		}
		if v.Suggestion == nil {
			printf(w, "  #%s no suggestion: %s\n", n.Issue, v.Error)
			continue
		}
		s := v.Suggestion
		printf(w, "  #%s suggested %s/%s + %s/%s (confidence %.2f), plan %s/%s + %s/%s; ", n.Issue,
			s.Implementer.Harness, s.Implementer.Model, s.Reviewer.Harness, s.Reviewer.Model, s.Confidence,
			v.Planned.Implementer.Harness, v.Planned.Implementer.Model, v.Planned.Reviewer.Harness, v.Planned.Reviewer.Model)
		printf(w, "first pass %t, %d round(s), %d attempt(s), cost US$ %.2f, router US$ %.2f", v.FirstPass, v.Rounds, v.Attempts, v.CostUSD, v.RouterCostUSD)
		if v.SavingsUSD != nil {
			printf(w, ", estimated savings US$ %.2f", *v.SavingsUSD)
		}
		printf(w, "\n")
	}
	printf(w, "  router cost US$ %.2f, estimated savings US$ %.2f if followed, net US$ %.2f\n", t.RouterCostUSD, t.SavingsUSD, t.NetSavingsUSD)
}

// ruleText names the rule of a triage decision; no rule matched when empty.
func ruleText(rule string) string {
	if rule == "" {
		return "no rule matched"
	}
	return "rule " + rule
}

// signatureText is a failure signature in one token; n/d when the journal
// has none.
func signatureText(s *contracts.FailureSignature) string {
	if s == nil {
		return "n/d"
	}
	return strings.Join(slices.DeleteFunc([]string{s.Cause, s.Stage, s.Gate, s.Hash}, func(x string) bool { return x == "" }), "/")
}

// printFailures prints the failures by signature part of the report.
func printFailures(w io.Writer, list []app.ReportFailure) {
	if len(list) == 0 {
		return
	}
	printf(w, "\nfailures by signature:\n")
	for _, f := range list {
		printf(w, "  %-40s %dx, nodes #%s, first %s, last %s\n", signatureText(&f.Signature), f.Count, strings.Join(f.Nodes, ", #"), f.First, f.Last)
	}
}

// printCost prints the cost and context part of the report.
func printCost(w io.Writer, c app.ReportCost) {
	for _, g := range []struct {
		title string
		list  []app.ReportUsage
	}{{"role", c.ByRole}, {"model", c.ByModel}} {
		if len(g.list) > 0 {
			printf(w, "\ncost by %s:\n", g.title)
		}
		for _, u := range g.list {
			printf(w, "  %-22s %s", u.Key, usageText(u))
			if p := u.Prompt; p != nil {
				printf(w, ", prompt avg %.0f max %d bytes", p.Avg, p.Max)
			} else if g.title == "role" {
				printf(w, ", prompt n/d")
			}
			printf(w, "\n")
		}
	}
	if len(c.ByHarness) > 0 {
		printf(w, "\nby harness:\n")
	}
	for _, h := range c.ByHarness {
		printf(w, "  %-22s %d sessions (%d finished, %d failed), turns %d, US$ %.2f\n", h.Key, h.Sessions, h.Finished, h.Failed, h.Turns, h.CostUSD)
	}
	if len(c.TopSessions) > 0 {
		printf(w, "\nmost expensive sessions:\n")
	}
	for _, s := range c.TopSessions {
		printf(w, "  %s #%s %s %s a%d r%d: US$ %.2f, tokens %s, turns %s, cache %s\n", s.ID, s.Issue, s.Role, s.Model, s.Attempt, s.Round,
			s.CostUSD, tokensText(s.Tokens), turnsText(s.Turns), ndPercent(s.CacheRate))
		printf(w, "    avg per turn %s, context first %s last %s, read/search turns %s vs edit/command turns %s, top tools %s\n",
			ndUSD(s.AvgTurnCostUSD), ndCount(s.FirstContext), ndCount(s.LastContext), ndCount(s.ReadTurns), ndCount(s.EditTurns), toolsText(s.TopTools))
	}
}

// ndUSD formats an amount that may be missing.
func ndUSD(v *float64) string {
	if v == nil {
		return "n/d"
	}
	return fmt.Sprintf("US$ %.3f", *v)
}

// ndCount formats a count that may be missing.
func ndCount[T int | int64](v *T) string {
	if v == nil {
		return "n/d"
	}
	return fmt.Sprint(*v)
}

// toolsText lists the tools by response bytes; n/d when the journal has no turns.
func toolsText(list []app.ReportToolBytes) string {
	if len(list) == 0 {
		return "n/d"
	}
	parts := make([]string, len(list))
	for i, t := range list {
		parts[i] = fmt.Sprintf("%s %d bytes in %d call(s)", t.Tool, t.Bytes, t.Calls)
	}
	return strings.Join(parts, ", ")
}

// targetText is the cost of a node against the target of the plan.
func targetText(cost, target float64) string {
	return fmt.Sprintf("US$ %.2f of the target US$ %.2f (%+.0f%%)", cost, target, (cost/target-1)*100)
}

// usageText is the cost and tokens of a sum, with n/d where the journal has none.
func usageText(u app.ReportUsage) string {
	return fmt.Sprintf("US$ %.2f, tokens %s, cache %s", u.CostUSD, tokensText(u.Tokens), ndPercent(u.CacheRate))
}

func turnsText(n *int64) string {
	if n == nil {
		return "n/d"
	}
	return fmt.Sprint(*n)
}

func tokensText(t *app.ReportTokens) string {
	if t == nil {
		return "n/d"
	}
	return fmt.Sprintf("in %d out %d cache-read %d cache-write %d", t.Input, t.Output, t.CacheRead, t.CacheCreation)
}

// ndPercent formats a rate that may be missing.
func ndPercent(v *float64) string {
	if v == nil {
		return "n/d"
	}
	return fmt.Sprintf("%.0f%%", *v*100)
}

// printf writes to a terminal stream. A failed write to stdout/stderr cannot
// be reported anywhere useful, so the error is deliberately discarded.
func printf(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}

// env is what the command builders share: the writers, the --dir flag, the
// host factory and the positional-argument check.
type env struct {
	stdout, stderr io.Writer
	dir            *string
	host           func() app.Host
	args           func(int) cobra.PositionalArgs
}

// addRunCommands adds the commands that run, show, pause and clean workspaces.
func addRunCommands(root *cobra.Command, e env) {
	stdout, dir, host, args := e.stdout, e.dir, e.host, e.args
	runCmd := &cobra.Command{
		Use: "run <milestone> | --active", Short: "run (or go on running) the milestone until it is over or interrupted; --active runs every workspace not closed", Args: cobra.MaximumNArgs(1),
	}
	active := runCmd.Flags().Bool("active", false, "run every workspace of the project that is not closed, each with its own log; exits when all are closed")
	runCmd.RunE = func(cmd *cobra.Command, a []string) error {
		if *active == (len(a) == 1) {
			return usageError{errors.New("run takes a milestone or --active, not both nor neither")}
		}
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if *active {
			results, err := app.RunActive{Host: host(), Version: version}.Execute(ctx, *dir)
			if err != nil {
				return err
			}
			var errs []error
			for _, r := range results {
				if r.Err != nil {
					errs = append(errs, fmt.Errorf("workspace %s: %w", r.Milestone, r.Err))
					continue
				}
				printf(stdout, "workspace %s: %s\n", r.Milestone, r.State)
			}
			return errors.Join(errs...)
		}
		state, err := app.RunWorkspace{Host: host(), Version: version}.Execute(ctx, app.RunWorkspaceInput{ConfigDir: *dir, Milestone: a[0]})
		if err != nil {
			return err
		}
		printf(stdout, "workspace %s: %s\n", a[0], state)
		return nil
	}
	root.AddCommand(runCmd)

	statusCmd := &cobra.Command{
		Use: "status [milestone]", Short: "state of the milestone and its nodes; without one, the workspaces of the project", Args: cobra.MaximumNArgs(1),
	}
	asJSON := statusCmd.Flags().Bool("json", false, "print JSON, for scripts")
	follow := statusCmd.Flags().Bool("follow", false, "print the status again at each new event, until the workspace is over or Ctrl-C (with --json: one object per line)")
	statusCmd.RunE = func(cmd *cobra.Command, a []string) error {
		if len(a) == 0 {
			if *follow {
				return usageError{errors.New("--follow needs a milestone")}
			}
			items, err := app.ListWorkspaces{Host: host()}.Execute(cmd.Context(), *dir)
			if err != nil {
				return err
			}
			if *asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(items)
			}
			printWorkspaces(stdout, items)
			return nil
		}
		if *follow {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return app.FollowStatus{Host: host()}.Execute(ctx, app.StatusInput{ConfigDir: *dir, Milestone: a[0]}, followPrinter(stdout, *asJSON))
		}
		out, err := app.Status{Host: host()}.Execute(cmd.Context(), app.StatusInput{ConfigDir: *dir, Milestone: a[0]})
		if err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(out)
		}
		printStatus(stdout, out)
		return nil
	}
	root.AddCommand(statusCmd)

	reportCmd := &cobra.Command{
		Use: "report <milestone>", Short: "retrospective of the milestone: timeline, time per state and the cause of each return", Args: args(1),
	}
	reportJSON := reportCmd.Flags().Bool("json", false, "print JSON, for scripts")
	reportCmd.RunE = func(cmd *cobra.Command, a []string) error {
		out, err := app.Report{Host: host()}.Execute(cmd.Context(), app.ReportInput{ConfigDir: *dir, Milestone: a[0]})
		if err != nil {
			return err
		}
		if *reportJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(out)
		}
		printReport(stdout, out)
		return nil
	}
	root.AddCommand(reportCmd)

	evalCmd := &cobra.Command{
		Use: "eval <set>", Short: "A/B of the code map on a set of reference nodes: prepare the two arms, then compare them", Args: args(1),
	}
	evalOut := evalCmd.Flags().String("out", "eval", "directory with one checkout per arm (<out>/baseline and <out>/indexed)")
	evalPrepare := evalCmd.Flags().Bool("prepare", false, "check out the base of the set once per arm, with its code_map.adapter, instead of comparing")
	evalJSON := evalCmd.Flags().Bool("json", false, "print JSON, for scripts")
	evalCmd.RunE = func(cmd *cobra.Command, a []string) error {
		out, err := app.Eval{Host: host()}.Execute(cmd.Context(), app.EvalInput{ConfigDir: *dir, Set: a[0], Out: *evalOut, Prepare: *evalPrepare})
		if err != nil {
			return err
		}
		if *evalJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(out)
		}
		printEval(stdout, out)
		return nil
	}
	root.AddCommand(evalCmd)

	pause := &cobra.Command{
		Use: "pause <milestone>", Short: "pause the milestone: no new session, gate or integration", Args: args(1),
	}
	pause.RunE = func(cmd *cobra.Command, a []string) error {
		return moveWorkspace(cmd.Context(), stdout, host(), app.MoveWorkspaceInput{ConfigDir: *dir, Milestone: a[0], Move: app.Pause})
	}
	root.AddCommand(pause)
	resume := &cobra.Command{
		Use: "resume <milestone>", Short: "resume a paused milestone (kluzo doctor must be green)", Args: args(1),
		Long: "Resume a paused milestone. A milestone paused for its budget (see kluzo status) resumes only with --budget, a new budget above what it spent; the increase is journaled with who made it.",
	}
	budget := resume.Flags().Float64("budget", 0, "the new budget of the milestone in US$, more than it spent (required after a pause for the budget)")
	resumeBy := byFlag(resume)
	resume.RunE = func(cmd *cobra.Command, a []string) error {
		return moveWorkspace(cmd.Context(), stdout, host(), app.MoveWorkspaceInput{ConfigDir: *dir, Milestone: a[0], Move: app.Resume, BudgetUSD: *budget, By: *resumeBy})
	}
	root.AddCommand(resume)
	cleanCmd := &cobra.Command{
		Use: "clean", Short: "remove what Kluzo left on this machine (lists only, unless --yes)", Args: args(0),
	}
	yes := cleanCmd.Flags().Bool("yes", false, "remove; without it, kluzo clean only lists (--dry-run)")
	dryRun := cleanCmd.Flags().Bool("dry-run", true, "only list what would be removed (the default)")
	images := cleanCmd.Flags().Bool("images", false, "also the images of every compose project of Kluzo whose workspace is not active, and the dangling images of the machine; never those of an active workspace (nor, while a journal of the machine cannot be read, those of unknown workspaces)")
	cleanCmd.RunE = func(cmd *cobra.Command, _ []string) error {
		switch {
		case *yes && cmd.Flags().Changed("dry-run") && *dryRun:
			return usageError{fmt.Errorf("--yes and --dry-run contradict each other")}
		case !*yes && !*dryRun:
			return usageError{fmt.Errorf("--dry-run=false removes nothing by itself: use --yes")}
		}
		out, err := app.Clean{Host: host()}.Execute(cmd.Context(), app.CleanInput{ConfigDir: *dir, Yes: *yes, Images: *images})
		if err != nil {
			return err
		}
		printClean(stdout, out)
		return nil
	}
	root.AddCommand(cleanCmd)
}

// addDecisionCommands adds the commands of the human decisions: proposals,
// questions, nodes and effects.
func addDecisionCommands(root *cobra.Command, e env) {
	stdout, stderr, dir, host, args := e.stdout, e.stderr, e.dir, e.host, e.args
	proposal := &cobra.Command{Use: "proposal", Short: "decide the proposals of the agents (ADR 0020)", Args: cobra.ArbitraryArgs, RunE: group(stderr)}
	proposal.AddCommand(&cobra.Command{
		Use: "list", Short: "list the proposals of the workspaces of the project", Args: args(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			items, err := app.ListProposals{Host: host()}.Execute(cmd.Context(), *dir)
			if err != nil {
				return err
			}
			if len(items) == 0 {
				printf(stdout, "no proposals\n")
			}
			for _, p := range items {
				printf(stdout, "%s  %-9s %-7s #%-5s %s  %s %s  %s\n", p.ID, p.State, p.Kind, p.Issue, p.Milestone, p.Rule, p.At, strings.Join(p.Changes, "; "))
			}
			return nil
		},
	})
	proposal.AddCommand(&cobra.Command{
		Use: "show <id>", Short: "show a proposal: the rule, file and line of each change, with the lines around it", Args: args(1),
		RunE: func(cmd *cobra.Command, a []string) error {
			pr, err := app.ShowProposal{Host: host()}.Execute(cmd.Context(), *dir, a[0])
			if err != nil {
				return err
			}
			printProposal(stdout, pr)
			return nil
		},
	})
	for _, d := range []struct {
		use, short string
		approve    bool
	}{
		{"approve <id>", "approve a proposal: the change is kept, and the check lets it pass", true},
		{"reject <id>", "reject a proposal: the node goes back to the implementer to revert the change", false},
	} {
		c := &cobra.Command{Use: d.use, Short: d.short, Args: args(1)}
		by := byFlag(c)
		c.RunE = func(cmd *cobra.Command, a []string) error {
			in := app.DecideProposalInput{ConfigDir: *dir, ID: a[0], Approve: d.approve, By: *by}
			if err := (app.DecideProposal{Host: host()}).Execute(cmd.Context(), in); err != nil {
				return err
			}
			printf(stdout, "proposal %s %s\n", a[0], map[bool]string{true: "approved", false: "rejected"}[d.approve])
			return nil
		}
		proposal.AddCommand(c)
	}
	root.AddCommand(proposal)

	answer := &cobra.Command{Use: "answer <question_id> <text>", Short: "answer a question of an agent: a blocked node goes on with the answer", Args: args(2)}
	answerBy := byFlag(answer)
	answer.RunE = func(cmd *cobra.Command, a []string) error {
		in := app.AnswerQuestionInput{ConfigDir: *dir, ID: a[0], Answer: a[1], By: *answerBy}
		if err := (app.AnswerQuestion{Host: host()}).Execute(cmd.Context(), in); err != nil {
			return err
		}
		printf(stdout, "question %s answered; kluzo run carries it out\n", a[0])
		return nil
	}
	root.AddCommand(answer)

	node := &cobra.Command{Use: "node", Short: "take a node out of blocked, or cancel it", Args: cobra.ArbitraryArgs, RunE: group(stderr)}
	for _, n := range []struct {
		use, short string
		action     app.NodeAction
	}{
		{"retry <issue>", "start a new attempt of a blocked node, if one is left", app.NodeRetry},
		{"unblock <issue>", "put a blocked node back where it was, after you acted, and run its step again", app.NodeUnblock},
		{"cancel <issue>", "remove the node from the milestone (its branch is pushed to the remote first)", app.NodeCancel},
	} {
		c := &cobra.Command{Use: n.use, Short: n.short, Args: args(1)}
		by := byFlag(c)
		c.RunE = func(cmd *cobra.Command, a []string) error {
			issue := strings.TrimPrefix(a[0], "#")
			in := app.DecideNodeInput{ConfigDir: *dir, Issue: issue, Action: n.action, By: *by}
			out, err := (app.DecideNode{Host: host()}).Execute(cmd.Context(), in)
			if err != nil {
				return err
			}
			if out.Published != "" {
				printf(stdout, "branch %s published, ready for a PR\n", out.Published)
			}
			printf(stdout, "node #%s: %s recorded; kluzo run carries it out\n", issue, n.action)
			return nil
		}
		node.AddCommand(c)
	}
	root.AddCommand(node)

	effect := &cobra.Command{Use: "effect", Short: "act on the effects of the outbox", Args: cobra.ArbitraryArgs, RunE: group(stderr)}
	retry := &cobra.Command{
		Use: "retry <id> | retry --all <milestone>", Short: "return failed effects to pending, once their cause is fixed (kluzo doctor must be green)",
		Args: cobra.ArbitraryArgs,
	}
	all := retry.Flags().Bool("all", false, "every failed effect of the workspace of the milestone")
	retryBy := byFlag(retry)
	retry.RunE = func(cmd *cobra.Command, a []string) error {
		if len(a) != 1 {
			return usageError{app.ErrRetryUsage}
		}
		in := app.RetryEffectsInput{ConfigDir: *dir, All: *all, ID: a[0], By: *retryBy}
		if *all {
			in.ID, in.Milestone = "", a[0]
		}
		out, err := app.RetryEffects{Host: host()}.Execute(cmd.Context(), in)
		if err != nil {
			return err
		}
		for _, f := range out {
			printf(stdout, "%s  %-18s %s  pending again (was: %s)\n", f.ID, f.Kind, f.Milestone, f.LastError)
		}
		printf(stdout, "kluzo run carries it out\n")
		return nil
	}
	effect.AddCommand(retry)
	root.AddCommand(effect)
}
