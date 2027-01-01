package supervisor

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/gitops"
	"github.com/kennyjsa/kluzo/internal/store"
)

// The PR milestone → main lists the nodes not delivered, each with why: who
// cancelled it and the failure or block it had before.
func TestPRBodyListsTheNodesNotDelivered(t *testing.T) {
	body, err := prBody("v0.1", []store.NodeRow{
		{IssueRef: "1", Title: "A", State: core.NodeIntegrated, MergedSHA: "0123456789abcdef"},
		{IssueRef: "2", Title: "B", State: core.NodeCancelled, BlockedDetail: "cancelled by kenny; it was failed: the session changed the repository outside its branch"},
		{IssueRef: "3", Title: "C", State: core.NodeCancelled, BlockedDetail: "cancelled by kenny"},
		{IssueRef: "4", Title: "D", State: core.NodeCancelled},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- Closes #1 A (merge 0123456789ab)\n",
		"### Not delivered\n\n" +
			"- #2 B: cancelled by kenny; it was failed: the session changed the repository outside its branch\n" +
			"- #3 C: cancelled by kenny\n" +
			"- #4 D: cancelled\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body:\n%s\nwant:\n%s", body, want)
		}
	}
	if strings.Contains(body, "Closes #2") || strings.Contains(body, "Closes #3") || strings.Contains(body, "Closes #4") {
		t.Errorf("a cancelled node must not be closed by the merge:\n%s", body)
	}
	if body, _ := prBody("v0.1", []store.NodeRow{{IssueRef: "1", Title: "A", State: core.NodeIntegrated}}, nil); strings.Contains(body, "Not delivered") || strings.Contains(body, "Tests replaced") {
		t.Errorf("a milestone delivered whole has no section of the nodes not delivered nor of replaced tests:\n%s", body)
	}
}

// The PR lists, in a code block, one line per file the integrated attempt
// replaced, cut and redacted; a cancelled node does not count.
func TestPRBodyListsTheTestsReplaced(t *testing.T) {
	flow := func(files ...contracts.ReplacedFile) json.RawMessage {
		data, _ := json.Marshal(core.Run{Replaced: files})
		return data
	}
	secret := "ghp_" + strings.Repeat("a", 36)
	body, err := prBody("v0.1", []store.NodeRow{
		{IssueRef: "1", Title: "A", State: core.NodeIntegrated, Flow: flow(
			contracts.ReplacedFile{Path: "a/x_test.go", Form: "go-test", Removed: []string{"r1", "r2"}, Added: []string{"a1", "a2", "a3"}},
			contracts.ReplacedFile{Path: "b/" + secret + strings.Repeat("y", 400) + "_test.go", Removed: []string{"r"}, Added: []string{"a"}})},
		{IssueRef: "2", Title: "B", State: core.NodeCancelled, Flow: flow(contracts.ReplacedFile{Path: "c_test.go", Removed: []string{"r"}, Added: []string{"a"}})},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "### Tests replaced\n") || !strings.Contains(body, "```\n#1 a/x_test.go: -2 +3\n#1 b/") {
		t.Errorf("body:\n%s", body)
	}
	if strings.Contains(body, secret) || strings.Contains(body, "c_test.go") || strings.Contains(body, strings.Repeat("y", 400)) {
		t.Errorf("the section must redact, cut and skip the cancelled node:\n%s", body)
	}
}

// The PR says where the plan came from when it was read from a ref.
func TestPRBodyNamesThePlanSource(t *testing.T) {
	src := &contracts.PlanSource{Ref: "plan/v1", SHA: "0123456789abcdef0123", Hash: "fedcba9876543210"}
	body, err := prBody("v0.1", nil, src)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Plan read from plan/v1 @ 0123456789ab (sha256 fedcba987654).\n"; !strings.Contains(body, want) {
		t.Errorf("body:\n%s\nwant %q", body, want)
	}
}

func TestPRBodyListsTheSyncsWithMain(t *testing.T) {
	body := "Milestone v1.\n"
	if got := syncsSection(body, nil); got != body {
		t.Errorf("without syncs the body changed: %q", got)
	}
	got := syncsSection(body, []contracts.MilestoneSynced{{BeforeSHA: "1111111aaa", AfterSHA: "2222222bbb", MainSHA: "3333333ccc"}})
	if !strings.Contains(got, "### Synced with main") || !strings.Contains(got, "- sync main 3333333: milestone 1111111 -> 2222222") {
		t.Errorf("body:\n%s", got)
	}
}

// The PR has the section Control code changed: the files and the nodes that
// changed them, or the word that nothing changed.
func TestPRBodyListsTheControlCodeChanged(t *testing.T) {
	body := "Milestone v1.\n"
	none := controlSection(body, nil)
	if !strings.Contains(none, "### Control code changed\n\nNo control code changed.\n") {
		t.Errorf("without changes:\n%s", none)
	}
	got := controlSection(body, []controlChange{{Path: "internal/guard/guard.go", Nodes: []string{"3", "5"}}, {Path: "internal/platform/redact/redact.go", Nodes: []string{"5"}}})
	for _, want := range []string{"### Control code changed\n", "- internal/guard/guard.go (#3, #5)\n", "- internal/platform/redact/redact.go (#5)\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("body:\n%s\nwant %q", got, want)
		}
	}
	if strings.Contains(got, "No control code changed") {
		t.Errorf("body says nothing changed:\n%s", got)
	}
}

