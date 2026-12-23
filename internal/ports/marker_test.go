package ports_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/ports"
)

func TestMarkers(t *testing.T) {
	body := ports.WithMarker("hello\n\nworld", "ef_1/comment")
	clean, key := ports.SplitMarker(body)
	if clean != "hello\n\nworld" || key != "ef_1/comment" {
		t.Errorf("split = %q, %q", clean, key)
	}
	if clean, key := ports.SplitMarker(ports.WithMarker("", "k")); clean != "" || key != "k" {
		t.Errorf("empty body: %q, %q", clean, key)
	}
	if clean, key := ports.SplitMarker("no marker <!-- kluzo:idem=k --> in the middle\nand more"); key != "" || !strings.Contains(clean, "more") {
		t.Errorf("a marker that is not last is plain text: %q, %q", clean, key)
	}
	for _, bad := range []string{"", "a b", "a-->b", "a--b", "x\ny", strings.Repeat("a", 201)} {
		if err := ports.CheckKey(bad); !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("ports.CheckKey(%q) = %v, want ErrInvalid", bad, err)
		}
	}
}
