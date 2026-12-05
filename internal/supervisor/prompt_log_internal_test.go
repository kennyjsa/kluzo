package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/prompt"
)

// A harness run keeps its own prompt log: the next run of the session does not
// overwrite it (prompt.md#manifesto-da-sessão).
func TestWritePromptKeepsOneLogPerRun(t *testing.T) {
	s := &Supervisor{}
	s.cfg.Dir = t.TempDir()
	for run, task := range []string{"first task", "reduced task"} {
		if err := s.writePrompt("ss_1", run+1, prompt.Prompt{Protocol: "protocol", Task: task}); err != nil {
			t.Fatal(err)
		}
	}
	for run, want := range []string{"first task", "reduced task"} {
		b, err := os.ReadFile(filepath.Join(s.layout().SessionLogs(), "ss_1."+string(rune('1'+run))+".prompt.md"))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("log of run %d: %q, %v", run+1, b, err)
		}
	}
}
