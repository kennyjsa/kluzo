package glob

import "testing"

func TestMatch(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{".kluzo/**", ".kluzo/kluzo.yaml", true},
		{".kluzo/**", ".kluzo/roles/a/b.md", true},
		{".kluzo/**", ".kluzo", true},
		{".kluzo/**", "src/.kluzo/x", false},
		{"**/.env", ".env", true},
		{"**/.env", "web/app/.env", true},
		{"internal/*/x.go", "internal/a/x.go", true},
		{"internal/*/x.go", "internal/a/b/x.go", false},
		{"Makefile", "Makefile", true},
		{"Makefile", "tools/Makefile", true}, // no slash: any depth
		{".env.*", "apps/web/.env.local", true},
		{".env.*", "env.local", false},
		{"web/**/dist", "web/a/b/dist", true},
		{"./AGENTS.md", "AGENTS.md", true},
	}
	for _, tt := range tests {
		if got := Match(tt.pattern, tt.name); got != tt.want {
			t.Errorf("Match(%q, %q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}

func TestValid(t *testing.T) {
	tests := []struct {
		pattern string
		ok      bool
	}{
		{"docs/**", true},
		{"**/.env", true},
		{"a/**/b", true},
		{"docs/*.md", true},
		{"docs/[a", false},
		{"[a/docs", false},
		{"a/**/[b", false},
		{"[a", false},
		// "/" splits segments before a class is read, so "[/]" cannot span one:
		// the segment "a[" is an unclosed class and the pattern is invalid.
		{"a[/]b", false},
	}
	for _, tt := range tests {
		if got := Valid(tt.pattern) == nil; got != tt.ok {
			t.Errorf("Valid(%q) ok = %v, want %v", tt.pattern, got, tt.ok)
		}
	}
}
