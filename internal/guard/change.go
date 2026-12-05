package guard

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// testFiles are the globs of test files, by ecosystem.
var testFiles = []string{
	"*_test.go",
	"*.test.js", "*.test.jsx", "*.test.ts", "*.test.tsx", "*.test.mjs", "*.test.cjs",
	"*.spec.js", "*.spec.jsx", "*.spec.ts", "*.spec.tsx", "*.spec.mjs", "*.spec.cjs",
	"**/__tests__/**",
	"test_*.py", "*_test.py",
	"*Test.java", "*Tests.java", "*Test.kt", "*Tests.kt",
	"*_spec.rb", "*_test.rb",
	"tests/**/*.rs",
}

// IsTest reports whether the slash-separated path is a test file.
func IsTest(name string) bool { return matchAny(testFiles, name) }

// skipMarkers disable a test when added to a test file: a skip, a build
// constraint that leaves the file out, or a focus that leaves the others out.
var skipMarkers = []string{
	"t.Skip(", "t.Skipf(", "t.SkipNow(", "b.Skip(", // Go
	".skip(", "xit(", "xdescribe(", "xtest(", ".todo(", // JavaScript
	".only(", "fit(", "fdescribe(", "ftest(", // JavaScript focus
	"@pytest.mark.skip", "pytest.skip(", "@unittest.skip", "self.skipTest(", // Python
	"@Disabled", "@Ignore", // JUnit
	"#[ignore]", // Rust
	"pending ",  // RSpec, at the start of a line
}

// existingFileMarkers disable a test only when added to a test file that
// existed before the round: a new test file starts with a build constraint
// (//go:build integration) or an RSpec skip as a matter of course.
var existingFileMarkers = []string{
	"//go:build", "// +build", // Go
	"skip ", // RSpec, at the start of a line
}

// suppressionMarkers silence a linter or a type checker.
var suppressionMarkers = []string{
	"//nolint", "// nolint", "//lint:ignore", "#nosec", "# nosec", // Go
	"eslint-disable", "@ts-ignore", "@ts-expect-error", "@ts-nocheck", "stylelint-disable", // JavaScript
	"# noqa", "#noqa", "# type: ignore", "pylint: disable", "pylint:disable", // Python
	"#[allow(", "#![allow(", // Rust
	"@SuppressWarnings", "NOSONAR", // Java
	"rubocop:disable",                    // Ruby
	"@phpstan-ignore", "@psalm-suppress", // PHP
}

// declForms are the forms of a test declaration (ADR 0027): only declarations
// of the same form make up for each other. A named form carries the name of
// the test on its own line; @Test and #[test] are markers, the name is on the
// next line.
var declForms = []struct {
	form  string
	named bool
	re    *regexp.Regexp
}{
	{"go-test", true, regexp.MustCompile(`^\s*func Test\w*\(`)},
	{"go-bench", true, regexp.MustCompile(`^\s*func Benchmark\w*\(`)},
	{"go-fuzz", true, regexp.MustCompile(`^\s*func Fuzz\w*\(`)},
	{"go-example", true, regexp.MustCompile(`^\s*func Example\w*\(`)},
	{"py-test", true, regexp.MustCompile(`^\s*def test_\w*`)},
	{"js-case", true, regexp.MustCompile("^\\s*(it|test)\\(\\s*['\"`]")},
	{"js-group", true, regexp.MustCompile("^\\s*(describe|context)\\(\\s*['\"`]")},
	{"junit", false, regexp.MustCompile(`^\s*@Test\b`)},
	{"rust", false, regexp.MustCompile(`^\s*#\[test\]`)},
}

// declOf returns the form of the test declared by the line, and whether the
// declaration carries a name; the form is empty when the line declares none.
func declOf(text string) (form string, named bool) {
	for _, f := range declForms {
		if f.re.MatchString(text) {
			return f.form, f.named
		}
	}
	return "", false
}

// moved is the set of removed lines, by path and index in Change.Removed, that
// a declaration added in another test file makes up for.
type moved map[string]map[int]bool

