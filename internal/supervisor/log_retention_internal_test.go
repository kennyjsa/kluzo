package supervisor

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/platform/clock"
)

// retention.logs compresses the logs older than half the term and removes
// those older than the term, compressed or not; 0d turns it off, empty is
// 90d, and state.db is never touched (ADR 0025).
func TestPruneLogsByAge(t *testing.T) {
	clk := clock.NewManual(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	day := 24 * time.Hour
	files := map[string]int{ // path under the workspace -> age in days
		"logs/sessions/recent.log":    5,
		"logs/sessions/half.log":      50,
		"logs/gates/old.log":          100,
		"logs/gates/half.log.gz":      50,
		"logs/sessions/old.log.gz":    100,
		"logs/sessions/a.1.prompt.md": 60,
		"logs/sessions/mid.log":       20,
		"state.db":                    400,
	}
	for _, c := range []struct {
		name, retention string
		want            []string
	}{
		{"30d", "30d", []string{"state.db", "logs/sessions/recent.log", "logs/sessions/mid.log.gz"}},
		{"default", "", []string{"state.db", "logs/sessions/recent.log", "logs/sessions/mid.log", "logs/sessions/half.log.gz", "logs/gates/half.log.gz", "logs/sessions/a.1.prompt.md.gz"}},
		{"off", "0d", []string{"state.db", "logs/sessions/recent.log", "logs/sessions/mid.log", "logs/sessions/half.log", "logs/gates/old.log", "logs/gates/half.log.gz", "logs/sessions/old.log.gz", "logs/sessions/a.1.prompt.md"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for rel, age := range files {
				p := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("log\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				mod := clk.Now().Add(-time.Duration(age) * day)
				if err := os.Chtimes(p, mod, mod); err != nil {
					t.Fatal(err)
				}
			}
			l := Layout{Dir: dir}
			if err := pruneLogs(c.retention, clk.Now(), l.SessionLogs(), l.GateLogs()); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range []string{dir, l.SessionLogs(), l.GateLogs()} {
				es, _ := os.ReadDir(d)
				for _, e := range es {
					if !e.IsDir() {
						rel, _ := filepath.Rel(dir, filepath.Join(d, e.Name()))
						got = append(got, rel)
					}
				}
			}
			if len(got) != len(c.want) {
				t.Fatalf("left %v, want %v", got, c.want)
			}
			for _, w := range c.want {
				if _, err := os.Stat(filepath.Join(dir, w)); err != nil {
					t.Errorf("%s: %v (left %v)", w, err, got)
				}
			}
		})
	}
}
