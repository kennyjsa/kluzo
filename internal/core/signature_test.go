package core

import "testing"

func TestNormalizeErrorLine(t *testing.T) {
	tests := []struct {
		name, text, want string
	}{
		{"go test fail", "ok  \tpkg/a\t0.3s\n--- FAIL: TestX (0.12s)\n    x_test.go:42: got 3", "--- FAIL: TestX (<dur>)"},
		{"go test build", "# pkg/a\n/tmp/go-build123/b001/x.go:12:5: undefined: foo", "<tmp>: undefined: foo"},
		{"go test panic", "panic: runtime error: index out of range [3] with length 2", "panic: runtime error: index out of range [<n>] with length <n>"},
		{"go vet", "# pkg/a\nvet: internal/x/y.go:17:2: unreachable code", "vet: internal/x/y.go: unreachable code"},
		{"go vet printf", "internal/x/y.go:17:2: fmt.Printf format %d has arg s of wrong type string", "internal/x/y.go: fmt.Printf format %d has arg s of wrong type string"},
		{"golangci-lint", "internal/x/y.go:45:2: Error return value is not checked (errcheck)", "internal/x/y.go: Error return value is not checked (errcheck)"},
		{"golangci-lint sha", "level=error msg=\"typechecking failed at 7c0e0f2\"", "level=error msg=\"typechecking failed at <sha>\""},
		{"session error", "implementer session failed: request req_01AbCdEf failed with status 529 after 1m30s", "implementer session failed: request <id> failed with status <n> after <dur>"},
		{"session ulid", "no result for 01HZX3K9V4Q8R2T6M5N7P0WYAB", "no result for <id>"},
		{"timeout", "context deadline exceeded after 30m0s", "context deadline exceeded after <dur>"},
		{"timeout tmp", "timed out waiting for /tmp/kluzo-1234/sock", "timed out waiting for <tmp>"},
		{"blank first", "\n  \nplain failure 7", "plain failure <n>"},
		{"empty", "", ""},
		{"uuid and sha", "session 123e4567-e89b-12d3-a456-426614174000 at deadbeef1 failed", "session <id> at <sha> failed"},
		{"words are kept", "defaced the cafe bad", "defaced the cafe bad"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeError(FirstErrorLine(tt.text)); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSignatureIgnoresWhatVaries(t *testing.T) {
	a := NewSignature("gate_failed", "gate", "lint", "x/y.go:45:2: boom at 7c0e0f2 (1.2s)")
	b := NewSignature("gate_failed", "gate", "lint", "x/y.go:99:7: boom at 29efcb0 (3.4s)")
	c := NewSignature("gate_failed", "gate", "lint", "x/y.go:45:2: other")
	if *a != *b {
		t.Fatalf("same failure, different signatures: %+v %+v", a, b)
	}
	if a.Hash == c.Hash || len(a.Hash) != 8 {
		t.Fatalf("hashes %q %q", a.Hash, c.Hash)
	}
	if a.Cause != "gate_failed" || a.Stage != "gate" || a.Gate != "lint" {
		t.Fatalf("fields: %+v", a)
	}
}
