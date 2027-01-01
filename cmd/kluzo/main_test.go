package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/app"
	"github.com/kennyjsa/kluzo/internal/contracts"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "version", args: []string{"--version"}, wantCode: 0, wantStdout: "kluzo dev"},
		{name: "version subcommand", args: []string{"version"}, wantCode: 0, wantStdout: "kluzo dev"},
		{name: "help", args: []string{"help"}, wantCode: 0, wantStdout: "Usage:"},
		{name: "no args", args: nil, wantCode: 1, wantStderr: "Usage:"},
		{name: "unknown", args: []string{"nope"}, wantCode: 1, wantStderr: `unknown command "nope"`},
		{name: "doctor without configuration", args: []string{"doctor", "--dir", "/does/not/exist"}, wantCode: 2},
		{name: "every command of F29", args: []string{"help"}, wantCode: 0, wantStdout: "approve"},
		{name: "plan without its milestone", args: []string{"plan"}, wantCode: 1, wantStderr: "plan takes 1 argument"},
		{name: "bad flag", args: []string{"status", "--nope", "v1"}, wantCode: 1, wantStderr: "unknown flag"},
		{name: "clean asked to remove and not to", args: []string{"clean", "--yes", "--dry-run"}, wantCode: 1, wantStderr: "contradict"},
		{name: "proposal without a subcommand", args: []string{"proposal"}, wantCode: 1, wantStderr: "Usage:"},
		{name: "proposal approve without its id", args: []string{"proposal", "approve"}, wantCode: 1, wantStderr: "approve takes 1 argument"},
		{name: "answer without its text", args: []string{"answer", "qs_1"}, wantCode: 1, wantStderr: "answer takes 2 argument"},
		{name: "answer with --by", args: []string{"answer", "qs_1", "yes", "--by", "kenny", "--dir", "/does/not/exist"}, wantCode: 2},
		{name: "node without a subcommand", args: []string{"node", "nope"}, wantCode: 1, wantStderr: `unknown command "nope"`},
		{name: "node retry without configuration", args: []string{"node", "retry", "7", "--dir", "/does/not/exist"}, wantCode: 2},
		{name: "every command of 10b", args: []string{"help"}, wantCode: 0, wantStdout: "proposal"},
		{name: "effect retry without an id or --all", args: []string{"effect", "retry"}, wantCode: 1, wantStderr: "or --all with a milestone"},
		{name: "effect retry --all without its milestone", args: []string{"effect", "retry", "--all"}, wantCode: 1, wantStderr: "or --all with a milestone"},
		{name: "effect retry with an id and a milestone", args: []string{"effect", "retry", "ef_1", "v1"}, wantCode: 1, wantStderr: "or --all with a milestone"},
		{name: "effect retry without configuration", args: []string{"effect", "retry", "--all", "v1", "--dir", "/does/not/exist"}, wantCode: 2},
		{name: "effect retry with --by", args: []string{"effect", "retry", "ef_1", "--by", "kenny", "--dir", "/does/not/exist"}, wantCode: 2},
		{name: "proposal reject with --by", args: []string{"proposal", "reject", "pp_1", "--by", "kenny", "--dir", "/does/not/exist"}, wantCode: 2},
		{name: "node cancel with --by", args: []string{"node", "cancel", "7", "--by", "kenny", "--dir", "/does/not/exist"}, wantCode: 2},
		{name: "approve with --by", args: []string{"approve", "v1", "--by", "kenny", "--dir", "/does/not/exist"}, wantCode: 2},
		{name: "every command of 10e", args: []string{"help"}, wantCode: 0, wantStdout: "effect"},
		{name: "status without workspace", args: []string{"status", "v1", "--dir", "testdata/none"}, wantCode: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(tt.args, &out, &errOut)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d", code, tt.wantCode)
			}
			if !strings.Contains(out.String(), tt.wantStdout) {
				t.Errorf("stdout = %q, want it to contain %q", out.String(), tt.wantStdout)
			}
			if !strings.Contains(errOut.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", errOut.String(), tt.wantStderr)
			}
		})
	}
}

