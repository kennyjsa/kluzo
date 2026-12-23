package ratelimit

import (
	"net/http"
	"testing"
	"time"
)

func TestRetryAfter(t *testing.T) {
	resp := &http.Response{Header: http.Header{"Retry-After": {"3"}}}
	if got, ok := RetryAfter(resp); !ok || got != 4*time.Second {
		t.Errorf("RetryAfter = %v, %v; want 4s", got, ok)
	}
	for _, v := range []string{"", "soon"} {
		resp.Header.Set("Retry-After", v)
		if _, ok := RetryAfter(resp); ok {
			t.Errorf("RetryAfter(%q) ok, want not", v)
		}
	}
}
