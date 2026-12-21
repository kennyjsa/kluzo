package core

import (
	"fmt"
	"strings"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// StageIntegration is the stage of a failure of the rebase or of the
// freshness gates; a role or "gate" name the others.
const StageIntegration = "integration"

var (
	// errorWords mark the line of an output that says what failed.
	errorWords = []string{"--- fail", "panic:", "error", "undefined", "vet:", ".go:", "exit status", "time out", "timed out", "timeout", "deadline", "conflict", "unauthorized", "denied"}
	// tmpDirs are the temporary directories whose names change in each run.
	tmpDirs = []string{"/tmp/", "/var/tmp/", "/var/folders/", "/private/var/"}
	// idPrefixes start the ids the harness and Kluzo give to things.
	idPrefixes = []string{"req_", "msg_", "sess_", "ses_", "nd_", "ev_", "run_", "ws_", "gr_"}
	// durationUnits end a number of a duration.
	durationUnits = []string{"ns", "µs", "us", "ms", "s", "m", "h"}
)

// FirstErrorLine is the first line of an output that says what failed: the
// first one that looks like an error, or the first one that is not blank.
func FirstErrorLine(text string) string {
	first := ""
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		low := strings.ToLower(l)
		if strings.HasPrefix(low, "fail") || containsAny(low, errorWords) {
			return l
		}
		if first == "" {
			first = l
		}
	}
	return first
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// NormalizeError takes from an error line what changes between two runs of
// the same failure: temporary paths, ids, SHAs, durations and line numbers.
func NormalizeError(line string) string {
	words := strings.Fields(line)
	for i, w := range words {
		core := strings.TrimLeft(w, "([{\"'`")
		lead := w[:len(w)-len(core)]
		core = strings.TrimRight(core, ")]},;:.\"'`")
		words[i] = lead + normalizeWord(core) + w[len(lead)+len(core):]
	}
	return strings.Join(words, " ")
}

// normalizeWord replaces the part of a word that changes between runs.
func normalizeWord(w string) string {
	for _, d := range tmpDirs {
		if i := strings.Index(w, d); i >= 0 {
			return w[:i] + "<tmp>"
		}
	}
	switch {
	case isID(w):
		return "<id>"
	case isHexRun(w):
		return "<sha>"
	case isDuration(w):
		return "<dur>"
	}
	return numbersOut(w)
}

// numbersOut drops the line and column of a position ("a.go:12:3") and turns
// the other numbers into <n>.
func numbersOut(w string) string {
	var b strings.Builder
	for i := 0; i < len(w); {
		switch {
		case w[i] == ':' && i+1 < len(w) && isDigit(w[i+1]):
			i++
			for i < len(w) && isDigit(w[i]) {
				i++
			}
		case isDigit(w[i]):
			for i < len(w) && isDigit(w[i]) {
				i++
			}
			b.WriteString("<n>")
		default:
			b.WriteByte(w[i])
			i++
		}
	}
	return b.String()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHexDigit(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// isID tells a UUID, a ULID or an id with a prefix ("req_01Ab…").
func isID(w string) bool {
	for _, p := range idPrefixes {
		if strings.HasPrefix(w, p) && len(w) > len(p) {
			return allBytes(w[len(p):], isAlnum)
		}
	}
	if len(w) == 36 && w[8] == '-' && w[13] == '-' && w[18] == '-' && w[23] == '-' {
		return allBytes(strings.ReplaceAll(w, "-", ""), isHexDigit)
	}
	if len(w) == 26 && strings.ContainsAny(w, "0123456789") {
		return allBytes(w, func(c byte) bool { return strings.IndexByte("0123456789ABCDEFGHJKMNPQRSTVWXYZ", c) >= 0 })
	}
	return false
}

func isAlnum(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// allBytes tells whether every byte of s is ok.
func allBytes(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

// isHexRun tells a SHA: seven to 64 hex digits, at least one a number.
func isHexRun(w string) bool {
	if len(w) < 7 || len(w) > 64 || !strings.ContainsAny(w, "0123456789") {
		return false
	}
	return allBytes(w, func(c byte) bool { return isHexDigit(c) && (c < 'A' || c > 'F') })
}

// isDuration tells "1.2s", "30m0s", "150ms" and "1h2m3s".
func isDuration(w string) bool {
	for rest, parts := w, 0; ; parts++ {
		i := 0
		for i < len(rest) && (isDigit(rest[i]) || rest[i] == '.') {
			i++
		}
		if i == 0 {
			return false
		}
		rest = rest[i:]
		unit := ""
		for _, u := range durationUnits {
			if strings.HasPrefix(rest, u) && len(u) > len(unit) {
				unit = u
			}
		}
		if unit == "" {
			return false
		}
		if rest = rest[len(unit):]; rest == "" {
			return true
		}
	}
}

// hash32 is the 32-bit FNV-1a hash of s, in eight hex digits.
func hash32(s string) string {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h = (h ^ uint32(s[i])) * 16777619
	}
	return fmt.Sprintf("%08x", h)
}

// NewSignature is the signature of a failure: the cause, the stage (a role,
// "gate" or StageIntegration), the gate when there is one and a short hash of
// the first error line of text, normalized.
func NewSignature(cause, stage, gate, text string) *contracts.FailureSignature {
	return &contracts.FailureSignature{Cause: cause, Stage: stage, Gate: gate, Hash: hash32(NormalizeError(FirstErrorLine(text)))}
}

// gateSignature is the signature of the first failed gate.
func gateSignature(cause, stage string, failed []ports.GateResult) *contracts.FailureSignature {
	g := failed[0]
	return NewSignature(cause, stage, g.Gate, g.Summary)
}
