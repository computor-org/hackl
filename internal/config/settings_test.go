package config

import "testing"

// Agent turns need the model to think, so it does unless the user says no.
func TestThinkingIsOnUnlessSwitchedOff(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HACKL_ENABLE_THINKING", "")
	if s := Load(t.TempDir()); !s.EnableThinking || s.ReasoningBudget != 4096 {
		t.Fatalf("default thinking %v, budget %d", s.EnableThinking, s.ReasoningBudget)
	}
	t.Setenv("HACKL_ENABLE_THINKING", "0")
	if Load(t.TempDir()).EnableThinking {
		t.Fatal("HACKL_ENABLE_THINKING=0 left thinking on")
	}
}