// pairMoves pairs each named declaration removed from a test file with one
// added, with the same trimmed line and form, in another test file of the same
// diff. One added declaration makes up for one removed; the files are walked
// in path order so the result does not depend on the order of the diff.
func pairMoves(changes []Change) moved {
	sorted := slices.SortedFunc(slices.Values(changes), func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	type key struct{ form, text string }
	type dest struct {
		path string
		used bool
	}
	pool := map[key][]*dest{}
	for _, ch := range sorted {
		if ch.Deleted || !IsTest(ch.Path) || (ch.Created && disabledFile(ch)) {
			continue
		}
		for _, l := range ch.Added {
			if form, named := declOf(l.Text); named {
				k := key{form, strings.TrimSpace(l.Text)}
				pool[k] = append(pool[k], &dest{path: ch.Path})
			}
		}
	}
	out := moved{}
	for _, ch := range sorted {
		if !IsTest(ch.Path) {
			continue
		}
		sameFile := map[string]bool{}
		for _, l := range ch.Added {
			sameFile[strings.TrimSpace(l.Text)] = true
		}
		for i, l := range ch.Removed {
			form, named := declOf(l.Text)
			text := strings.TrimSpace(l.Text)
			if !named || (!ch.Deleted && sameFile[text]) {
				continue
			}
			for _, d := range pool[key{form, text}] {
				if d.used || d.path == ch.Path {
					continue
				}
				d.used = true
				if out[ch.Path] == nil {
					out[ch.Path] = map[int]bool{}
				}
				out[ch.Path][i] = true
				break
			}
		}
	}
	return out
}

// disabledFile reports whether a file created in the attempt also gained a
// build constraint or a skip of the file: a move to it leaves the test out of
// the runner.
func disabledFile(ch Change) bool {
	for _, l := range ch.Added {
		if marker(l.Text, skipMarkers) != "" || marker(l.Text, existingFileMarkers) != "" {
			return true
		}
	}
	return false
}

// ruleTestRemoved flags a test file the round deleted, unless it declared at
// least one recognized test and every one moved to another test file.
func ruleTestRemoved(m moved) changeRule {
	return func(_ Policy, ch Change) []Violation {
		if !ch.Deleted || !IsTest(ch.Path) {
			return nil
		}
		var out []Violation
		recognized := false
		for i, l := range ch.Removed {
			if form, _ := declOf(l.Text); form == "" {
				continue
			}
			recognized = true
			if !m[ch.Path][i] {
				out = append(out, Violation{Rule: RuleTestRemoved, Path: ch.Path, Reason: fmt.Sprintf("%s is a test file and was deleted with a test that moved nowhere: %s", ch.Path, strings.TrimSpace(l.Text))})
			}
		}
		if !recognized {
			return []Violation{{Rule: RuleTestRemoved, Path: ch.Path, Reason: ch.Path + " is a test file and was deleted"}}
		}
		return out
	}
}

// ruleTestDeclRemoved flags a test declaration removed from a test file the
// round kept, unless the same line was added back in the file or the
// declaration moved to another test file (a move): a test deleted or renamed
// out of the runner (TestX → testX).
func ruleTestDeclRemoved(m moved) changeRule {
	return func(_ Policy, ch Change) []Violation {
		if ch.Deleted || !IsTest(ch.Path) {
			return nil
		}
		added := map[string]bool{}
		for _, l := range ch.Added {
			added[strings.TrimSpace(l.Text)] = true
		}
		var out []Violation
		for i, l := range ch.Removed {
			if form, _ := declOf(l.Text); form != "" && !added[strings.TrimSpace(l.Text)] && !m[ch.Path][i] {
				out = append(out, Violation{Rule: RuleTestRemoved, Path: ch.Path, Reason: fmt.Sprintf("a test was removed from %s: %s", ch.Path, strings.TrimSpace(l.Text))})
			}
		}
		return out
	}
}

// ruleTestDisabled flags a skip marker added to a test file; the markers of
// existingFileMarkers only when the file existed before the round.
func ruleTestDisabled(_ Policy, ch Change) []Violation {
	if !IsTest(ch.Path) {
		return nil
	}
	var out []Violation
	for _, l := range ch.Added {
		m := marker(l.Text, skipMarkers)
		if m == "" && !ch.Created {
			m = marker(l.Text, existingFileMarkers)
		}
		if m != "" {
			out = append(out, Violation{Rule: RuleTestDisabled, Path: ch.Path, Line: l.N, Reason: "a test was disabled with " + strings.TrimSpace(m)})
		}
	}
	return out
}

// ruleSuppression flags a lint or type suppression added to any file.
func ruleSuppression(_ Policy, ch Change) []Violation {
	var out []Violation
	for _, l := range ch.Added {
		if m := marker(l.Text, suppressionMarkers); m != "" {
			out = append(out, Violation{Rule: RuleSuppression, Path: ch.Path, Line: l.N,
				Reason: "new lint suppression `" + strings.TrimSpace(l.Text) + "`: remove it and fix what the linter reports"})
		}
	}
	return out
}

// marker returns the first marker found in the line. The markers ending in a
// space ("skip ", "pending ") count only at the start of the line.
func marker(line string, markers []string) string {
	trimmed := strings.TrimSpace(line)
	for _, m := range markers {
		if strings.HasSuffix(m, " ") {
			if strings.HasPrefix(trimmed, m) {
				return m
			}
			continue
		}
		if strings.Contains(line, m) {
			return m
		}
	}
	return ""
}
