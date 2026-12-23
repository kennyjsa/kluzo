package config

import "testing"

func TestFreeModel(t *testing.T) {
	for model, want := range map[string]bool{
		"openrouter/qwen/qwen3-coder:free": true, "opencode/big-pickle-free": true,
		"openrouter/anthropic/claude-sonnet-4.5": false, "openrouter/freebird/pro": false,
	} {
		if got := FreeModel(model); got != want {
			t.Errorf("FreeModel(%q) = %t, want %t", model, got, want)
		}
	}
}
