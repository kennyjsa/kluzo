package supervisor

import (
	"testing"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
)

// named is a fake runtime of another harness.
type named struct {
	*fakes.Runtime
	name string
}

func (n named) Name() string { return n.name }

// A role runs on the runtime of its harness; after switch_model it runs on the
// harness of its fallback, so a node that failed on opencode retries on
// claude-code (AC4).
func TestRuntimeForFollowsTheHarnessAndTheFallback(t *testing.T) {
	cc := named{fakes.NewRuntime(), "claude-code"}
	oc := named{fakes.NewRuntime(), "opencode"}
	s := &Supervisor{
		d:   Deps{Runtime: cc, Others: map[string]ports.Runtime{"opencode": oc}},
		cfg: Config{Project: &config.Project{Config: config.Config{Defaults: config.Defaults{Harness: config.ClaudeCode}}}},
	}
	free := &config.Role{Name: "implementer", Harness: config.OpenCode, Fallback: config.Fallback{Harness: config.ClaudeCode, Model: "sonnet"}}
	plain := &config.Role{Name: "reviewer"}
	stay := &config.Role{Name: "triager", Harness: config.OpenCode, Fallback: config.Fallback{Model: "other/model"}}
	switched := func(role string) core.Run { return core.Run{Switched: &core.ModelSwitch{Role: role}} }
	for _, c := range []struct {
		name string
		role *config.Role
		run  core.Run
		want string
	}{
		{"its own harness", free, core.Run{}, "opencode"},
		{"the project default", plain, core.Run{}, "claude-code"},
		{"the fallback harness after a switch", free, switched("implementer"), "claude-code"},
		{"a switch of another role changes nothing", free, switched("reviewer"), "opencode"},
		{"a fallback without harness keeps the role's", stay, switched("triager"), "opencode"},
	} {
		if got := s.runtimeFor(c.role, c.run).Name(); got != c.want {
			t.Errorf("%s: runtime = %s, want %s", c.name, got, c.want)
		}
	}
}
