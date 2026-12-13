package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

var loggedIn = codexState{Available: true, AuthMode: "chatgpt", Models: []string{"gpt-5.4", "gpt-5.4-mini"}}

func TestTheCurrentBackendIsThePickWhileItWorks(t *testing.T) {
	local := localState{Available: true, Endpoint: "http://127.0.0.1:8080/v1", Model: "qwen"}
	for _, c := range []struct {
		name  string
		st    backendsState
		pick  backendChoice
		model string
		want  backendChoice
	}{
		{"codex pick", backendsState{Local: local, Codex: loggedIn}, backendChoice{Kind: "codex", Model: "gpt-5.4-mini"}, "", backendChoice{Kind: "codex", Model: "gpt-5.4-mini"}},
		{"unknown codex model", backendsState{Codex: loggedIn}, backendChoice{Kind: "codex", Model: "old"}, "", backendChoice{Kind: "codex", Model: "gpt-5.4"}},
		{"codex logged out", backendsState{Local: local, Codex: codexState{Available: true, AuthMode: "none"}}, backendChoice{Kind: "codex", Model: "gpt-5.4"}, "", backendChoice{Kind: "local", Model: "qwen", Endpoint: local.Endpoint}},
		{"setting over pick", backendsState{Local: local}, backendChoice{Kind: "local", Model: "picked"}, "set", backendChoice{Kind: "local", Model: "set", Endpoint: local.Endpoint}},
		{"no pick, no server", backendsState{Codex: loggedIn}, backendChoice{}, "", backendChoice{Kind: "codex", Model: "gpt-5.4"}},
		{"nothing", backendsState{}, backendChoice{}, "", backendChoice{Kind: "local"}},
	} {
		if got := currentBackend(c.st, c.pick, c.model); got != c.want {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

// Without the user's pick a prompt never goes to Codex, even when the UI
// shows Codex for lack of a local server.
func TestPromptsGoToCodexOnlyWhenPicked(t *testing.T) {
	if p, err := promptBackend(backendsState{Codex: loggedIn}, backendChoice{}, true, ""); err != "" || p.Kind != "local" {
		t.Errorf("no pick: %+v %q", p, err)
	}
	if p, _ := promptBackend(backendsState{Codex: loggedIn}, backendChoice{Kind: "codex", Model: "gpt-5.4"}, false, ""); p.Kind != "local" {
		t.Errorf("codex disabled: %+v", p)
	}
	if _, err := promptBackend(backendsState{Codex: codexState{Available: true, AuthMode: "none"}}, backendChoice{Kind: "codex"}, true, ""); err == "" {
		t.Error("logged-out Codex gave a backend")
	}
	if p, err := promptBackend(backendsState{Codex: loggedIn}, backendChoice{Kind: "codex", Model: "gpt-5.4-mini"}, true, ""); err != "" || *p != (backendChoice{Kind: "codex", Model: "gpt-5.4-mini"}) {
		t.Errorf("%+v %q", p, err)
	}
	if p, _ := promptBackend(backendsState{}, backendChoice{Kind: "local", Model: "picked"}, true, ""); p.Model != "picked" {
		t.Errorf("local pick: %+v", p)
	}
}

func TestBackendsProbeTheConfiguredServerAndLabelItsModels(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"unsloth/qwen3.8:27b@128k"},{"id":"qwen/qwen3-coder-next:80b-a3b-q4km"}]}`)
	}))
	defer srv.Close()
	st := backends(context.Background(), backendsRequest{Settings: map[string]any{"endpoint": srv.URL}})
	if !st.Local.Available || len(st.Local.Models) != 2 || st.Current.Kind != "local" || st.Prompt == nil || st.Prompt.Kind != "local" {
		t.Fatalf("%+v", st)
	}
	if st.Labels["unsloth/qwen3.8:27b@128k"] != "qwen3.8:27b" || st.Labels["qwen/qwen3-coder-next:80b-a3b-q4km"] != "qwen3-coder-next" {
		t.Errorf("%v", st.Labels)
	}
}
