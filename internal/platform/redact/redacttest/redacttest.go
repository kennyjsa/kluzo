// Package redacttest checks that an error exposes no secret, for the tests of
// every adapter that holds a credential.
package redacttest

import (
	"errors"
	"fmt"
	"strings"
)

// Leaks reports every layer of err (its message, the message of the error
// wrapped around it again, and every error reachable through Unwrap) that
// contains one of the secrets.
func Leaks(err error, secrets []string) []string {
	var found []string
	check := func(layer string, e error) {
		for _, s := range secrets {
			if strings.Contains(e.Error(), s) {
				found = append(found, layer+" has "+s[:min(len(s), 12)]+"...")
			}
		}
	}
	check("error", err)
	check("wrapped again", fmt.Errorf("supervisor: %w", err))
	check("joined", errors.Join(errors.New("other"), fmt.Errorf("again: %w", err)))
	for e, i := err, 0; e != nil; e, i = errors.Unwrap(e), i+1 {
		check(fmt.Sprintf("unwrap level %d", i), e)
	}
	return found
}
