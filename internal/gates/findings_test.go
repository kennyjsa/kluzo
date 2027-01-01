package gates

import (
	"context"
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