// controlChanges reads the merge of each integrated node: a file matching
// control_paths is listed with the nodes that changed it, a cancelled node does
// not count, and without a match or without control_paths the body says that
// nothing changed.
func TestControlChangesReadsTheMergesOfTheIntegratedNodes(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", name)
	}
	runGit("init", "-q", "-b", "main")
	write("README.md", "base")
	runGit("commit", "-q", "-m", "base")
	merge := func(branch string, files ...string) string {
		runGit("checkout", "-q", "-b", branch, "main")
		for _, f := range files {
			write(f, branch)
		}
		runGit("commit", "-q", "-m", branch)
		runGit("checkout", "-q", "main")
		runGit("merge", "-q", "--no-ff", "-m", "merge "+branch, branch)
		return runGit("rev-parse", "HEAD")
	}
	a := merge("a", "internal/guard/guard.go", "docs/a.md")
	b := merge("b", "internal/guard/guard.go")
	c := merge("c", "internal/gates/gates.go")

	nodes := []store.NodeRow{
		{IssueRef: "1", State: core.NodeIntegrated, MergedSHA: a},
		{IssueRef: "2", State: core.NodeIntegrated, MergedSHA: b},
		{IssueRef: "3", State: core.NodeCancelled, MergedSHA: c},
	}
	s := &Supervisor{d: Deps{Git: gitops.New(gitops.Config{ParentEnv: os.Environ()})}}
	s.cfg.Repo = repo
	s.cfg.Project = &config.Project{}

	s.cfg.Project.Config.ControlPaths = []string{"internal/guard/**", "internal/gates/**"}
	got, err := s.controlChanges(context.Background(), nodes)
	if err != nil {
		t.Fatal(err)
	}
	if want := []controlChange{{Path: "internal/guard/guard.go", Nodes: []string{"1", "2"}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("controlChanges = %+v, want %+v", got, want)
	}
	if body := controlSection("", got); !strings.Contains(body, "- internal/guard/guard.go (#1, #2)\n") || strings.Contains(body, "docs/a.md") {
		t.Errorf("body:\n%s", body)
	}

	s.cfg.Project.Config.ControlPaths = []string{"internal/gates/**"}
	got, err = s.controlChanges(context.Background(), nodes)
	if err != nil {
		t.Fatal(err)
	}
	if body := controlSection("", got); !strings.Contains(body, "No control code changed.") {
		t.Errorf("no integrated node touched a control file, body:\n%s", body)
	}

	s.cfg.Project.Config.ControlPaths = nil
	if got, err = s.controlChanges(context.Background(), nodes); err != nil || len(got) != 0 {
		t.Errorf("without control_paths: %+v, %v", got, err)
	}
}

// The PR body has one line with the count of the _test.go files the milestone
// removed and of the Skip, SkipNow and Skipf calls it added, read from a real
// git diff. It is only a count, and the line does not depend on guard.tests:
// the counts are read from the diff, never from the configuration.
func TestPRBodyCountsTheTestChangesOfTheMilestone(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit("init", "-q", "-b", "main")
	write("a_test.go", "package a\n")
	write("b_test.go", "package a\n")
	write("c_test.go", "package a\n\nfunc TestC(t *testing.T) {}\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	base := runGit("rev-parse", "HEAD")

	runGit("rm", "-q", "a_test.go", "b_test.go")
	write("c_test.go", "package a\n\nfunc TestC(t *testing.T) {\n\tt.Skip(\"x\")\n\tt.SkipNow()\n\tt.Skipf(\"%d\", 1)\n\tt.Log(\"skip\")\n}\n")
	write("d.go", "package a\n\nfunc d(t *testing.T) { t.Skip() }\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "work")

	files, err := gitops.New(gitops.Config{ParentEnv: os.Environ()}).Diff(context.Background(), repo, base, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	counts := countTests(files)
	if want := (testCounts{Removed: 2, Skips: 3}); counts != want {
		t.Fatalf("countTests = %+v, want %+v", counts, want)
	}
	body, err := prBody("v1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := testsSection(body, counts), "Test changes in the milestone: 2 _test.go files removed, 3 Skip/SkipNow/Skipf calls added.\n"; !strings.Contains(got, want) {
		t.Errorf("body:\n%s\nwant %q", got, want)
	}
	if got := testsSection("", testCounts{}); !strings.Contains(got, "0 _test.go files removed, 0 Skip/SkipNow/Skipf calls added.") {
		t.Errorf("a milestone without test changes still has the line:\n%s", got)
	}
}
