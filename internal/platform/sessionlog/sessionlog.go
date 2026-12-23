// Package sessionlog opens the raw log of a harness session.
package sessionlog

import (
	"fmt"
	"os"
	"path/filepath"
)

// Open opens, creating it and the directory, the 0600 log <dir>/<sessionID>.jsonl
// of a session, for appending.
func Open(dir, sessionID string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create the session log dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, sessionID+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the session log: %w", err)
	}
	return f, nil
}