// runIn runs the CLI and returns its exit code and output.
func runIn(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestInitAndRolesCheck(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".kluzo")

	code, out, _ := runIn("init", "--dir", dir)
	if code != 0 || !strings.Contains(out, "roles/implementer.md") || !strings.Contains(out, "TODO") {
		t.Fatalf("init: code %d, stdout %q", code, out)
	}
	code, out, errOut := runIn("roles", "check", "--dir", dir)
	if code != 0 || !strings.Contains(out, "11 roles valid") {
		t.Fatalf("roles check on the default config: code %d, stdout %q, stderr %q", code, out, errOut)
	}

	// init refuses to overwrite.
	if code, _, errOut := runIn("init", "--dir", dir); code != 1 || !strings.Contains(errOut, "already exists") {
		t.Errorf("second init: code %d, stderr %q", code, errOut)
	}

	// An invalid role yields exit code 2 and one line per problem with file and line.
	reviewer := filepath.Join(dir, "roles", "reviewer.md")
	data, err := os.ReadFile(reviewer)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(data), "tools: [read]", "tools: [read, grep]", 1)
	if err := os.WriteFile(reviewer, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runIn("roles", "check", "--dir", dir)
	if code != 2 || !strings.Contains(errOut, reviewer+":5: tools[1]") || !strings.Contains(errOut, "1 problem(s) found") {
		t.Errorf("roles check on a broken role: code %d, stderr %q", code, errOut)
	}
}

func TestRolesCheckUsage(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantErr  string
	}{
		{"no subcommand", []string{"roles"}, 1, "Available Commands:\n  check"},
		{"unknown subcommand", []string{"roles", "list"}, 1, `unknown command "list"`},
		{"bad flag", []string{"roles", "check", "--nope"}, 1, "unknown flag: --nope"},
		{"missing config", []string{"roles", "check", "--dir", filepath.Join(t.TempDir(), "absent")}, 2, "kluzo init"},
		{"init bad flag", []string{"init", "--nope"}, 1, "unknown flag: --nope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, _, errOut := runIn(tt.args...)
			if code != tt.wantCode || !strings.Contains(errOut, tt.wantErr) {
				t.Errorf("code %d, stderr %q; want code %d containing %q", code, errOut, tt.wantCode, tt.wantErr)
			}
		})
	}
}

// The status for a person shows why a node stopped, under its line.
func TestPrintStatusShowsTheBlockedDetail(t *testing.T) {
	var out bytes.Buffer
	printStatus(&out, app.StatusOutput{Milestone: "v0.1", Nodes: []app.StatusNode{
		{Issue: "7", Title: "Hello", State: "blocked", Blocked: "triage", Detail: "the review rounds are over (max 2): 1 unmet criterion (AC1) and 0 open findings"},
		{Issue: "8", Title: "Done", State: "integrated"},
	}})
	want := "#7     blocked (triage) attempt 0 round 0  US$ 0.00  Hello\n       the review rounds are over (max 2): 1 unmet criterion (AC1) and 0 open findings\n#8     integrated"
	if !strings.Contains(out.String(), want) {
		t.Errorf("status:\n%s\nwant:\n%s", out.String(), want)
	}
}

