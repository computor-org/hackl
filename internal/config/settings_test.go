package config

import "testing"

// Agent turns need the model to think, at medium effort and uncapped, unless
// the user says otherwise.
func TestThinkingIsOnUnlessSwitchedOff(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HACKL_ENABLE_THINKING", "")
	if s := Load(t.TempDir()); !s.EnableThinking || s.ReasoningBudget != -1 || s.ReasoningEffort != "medium" {
		t.Fatalf("default thinking %v, budget %d, effort %q", s.EnableThinking, s.ReasoningBudget, s.ReasoningEffort)
	}
	t.Setenv("HACKL_ENABLE_THINKING", "0")
	if Load(t.TempDir()).EnableThinking {
		t.Fatal("HACKL_ENABLE_THINKING=0 left thinking on")
	}
}
