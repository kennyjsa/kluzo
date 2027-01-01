package gates

import (
	"context"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// fakeSARIF is what an external checker emits: one error, one warning, one note
// whose level comes from its rule, and one result without a level.
const fakeSARIF = `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"fakecheck","rules":[{"id":"R3","defaultConfiguration":{"level":"note"}}]}},"results":[
{"ruleId":"R1","level":"error","message":{"text":"sql injection"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"src/db.go"},"region":{"startLine":42}}}]},
{"ruleId":"R2","level":"warning","message":{"text":"weak hash"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"src/hash.go"},"region":{"startLine":7}}}]},
{"ruleId":"R3","message":{"text":"style"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"src/a.go"},"region":{"startLine":1}}}]},
{"ruleId":"R4","message":{"text":"unleveled"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"src/b.go"},"region":{"startLine":2}}}]}]}]}`

// fakeChecker writes fakeSARIF to out.sarif and exits 0, as semgrep does.
const fakeChecker = "cat > out.sarif <<'X'\n" + fakeSARIF + "\nX\n"

func TestSARIFGate(t *testing.T) {
	r, _ := newRunner(t)
	for _, tt := range []struct {
		name   string
		failOn string
		state  string
		files  []string
	}{
		{name: "default is error", state: ports.GateFailed, files: []string{"src/db.go"}},
		{name: "warning", failOn: contracts.SeverityWarning, state: ports.GateFailed, files: []string{"src/db.go", "src/hash.go", "src/b.go"}},
		{name: "note", failOn: contracts.SeverityNote, state: ports.GateFailed, files: []string{"src/db.go", "src/hash.go", "src/a.go", "src/b.go"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res, err := r.Run(context.Background(), ports.GateRun{Node: "n", Gate: "sast", SHA: "s", Workdir: t.TempDir(), Command: fakeChecker, Env: env(),
				Report: "out.sarif", Format: contracts.GateFormatSARIF, FailOn: tt.failOn})
			if err != nil {
				t.Fatal(err)
			}
			var files []string
			for _, f := range res.Failures {
				files = append(files, f.File)
			}
			if res.State != tt.state || res.ExitCode != 0 || strings.Join(files, ",") != strings.Join(tt.files, ",") || res.Report == "" {
				t.Fatalf("result = %+v", res)
			}
			if f := res.Failures[0]; f.Test != "R1" || f.Line != 42 || f.Message != "error: sql injection" {
				t.Errorf("first finding = %+v", f)
			}
		})
	}
}

func TestSARIFGatePassesBelowThreshold(t *testing.T) {
	r, _ := newRunner(t)
	cmd := `printf '{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"x"}},"results":[{"ruleId":"R","level":"note","message":{"text":"m"}}]}]}' > out.sarif`
	res, err := r.Run(context.Background(), ports.GateRun{Node: "n", Gate: "sast", SHA: "s", Workdir: t.TempDir(), Command: cmd, Env: env(), Report: "out.sarif", Format: contracts.GateFormatSARIF})
	if err != nil || res.State != ports.GatePassed || len(res.Failures) != 0 {
		t.Fatalf("result = %+v %v", res, err)
	}
}

func TestSARIFGateWithoutAReportIsAnError(t *testing.T) {
	r, _ := newRunner(t)
	for name, cmd := range map[string]string{"missing": "true", "garbage": "echo nope > out.sarif"} {
		res, err := r.Run(context.Background(), ports.GateRun{Node: "n", Gate: "sast", SHA: "s", Workdir: t.TempDir(), Command: cmd, Env: env(), Report: "out.sarif", Format: contracts.GateFormatSARIF})
		if err != nil || res.State != ports.GateError {
			t.Errorf("%s: result = %+v %v", name, res, err)
		}
	}
}

func TestLinesGate(t *testing.T) {
	r, _ := newRunner(t)
	cmd := "echo 'scanning'; echo 'src/a.go:12: hardcoded secret'; echo 'src/b.go:3:9: bad call'"
	res, err := r.Run(context.Background(), ports.GateRun{Node: "n", Gate: "secrets", SHA: "s", Workdir: t.TempDir(), Command: cmd, Env: env(), Format: contracts.GateFormatLines})
	if err != nil {
		t.Fatal(err)
	}
	want := []ports.TestFailure{
		{Test: "finding", File: "src/a.go", Line: 12, Message: "hardcoded secret"},
		{Test: "finding", File: "src/b.go", Line: 3, Message: "bad call"},
	}
	if res.State != ports.GateFailed || len(res.Failures) != 2 || res.Failures[0] != want[0] || res.Failures[1] != want[1] {
		t.Fatalf("result = %+v", res)
	}
	clean, _ := r.Run(context.Background(), ports.GateRun{Node: "n", Gate: "secrets", SHA: "s", Workdir: t.TempDir(), Command: "echo all good", Env: env(), Format: contracts.GateFormatLines})
	if clean.State != ports.GatePassed {
		t.Errorf("clean = %+v", clean)
	}
	// The same lines from a report file.
	res, _ = r.Run(context.Background(), ports.GateRun{Node: "n", Gate: "secrets", SHA: "s", Workdir: t.TempDir(), Command: "echo 'x.go:1: m' > found.txt", Env: env(), Report: "found.txt", Format: contracts.GateFormatLines})
	if res.State != ports.GateFailed || len(res.Failures) != 1 || res.Failures[0].File != "x.go" {
		t.Errorf("report lines = %+v", res)
	}
}

// govulncheckSARIF is what `govulncheck -format sarif ./...` recorded: GO-2024-0001
// is called by the code (level error); GO-2024-0002 is in a module the code
// requires but never calls (level note).
const govulncheckSARIF = `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"govulncheck","rules":[{"id":"GO-2024-0001"},{"id":"GO-2024-0002"}]}},"results":[
{"ruleId":"GO-2024-0001","level":"error","message":{"text":"Vulnerable function golang.org/x/net/html.Parse is called in the code (fixed in v0.23.0)"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"internal/web/page.go"},"region":{"startLine":31}}}]},
{"ruleId":"GO-2024-0002","level":"note","message":{"text":"Your code depends on a vulnerable module, but does not call the vulnerable function"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"go.mod"},"region":{"startLine":9}}}]}]}]}`

// TestDepsGateFailsOnlyOnAReachableVulnerability is the deps gate as declared
// (format sarif, default fail_on): only the called vulnerability reproves.
func TestDepsGateFailsOnlyOnAReachableVulnerability(t *testing.T) {
	r, _ := newRunner(t)
	run := ports.GateRun{Node: "n", Gate: "deps", SHA: "s", Workdir: t.TempDir(), Env: env(), Report: "deps.sarif", Format: contracts.GateFormatSARIF,
		Command: "cat > deps.sarif <<'X'\n" + govulncheckSARIF + "\nX\n"}
	res, err := r.Run(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != ports.GateFailed || len(res.Failures) != 1 || res.Failures[0].Test != "GO-2024-0001" || res.Failures[0].File != "internal/web/page.go" || res.Failures[0].Line != 31 {
		t.Fatalf("result = %+v", res)
	}
	run.Command = "cat > deps.sarif <<'X'\n" + strings.Replace(govulncheckSARIF, `"level":"error"`, `"level":"note"`, 1) + "\nX\n"
	res, err = r.Run(context.Background(), run)
	if err != nil || res.State != ports.GatePassed || len(res.Failures) != 0 {
		t.Fatalf("unreachable only: %+v %v", res, err)
	}
}

// fakeSecret is a made-up token, never a real credential.
const fakeSecret = "AKIAFAKEFAKEFAKE0000"

// fakeGitleaks stands in for `gitleaks git --redact`: it scans the added lines
// of git log -p over the range it is given, writes a SARIF report in the shape
// gitleaks has (the rule, the file, the line, a redacted snippet) and exits 0.
const fakeGitleaks = `#!/bin/sh
# usage: gitleaks <range> <report>
git log -p --format= -U0 "$1" | awk -v report="$2" '
/^\+\+\+ b\// { file = substr($0, 7) }
/^@@/ { split($3, a, ","); line = substr(a[1], 2) - 1 }
/^\+/ && !/^\+\+\+/ { line++; if ($0 ~ /AKIA[A-Z0-9]+/) {
  r = r (found++ ? "," : "") "{\"ruleId\":\"aws-access-token\",\"level\":\"error\",\"message\":{\"text\":\"aws-access-token has detected secret for file " file ".\"},\"locations\":[{\"physicalLocation\":{\"artifactLocation\":{\"uri\":\"" file "\"},\"region\":{\"startLine\":" line ",\"snippet\":{\"text\":\"REDACTED\"}}}}]}" } }
END { print "{\"version\":\"2.1.0\",\"runs\":[{\"tool\":{\"driver\":{\"name\":\"gitleaks\"}},\"results\":[" r "]}]}" > report }'
`

// git runs git in dir.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := osexec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestSecretsGateScansOnlyTheDiffOfTheNode is the secrets gate as declared
// (format sarif, the range KLUZO_BASE_SHA..HEAD): a secret the node commits
// reproves it without the value in what goes back to the implementer, and a
// secret that was already in the base is not the node's.
func TestSecretsGateScansOnlyTheDiffOfTheNode(t *testing.T) {
	repo := t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gitleaks"), []byte(fakeGitleaks), 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	// A secret of the base: it must not be reported.
	if err := os.WriteFile(filepath.Join(repo, "old.txt"), []byte("key="+fakeSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "base")
	base := git(t, repo, "rev-parse", "HEAD")
	r, _ := newRunner(t)
	run := ports.GateRun{Node: "n", Gate: "secrets", SHA: "s", Workdir: repo, Report: "secrets.sarif", Format: contracts.GateFormatSARIF,
		Env:     []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "KLUZO_BASE_SHA=" + base},
		Command: `gitleaks "$KLUZO_BASE_SHA..HEAD" secrets.sarif`}
	clean, err := r.Run(context.Background(), run)
	if err != nil || clean.State != ports.GatePassed {
		t.Fatalf("no secret in the diff: %+v %v", clean, err)
	}
	if err := os.WriteFile(filepath.Join(repo, "config.go"), []byte("package x\n\nconst token = \""+fakeSecret+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "config.go")
	git(t, repo, "commit", "-q", "-m", "node")
	res, err := r.Run(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != ports.GateFailed || len(res.Failures) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if f := res.Failures[0]; f.Test != "aws-access-token" || f.File != "config.go" || f.Line != 3 {
		t.Errorf("finding = %+v", f)
	}
	report, err := os.ReadFile(res.Report)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"failure": fmt.Sprintf("%+v", res.Failures), "summary": res.Summary, "report": string(report)} {
		if strings.Contains(text, fakeSecret) {
			t.Errorf("the %s repeats the secret: %s", name, text)
		}
	}
}
