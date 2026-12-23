package gitlab

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/kennyjsa/kluzo/internal/platform/clock"
)

const (
	maxRateLimitRetries = 3
	// A refusal without a reset time asks for a pause of at least this.
	rateLimitPad = time.Second
)

// rateLimiter is an http.RoundTripper that respects GitLab's rate limits: a
// request refused with 429 is repeated after the time GitLab asks for
// (Retry-After, or RateLimit-Reset, a Unix time). It gives up, returning the
// refusal, when the wait would exceed maxWait.
type rateLimiter struct {
	base    http.RoundTripper
	clock   clock.Clock
	sleep   func(ctx context.Context, d time.Duration) error
	maxWait time.Duration
	log     *slog.Logger
}

// RoundTrip implements http.RoundTripper.
func (r *rateLimiter) RoundTrip(req *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := r.base.RoundTrip(req)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests {
			return resp, err
		}
		wait := r.waitFor(resp)
		if attempt >= maxRateLimitRetries || wait > r.maxWait {
			return resp, nil
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		r.log.Info("gitlab rate limit: waiting", "wait", wait.String())
		if err := r.sleep(req.Context(), wait); err != nil {
			return nil, err
		}
	}
}

// waitFor is how long GitLab asks to wait before the request is repeated.
func (r *rateLimiter) waitFor(resp *http.Response) time.Duration {
	if sec, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		return time.Duration(sec)*time.Second + rateLimitPad
	}
	if sec, err := strconv.ParseInt(resp.Header.Get("RateLimit-Reset"), 10, 64); err == nil {
		return max(time.Unix(sec, 0).Sub(r.clock.Now()), 0) + rateLimitPad
	}
	return rateLimitPad
}