// status --follow --json is JSON Lines: one compact object per line.
func TestFollowPrinterJSONLines(t *testing.T) {
	var out strings.Builder
	print := followPrinter(&out, true)
	for _, state := range []string{"running", "merged"} {
		if err := print(app.StatusOutput{Milestone: "v1", State: state, Nodes: []app.StatusNode{{Issue: "#1"}}}); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	for i, l := range lines {
		var got app.StatusOutput
		if err := json.Unmarshal([]byte(l), &got); err != nil || got.Milestone != "v1" || len(got.Nodes) != 1 {
			t.Errorf("line %d = %q: %v", i, l, err)
		}
	}
}

// AC2: kluzo plan shows one warning per divergent issue, on stderr, next to
// the usual report.
func TestPrintPlanShowsTheAreaWarnings(t *testing.T) {
	var stdout, stderr bytes.Buffer
	printPlan(&stdout, &stderr, app.PlanWorkspaceOutput{Milestone: "v0.1", Nodes: 2, Dir: "/w", Warnings: []string{"#1: areas differ", "#2: areas differ"}})
	if got := stderr.String(); got != "warning: #1: areas differ\nwarning: #2: areas differ\n" {
		t.Errorf("stderr = %q", got)
	}
	if !strings.Contains(stdout.String(), "workspace of v0.1 created with 2 node(s)") {
		t.Errorf("stdout = %q", stdout.String())
	}
	stderr.Reset()
	printPlan(&stdout, &stderr, app.PlanWorkspaceOutput{Milestone: "v0.1"})
	if stderr.Len() != 0 {
		t.Errorf("stderr without warnings = %q", stderr.String())
	}
}

// kluzo report for a person: the summary, the time of each node and the cause of each return.
func TestPrintReport(t *testing.T) {
	var out bytes.Buffer
	printReport(&out, app.ReportOutput{
		Milestone: "v1", Workspace: "ws_1", State: "running", StartedAt: "2026-11-08T12:00:10Z", EndedAt: "2026-11-08T12:01:40Z", DurationSeconds: 90,
		CostUSD: 2.5, BudgetUSD: 10, NodesByState: []app.ReportCount{{State: "gating", Nodes: 1}},
		Nodes: []app.ReportNode{{Issue: "1", Title: "Hello", State: "gating", Attempts: 1, Rounds: 2,
			Time:    []app.ReportTime{{State: "blocked", Reason: "proposal", Seconds: 100}},
			Returns: []app.ReportReturn{{At: "t1", From: "in_review", To: "running", Kind: "review", Findings: []string{"F1"}, Detail: "open"}}}},
		Gates: []app.ReportGate{{Gate: "deps", Runs: 2, Passed: 1, Failures: 1, Findings: 3, AvgSeconds: 15}},
	})
	for _, want := range []string{"(1m30s)", "cost US$ 2.50 of US$ 10.00", "nodes: gating 1", "blocked (proposal)", "1m40s", "in_review -> running: review F1 | open", "deps", "2 run(s), 1 passed, 1 failure(s), 3 finding(s), 15.0s"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
}

// AC3, AC4: the report lists the failures by signature, and says n/d for a
// return of a journal without them.
func TestPrintReportFailures(t *testing.T) {
	var out bytes.Buffer
	sig := contracts.FailureSignature{Cause: "gate_failed", Stage: "gate", Gate: "test", Hash: "be1d5fcf"}
	printReport(&out, app.ReportOutput{Milestone: "v1",
		Nodes: []app.ReportNode{{Issue: "1", Returns: []app.ReportReturn{
			{At: "t1", From: "gating", To: "running", Kind: "gate", Signature: &sig},
			{At: "t2", From: "in_review", To: "running", Kind: "review"},
			{At: "t3", From: "running", To: "blocked", Kind: "pause"}}}},
		Failures: []app.ReportFailure{{Signature: sig, Count: 2, Nodes: []string{"1", "3"}, First: "t1", Last: "t9"}}})
	for _, want := range []string{"| signature gate_failed/gate/test/be1d5fcf\n", "| signature n/d\n", "failures by signature:", "gate_failed/gate/test/be1d5fcf", "2x, nodes #1, #3, first t1, last t9"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "pause |") {
		t.Errorf("a pause is not a failure, but shows n/d:\n%s", out.String())
	}
}

// AC4: the report shows what the triage table decided, and says so when no rule
// matched.
func TestPrintReportTriage(t *testing.T) {
	var out bytes.Buffer
	printReport(&out, app.ReportOutput{Milestone: "v1", Nodes: []app.ReportNode{{Issue: "1", Triage: []app.ReportTriage{
		{At: "t1", TriageDecided: contracts.TriageDecided{Rule: "gate-red", Action: contracts.TriageReturnImplementer, Cause: "gate_failed", Count: 1}},
		{At: "t2", TriageDecided: contracts.TriageDecided{Action: contracts.TriageBlock, Cause: "guard"}}}}}})
	for _, want := range []string{"t1 triage: gate_failed -> return_to_implementer (rule gate-red, use 1)\n", "t2 triage: guard -> block (no rule matched)\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
}

// AC2, AC3, AC4: the report shows the cost per turn, the context and the heavy
// tools of a session, the cost of each node against the target of the plan,
// and n/d for a session of a journal without turns.
func TestPrintReportTurnsAndTarget(t *testing.T) {
	var out bytes.Buffer
	avg, first, last, read, edit, turns := 0.1, int64(5010), int64(7105), 2, 1, int64(10)
	target := 0.5
	printReport(&out, app.ReportOutput{Milestone: "v1",
		Nodes: []app.ReportNode{{Issue: "1", Cost: app.ReportUsage{CostUSD: 0.75}}},
		Cost: app.ReportCost{NodeTargetUSD: &target, TopSessions: []app.ReportSession{
			{ID: "ss_a", Issue: "1", Turns: &turns, AvgTurnCostUSD: &avg, FirstContext: &first, LastContext: &last, ReadTurns: &read, EditTurns: &edit,
				TopTools: []app.ReportToolBytes{{Tool: "Read", Calls: 2, Bytes: 13000}}},
			{ID: "ss_old", Issue: "2"}}}})
	for _, want := range []string{"node cost US$ 0.75 of the target US$ 0.50 (+50%)", "avg per turn US$ 0.100, context first 5010 last 7105, read/search turns 2 vs edit/command turns 1, top tools Read 13000 bytes in 2 call(s)",
		"avg per turn n/d, context first n/d last n/d, read/search turns n/d vs edit/command turns n/d, top tools n/d"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	printReport(&out, app.ReportOutput{Milestone: "v1", Nodes: []app.ReportNode{{Issue: "1", Cost: app.ReportUsage{CostUSD: 0.75}}}})
	if strings.Contains(out.String(), "target") {
		t.Errorf("a plan without target shows one:\n%s", out.String())
	}
}

// AC3: a report read from a migrated copy says so in one line.
func TestPrintReportMigrated(t *testing.T) {
	var out bytes.Buffer
	printReport(&out, app.ReportOutput{Milestone: "v1", MigratedFrom: 7, MigratedTo: 8})
	line := "note: the journal was read from a copy migrated from schema version 7 to 8\n"
	if !strings.HasPrefix(out.String(), line) {
		t.Errorf("report = %q", out.String())
	}
	out.Reset()
	printReport(&out, app.ReportOutput{Milestone: "v1"})
	if strings.Contains(out.String(), "migrated") {
		t.Errorf("report without copy mentions it: %q", out.String())
	}
}

func TestReportUsage(t *testing.T) {
	if code, _, errOut := runIn("report", "--nope", "v1"); code != 1 || !strings.Contains(errOut, "unknown flag") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
	if code, _, _ := runIn("report", "v1", "--dir", "testdata/none"); code != 2 {
		t.Errorf("report without workspace: code %d", code)
	}
}

// A node with an area deviation shows it, marked and apart from the declared
// areas; a node without one prints as before.
func TestPrintStatusShowsTheAreaDeviation(t *testing.T) {
	var out bytes.Buffer
	printStatus(&out, app.StatusOutput{Milestone: "v0.1", Nodes: []app.StatusNode{
		{Issue: "7", Title: "Hello", State: "queued", Areas: []string{"agenda"}, AreaDeviation: []string{"auth"}},
		{Issue: "8", Title: "Plain", State: "queued", Areas: []string{"agenda"}, AreaDeviation: []string{}},
	}})
	want := "#7     queued         attempt 0 round 0  US$ 0.00  Hello\n       areas: agenda; deviation: auth\n#8     queued         attempt 0 round 0  US$ 0.00  Plain\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("status:\n%s\nwant:\n%s", out.String(), want)
	}
}

// proposal show of an id no workspace has exits 1; status without a milestone
// lists the (here, none) workspaces of the project.
func TestProposalShowAndStatusWithoutMilestone(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := filepath.Join(t.TempDir(), ".kluzo")
	if code, _, errOut := runIn("init", "--dir", dir); code != 0 {
		t.Fatalf("init: %d %s", code, errOut)
	}
	if code, _, errOut := runIn("proposal", "show", "pp_9", "--dir", dir); code != 1 || !strings.Contains(errOut, "pp_9") {
		t.Errorf("unknown proposal: code %d, stderr %q", code, errOut)
	}
	if code, _, _ := runIn("proposal", "show", "--dir", dir); code != 1 {
		t.Errorf("proposal show without its id: code %d", code)
	}
	if code, out, errOut := runIn("status", "--dir", dir); code != 0 || !strings.Contains(out, "no workspaces") {
		t.Errorf("status without a milestone: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if code, out, _ := runIn("status", "--json", "--dir", dir); code != 0 || strings.TrimSpace(out) != "[]" {
		t.Errorf("status --json without a milestone: code %d, stdout %q", code, out)
	}
	if code, _, errOut := runIn("status", "--follow", "--dir", dir); code != 1 || !strings.Contains(errOut, "needs a milestone") {
		t.Errorf("status --follow without a milestone: code %d, stderr %q", code, errOut)
	}
	if code, _, _ := runIn("status", "v1", "--dir", dir); code != 1 {
		t.Errorf("status of a milestone with no workspace: code %d", code)
	}
}

// The workspaces and the proposal print for a person.
func TestPrintWorkspacesAndProposal(t *testing.T) {
	var out bytes.Buffer
	printWorkspaces(&out, []app.WorkspaceItem{{Milestone: "v0.2", State: "running", CostUSD: 1.5, BudgetUSD: 10, Nodes: map[string]int{"running": 1, "integrated": 2}}})
	if want := "v0.2  running    US$ 1.50 of US$ 10.00  nodes: integrated 2, running 1\n"; out.String() != want {
		t.Errorf("workspaces %q, want %q", out.String(), want)
	}
	out.Reset()
	printProposal(&out, app.ShownProposal{ID: "pp_1", State: "approved", Milestone: "v0.2", Issue: "7", Title: "Hello", DecidedBy: "kenny", DecidedAt: "2026-11-09T12:00:00Z",
		Changes: []app.ShownChange{{Rule: "lint.suppression", At: "a.go:4", Reason: "added", Snippet: []string{"4: x"}}}})
	for _, want := range []string{"node #7 Hello", "decided by kenny at 2026-11-09T12:00:00Z", "rule: lint.suppression", "at: a.go:4", "  4: x"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("proposal lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	printProposal(&out, app.ShownProposal{ID: "pp_1", WorktreeCleaned: true})
	if !strings.Contains(out.String(), "worktree of the node was cleaned") {
		t.Errorf("proposal:\n%s", out.String())
	}
}

// The report shows the suggestion of the router next to the outcome of the
// node, the router's cost and the estimated savings; a failed router says why.
func TestPrintReportRouting(t *testing.T) {
	cc := func(m string) contracts.RouteChoice { return contracts.RouteChoice{Harness: "claude-code", Model: m} }
	saved := 2.0
	var out bytes.Buffer
	printReport(&out, app.ReportOutput{Milestone: "v1",
		Routing: &app.ReportRouting{Nodes: 2, Suggestions: 1, Failures: 1, RouterCostUSD: 0.15, SavingsUSD: 2, NetSavingsUSD: 1.85},
		Nodes: []app.ReportNode{
			{Issue: "1", Route: &app.ReportRoute{
				Planned:    contracts.RoutePair{Implementer: cc("sonnet"), Reviewer: cc("sonnet")},
				Suggestion: &contracts.RouteSuggestion{RoutePair: contracts.RoutePair{Implementer: cc("haiku"), Reviewer: cc("sonnet")}, Confidence: 0.8},
				FirstPass:  true, Attempts: 1, CostUSD: 3, RouterCostUSD: 0.1, SavingsUSD: &saved}},
			{Issue: "2", Route: &app.ReportRoute{Error: "the router did not deliver (max_turns)"}}}})
	for _, want := range []string{"routing: 2 node(s) routed, 1 suggestion(s), 1 failure(s)", "#1 suggested claude-code/haiku + claude-code/sonnet (confidence 0.80), plan claude-code/sonnet + claude-code/sonnet; first pass true, 0 round(s), 1 attempt(s), cost US$ 3.00, router US$ 0.10, estimated savings US$ 2.00",
		"#2 no suggestion: the router did not deliver (max_turns)", "router cost US$ 0.15, estimated savings US$ 2.00 if followed, net US$ 1.85"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	printReport(&out, app.ReportOutput{Milestone: "v1"})
	if strings.Contains(out.String(), "routing") {
		t.Errorf("a report with no routed node has a routing section:\n%s", out.String())
	}
}

// AC2: the comparison shows each node and the total, per arm; an arm without
// the node is n/d.
func TestPrintEval(t *testing.T) {
	var out bytes.Buffer
	m := app.EvalMetrics{CostUSD: 1.5, Turns: 12, CacheReadTokens: 900, ToolCalls: 30, Seconds: 90, Passed: true}
	printEval(&out, app.EvalOutput{Set: "x", Comparison: &app.EvalCompare{
		Nodes:         []app.EvalNodeResult{{Issue: "77", Title: "A", Baseline: &m}},
		BaselineTotal: app.EvalTotal{EvalMetrics: m, Nodes: 1, PassedNodes: 1},
	}})
	for _, want := range []string{"#77 A", "baseline", "1.50", "1m30s", "passed", "indexed  n/d", "total", "1 of 1 passed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestInitTracker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".kluzo")
	if code, _, errOut := runIn("init", "--dir", dir, "--tracker", "gitlab"); code != 0 {
		t.Fatalf("init gitlab: code %d, stderr %q", code, errOut)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "kluzo.yaml"))
	if err != nil || !strings.Contains(string(raw), "kind: gitlab") {
		t.Errorf("kluzo.yaml = %v, %q", err, raw)
	}
	if code, _, errOut := runIn("init", "--dir", filepath.Join(t.TempDir(), ".kluzo"), "--tracker", "svn"); code != 1 || !strings.Contains(errOut, `unknown tracker "svn"`) {
		t.Errorf("init svn: code %d, stderr %q", code, errOut)
	}
}

func TestReportUnusedCredentialsStrict(t *testing.T) {
	out := app.DoctorOutput{Unused: []string{"KLUZO_GH_TOKEN is set but unused"}}
	var so, se bytes.Buffer
	if err := report(&so, &se, out, false); err != nil || !strings.Contains(so.String(), "warning: KLUZO_GH_TOKEN") {
		t.Fatalf("warning only: %v %q", err, so.String())
	}
	so.Reset()
	se.Reset()
	var ee exitError
	if err := report(&so, &se, out, true); !errors.As(err, &ee) || ee.code != exitIntegration || !strings.Contains(se.String(), "KLUZO_GH_TOKEN") {
		t.Fatalf("strict: %v %q", err, se.String())
	}
}
