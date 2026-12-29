package ports

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The idempotency key of an effect is written at the end of the body it
// produced, in an HTML comment readers do not see:
//
//	<!-- kluzo:idem=KEY -->
const (
	markerOpen  = "<!-- kluzo:idem="
	markerClose = " -->"
)

var (
	markerAtEnd = regexp.MustCompile(`(?s)\s*<!-- kluzo:idem=([^\s>]+) -->\s*$`)
	validKey    = regexp.MustCompile(`^[A-Za-z0-9_.:/@+=-]{1,200}$`)
)

// CheckKey rejects keys that could break out of the HTML comment.
func CheckKey(key string) error {
	if !validKey.MatchString(key) || strings.Contains(key, "--") {
		return fmt.Errorf("idempotency key %q must be 1-200 characters of [A-Za-z0-9_.:/@+=-] without \"--\": %w", key, ErrInvalid)
	}
	return nil
}

// WithMarker appends the marker of key to body.
func WithMarker(body, key string) string {
	m := markerOpen + key + markerClose
	if body == "" {
		return m
	}
	return body + "\n\n" + m
}

// SplitMarker returns the body without its trailing marker, and the key the
// marker carried ("" when there is none).
func SplitMarker(body string) (clean, key string) {
	m := markerAtEnd.FindStringSubmatchIndex(body)
	if m == nil {
		return body, ""
	}
	return body[:m[0]], body[m[2]:m[3]]
}

// IsStateLabel reports whether label is one of the orch/* labels the Kluzo owns.
func IsStateLabel(label string) bool { return strings.HasPrefix(label, StateLabelPrefix) }

// ParseCursor reads a cursor that is a non-negative number; empty is zero.
func ParseCursor(c string) (int64, error) {
	if c == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(c, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("cursor %q: %w", c, ErrInvalid)
	}
	return n, nil
}
