// Package ratelimit holds what the HTTP adapters share to wait out a refusal
// for rate limiting.
package ratelimit

import (
	"net/http"
	"strconv"
	"time"
)

// Pad is added to every wait the server asks for.
const Pad = time.Second

// RetryAfter returns how long the Retry-After header of resp asks to wait,
// plus Pad. ok is false when the header is absent or not a number of seconds.
func RetryAfter(resp *http.Response) (wait time.Duration, ok bool) {
	sec, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil {
		return 0, false
	}
	return time.Duration(sec)*time.Second + Pad, true
}
