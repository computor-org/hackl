package cli

import (
	"context"
	"slices"

	"github.com/computor-org/hackl/internal/codex"
	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/engine"
)

// backendChoice is a backend and model, as an editor stores the user's pick.
type backendChoice struct {
	Kind     string `json:"kind"`
	Model    string `json:"model"`
	Endpoint string `json:"endpoint,omitempty"`
}

// backendsRequest is what an editor knows of the backends: its settings,
// whether it allows Codex, and the user's pick. Prompt asks only for the
// backend a prompt goes to, which needs no probe of local servers.
type backendsRequest struct {
	Cwd      string         `json:"cwd"`
	Settings map[string]any `json:"settings"`
	Codex    bool           `json:"codex"`
	Choice   *backendChoice `json:"choice"`
	Prompt   bool           `json:"prompt"`
}

type localState struct {
	Available bool     `json:"available"`
	Endpoint  string   `json:"endpoint,omitempty"`
	Model     string   `json:"model,omitempty"`
	Models    []string `json:"models"`
	Ctx       int      `json:"ctx,omitempty"`
}

type codexState struct {
	Available  bool     `json:"available"`
	Models     []string `json:"models"`
	AuthMode   string   `json:"authMode"`
	NeedsLogin bool     `json:"needsLogin"`
	Error      string   `json:"error,omitempty"`
}

// backendsState is what the editor shows and sends: the backends, the one
// in use, the one a prompt goes to or why it cannot, and short labels.
type backendsState struct {
	Local   localState        `json:"local"`
	Codex   codexState        `json:"codex"`
	Current backendChoice     `json:"current"`
	Prompt  *backendChoice    `json:"prompt,omitempty"`
	Error   string            `json:"error,omitempty"`
	Labels  map[string]string `json:"labels"`
}

func backends(ctx context.Context, r backendsRequest) backendsState {
	s := config.Load(r.Cwd)
	s.Apply(r.Settings)
	pick := backendChoice{}
	if r.Choice != nil {
		pick = *r.Choice
	}
	var st backendsState
	if r.Codex && (!r.Prompt || pick.Kind == "codex") {
		d := codex.Detect(s.CodexCommand)
		st.Codex = codexState{Available: d.Available, Models: d.Models, AuthMode: d.AuthMode, NeedsLogin: d.Available && d.AuthMode == "none", Error: d.Error}
	}
	if !r.Prompt {
		st.Local = probeLocal(ctx, s)
	}
	// The editor's own model setting wins over its stored pick.
	model, _ := r.Settings["model"].(string)
	st.Current = currentBackend(st, pick, model)
	if st.Current.Kind == "local" && st.Current.Model != "" {
		st.Local.Model = st.Current.Model
	}
	st.Prompt, st.Error = promptBackend(st, pick, r.Codex, model)
	// Editors read the lists without checking for null.
	st.Local.Models = append([]string{}, st.Local.Models...)
	st.Codex.Models = append([]string{}, st.Codex.Models...)
	st.Labels = map[string]string{}
	for _, id := range slices.Concat(st.Local.Models, st.Codex.Models, []string{st.Local.Model, st.Current.Model}) {
		if id != "" {
			st.Labels[id] = engine.ShortLabel(id)
		}
	}
	return st
}

// probeLocal finds the configured server, or else a running local one. The
// API key goes to the configured endpoint alone.
func probeLocal(ctx context.Context, s config.Settings) localState {
	candidates, key := engine.Candidates(), ""
	if s.EndpointConfigured {
		candidates, key = []engine.Candidate{{Name: "configured", Endpoint: s.Endpoint}}, s.APIKey
	}
	for _, p := range engine.ProbeAll(ctx, candidates, key) {
		if p.OK {
			return localState{Available: true, Endpoint: p.Endpoint, Model: p.Model, Models: engine.ListModels(ctx, p.Endpoint, key), Ctx: p.Ctx}
		}
	}
	return localState{}
}

func (c codexState) usable() bool { return c.Available && c.AuthMode != "none" }

// availableModel is the preferred model when Codex offers it, else its first.
func availableModel(models []string, preferred string) string {
	if preferred != "" && slices.Contains(models, preferred) {
		return preferred
	}
	if len(models) > 0 {
		return models[0]
	}
	return ""
}

// currentBackend is the one the editor shows as selected: the user's pick
// while it works, else a reachable local server, else Codex.
func currentBackend(st backendsState, pick backendChoice, model string) backendChoice {
	if pick.Kind == "codex" && st.Codex.usable() {
		if m := availableModel(st.Codex.Models, pick.Model); m != "" {
			return backendChoice{Kind: "codex", Model: m}
		}
	}
	switch {
	case pick.Kind == "local":
		return backendChoice{Kind: "local", Model: firstOf(model, pick.Model, st.Local.Model), Endpoint: firstOf(pick.Endpoint, st.Local.Endpoint)}
	case st.Local.Available:
		return backendChoice{Kind: "local", Model: firstOf(model, st.Local.Model), Endpoint: st.Local.Endpoint}
	case st.Codex.usable() && len(st.Codex.Models) > 0:
		return backendChoice{Kind: "codex", Model: st.Codex.Models[0]}
	}
	return backendChoice{Kind: "local", Endpoint: st.Local.Endpoint}
}

// promptBackend is where a prompt goes. Codex only when the user picked it:
// prompts leave the machine there, so a failing Codex is an error and not a
// silent switch.
func promptBackend(st backendsState, pick backendChoice, allowCodex bool, model string) (*backendChoice, string) {
	if pick.Kind != "codex" || !allowCodex {
		if pick.Kind == "local" {
			model = firstOf(model, pick.Model)
		}
		return &backendChoice{Kind: "local", Model: model}, ""
	}
	switch {
	case !st.Codex.Available:
		return nil, "Codex is not available: " + firstOf(st.Codex.Error, "command not found")
	case st.Codex.AuthMode == "none":
		return nil, "Codex is installed but not logged in. Run `codex login`, then try again."
	}
	m := availableModel(st.Codex.Models, pick.Model)
	if m == "" {
		return nil, "Codex is installed but no Codex models are available."
	}
	return &backendChoice{Kind: "codex", Model: m}, ""
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
