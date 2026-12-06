package guard

import (
	"slices"
	"strings"
	"testing"
)

// Each recognized declaration has a form (ADR 0027).
func TestDeclOf(t *testing.T) {
	for _, tt := range []struct {
		line  string
		form  string
		named bool
	}{
		{"func TestX(t *testing.T) {", "go-test", true},
		{"func BenchmarkX(b *testing.B) {", "go-bench", true},
		{"func FuzzX(f *testing.F) {", "go-fuzz", true},
		{"func ExampleX() {", "go-example", true},
		{"def test_x(client):", "py-test", true},
		{"  it('lists', () => {", "js-case", true},
		{"  test(\"lists\", () => {", "js-case", true},
		{"describe('agenda', () => {", "js-group", true},
		{"context(`agenda`, () => {", "js-group", true},
		{"  @Test", "junit", false},
		{"  #[test]", "rust", false},
		{"func helper() {}", "", false},
		{"func testX(t *testing.T) {", "", false},
	} {
		t.Run(tt.line, func(t *testing.T) {
			form, named := declOf(tt.line)
			if form != tt.form || named != tt.named {
				t.Errorf("declOf = %q, %v; want %q, %v", form, named, tt.form, tt.named)
			}
		})
	}
}

func file(path string, removed, add []string) Change {
	return Change{Path: path, Removed: added(removed...), Added: added(add...)}
}

// A test moved to another test file (ADR 0027, case 1), by table.
func TestTestMovedBetweenFiles(t *testing.T) {
	fn := "func TestX(t *testing.T) {"
	deleted := func(path string, lines ...string) Change {
		return Change{Path: path, Deleted: true, Removed: added(lines...)}
	}
	for _, tt := range []struct {
		name    string
		changes []Change
		want    []string // path: reason fragment
	}{
		{"moved to an existing test file", []Change{file("a_test.go", []string{fn}, nil), file("b_test.go", nil, []string{"  " + fn + "  "})}, nil},
		{"moved to a test file created in the attempt", []Change{file("a_test.go", []string{fn}, nil), {Path: "b_test.go", Created: true, Added: added("package b", fn)}}, nil},
		{"destination listed first", []Change{file("b_test.go", nil, []string{fn}), file("a_test.go", []string{fn}, nil)}, nil},
		{"one added makes up for one removed", []Change{file("a_test.go", []string{fn}, nil), file("b_test.go", []string{fn}, nil), file("c_test.go", nil, []string{fn})}, []string{"b_test.go: a test was removed"}},
		{"JS case moved", []Change{file("a.test.js", []string{"it('x', () => {"}, nil), file("b.test.js", nil, []string{"it('x', () => {"})}, nil},
		{"@Test elsewhere", []Change{file("ATest.java", []string{"@Test"}, nil), file("BTest.java", nil, []string{"@Test"})}, []string{"ATest.java: a test was removed"}},
		{"#[test] elsewhere", []Change{file("tests/a.rs", []string{"#[test]"}, nil), file("tests/b.rs", nil, []string{"#[test]"})}, []string{"tests/a.rs: a test was removed"}},
		{"Test to Benchmark", []Change{file("a_test.go", []string{fn}, nil), file("b_test.go", nil, []string{"func BenchmarkX(t *testing.T) {"})}, []string{"a_test.go: a test was removed"}},
		{"it to describe", []Change{file("a.test.js", []string{"it('x', () => {"}, nil), file("b.test.js", nil, []string{"describe('x', () => {"})}, []string{"a.test.js: a test was removed"}},
		{"destination is no test file", []Change{file("a_test.go", []string{fn}, nil), file("b.go", nil, []string{fn})}, []string{"a_test.go: a test was removed"}},
		{"new destination with a build constraint", []Change{file("a_test.go", []string{fn}, nil), {Path: "b_test.go", Created: true, Added: added("//go:build integration", fn)}}, []string{"a_test.go: a test was removed"}},
		{"new destination with a skip", []Change{file("a_test.go", []string{fn}, nil), {Path: "b_test.go", Created: true, Added: added(fn, "\tt.Skip()")}}, []string{"a_test.go: a test was removed", "b_test.go: a test was disabled"}},
		{"deleted file, all paired", []Change{deleted("a_test.go", "package a", fn), file("b_test.go", nil, []string{fn})}, nil},
		{"deleted file, one unpaired", []Change{deleted("a_test.go", fn, "func TestY(t *testing.T) {"), file("b_test.go", nil, []string{fn})}, []string{"a_test.go: a_test.go is a test file and was deleted with a test that moved nowhere: func TestY"}},
		{"deleted file with a marker", []Change{deleted("ATest.java", "@Test"), file("BTest.java", nil, []string{"@Test"})}, []string{"ATest.java: ATest.java is a test file and was deleted with a test"}},
		{"deleted file, no recognized declaration", []Change{deleted("a_test.go", "package a")}, []string{"a_test.go: a_test.go is a test file and was deleted"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, v := range policy.CheckChanges(tt.changes) {
				got = append(got, v.Path+": "+v.Reason)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("violations = %q, want %q", got, tt.want)
			}
			for i := range got {
				if !strings.HasPrefix(got[i], tt.want[i]) {
					t.Errorf("violation %d = %q, want prefix %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// The result does not depend on the order of the diff.
func TestPairMovesOrderIndependent(t *testing.T) {
	fn := "func TestX(t *testing.T) {"
	a := []Change{file("a_test.go", []string{fn}, nil), file("b_test.go", []string{fn}, nil), file("c_test.go", nil, []string{fn})}
	b := []Change{a[2], a[1], a[0]}
	if !slices.Equal(violationPaths(a), violationPaths(b)) {
		t.Errorf("%v != %v", violationPaths(a), violationPaths(b))
	}
}

func violationPaths(cs []Change) []string {
	var out []string
	for _, v := range policy.CheckChanges(cs) {
		out = append(out, v.Path)
	}
	slices.Sort(out)
	return out
}
