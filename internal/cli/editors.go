package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/computor-org/hackl/internal/acp"
	"github.com/computor-org/hackl/internal/app"
	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/codex"
	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/engine"
	"github.com/computor-org/hackl/internal/fim"
	"github.com/computor-org/hackl/internal/lsp"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/targets"
)

// ACP serves the Agent Client Protocol on stdio.
// editorLease is this process's hold on the managed engine, shared by its
// sessions and the engine panel.
var (
	leaseMu     sync.Mutex
	editorLease *engine.Lease
)

func ACP(a Args) (int, error) {
	defer func() {
		leaseMu.Lock()
		if editorLease != nil {
			editorLease.Release()
		}
		leaseMu.Unlock()
	}()
	// Editors share the managed engine with the CLI: without a configured or
	// running server, the first session takes a lease on it.
	open := func(ctx context.Context, r acp.OpenRequest) (*app.App, error) {
		s := config.Load(r.Cwd)
		s.Apply(r.Settings)
		for k, v := range r.MCP {
			s.MCP[k] = v
		}
		if r.Model != "" {
			s.Model = r.Model
			s.CodexModel = r.Model
		}
		if !r.Codex && !s.EndpointConfigured {
			leaseMu.Lock()
			if editorLease == nil && engine.DetectServer(ctx) == nil {
				l, err := engine.Acquire(ctx, engine.AcquireOptions{Kind: "editor", HostCommand: HostCommand(), Log: func(t string) { fmt.Fprintln(os.Stderr, t) }})
				if err != nil {
					leaseMu.Unlock()
					return nil, err
				}
				editorLease = l
			}
			if editorLease != nil && editorLease.Status.Endpoint != "" {
				s.Endpoint, s.EndpointConfigured = editorLease.Status.Endpoint, true
			}
			leaseMu.Unlock()
		}
		return app.Open(ctx, app.Options{Cwd: r.Cwd, Settings: s, Codex: r.Codex, Ask: r.Ask})
	}
	if err := acp.Serve(context.Background(), os.Stdin, os.Stdout, open, editorMethods); err != nil {
		return 1, err
	}
	return 0, nil
}

// editorMethods are Hackl's own ACP methods for the engine panel, the
// backend picker and the MCP status.
func editorMethods(ctx context.Context, method string, params json.RawMessage, notify func(string, any)) (any, bool, error) {
	var p struct {
		Alias, Key, Value, Command, Endpoint, APIKey string
		Cwd, Kind, Rev                               string
	}
	json.Unmarshal(params, &p)
	m := &engine.Manager{}
	switch method {
	case "_hackl/engine/status":
		st := engine.QuerySession(ctx)
		if st == nil {
			s := m.Status(ctx)
			st = &engine.SessionStatus{State: s.State, Endpoint: s.Endpoint, Model: s.Model, PID: s.PID}
		}
		return st, true, nil
	case "_hackl/engine/models":
		return map[string]any{"models": m.Models(), "recommended": m.Recommend().Primary.Alias, "selected": m.Config().Model}, true, nil
	case "_hackl/engine/doctor":
		return m.Doctor(ctx), true, nil
	case "_hackl/engine/set":
		var setErr error
		c, err := m.SetConfig(func(c *engine.Config) { _, setErr = c.Set(p.Key, p.Value) })
		if setErr != nil {
			return nil, true, setErr
		}
		return c, true, err
	case "_hackl/engine/pull":
		path, err := m.Pull(ctx, p.Alias, func(t string) { notify("_hackl/engine/log", map[string]any{"text": t}) })
		return map[string]any{"path": path}, true, err
	case "_hackl/engine/acquire":
		leaseMu.Lock()
		defer leaseMu.Unlock()
		if editorLease == nil {
			l, err := engine.Acquire(ctx, engine.AcquireOptions{Kind: "editor", HostCommand: HostCommand(),
				Log: func(t string) { notify("_hackl/engine/log", map[string]any{"text": t}) }})
			if err != nil {
				return nil, true, err
			}
			editorLease = l
		}
		return editorLease.Status, true, nil
	case "_hackl/engine/release":
		leaseMu.Lock()
		defer leaseMu.Unlock()
		if editorLease != nil {
			editorLease.Release()
			editorLease = nil
		}
		return map[string]any{}, true, nil
	case "_hackl/codex/detect":
		return codex.Detect(p.Command), true, nil
	case "_hackl/servers/probe":
		candidates := engine.Candidates()
		if p.Endpoint != "" {
			candidates = []engine.Candidate{{Name: "configured", Endpoint: p.Endpoint}}
		}
		return engine.ProbeAll(ctx, candidates, p.APIKey), true, nil
	case "_hackl/servers/models":
		return engine.ListModels(ctx, p.Endpoint, p.APIKey), true, nil
	case "_hackl/targets":
		t, err := gitTarget(p.Cwd, p.Kind, p.Rev)
		if err != nil {
			return map[string]any{"error": err.Error()}, true, nil
		}
		return t, true, nil
	case "_hackl/endpoint":
		// The editor gates prompts to a non-local endpoint on the user's trust
		// and keys that trust by this form.
		endpoint := chat.NormalizeEndpoint(p.Endpoint)
		return map[string]any{"endpoint": endpoint, "nonLocal": engine.NonLocal(endpoint)}, true, nil
	}
	return nil, false, nil
}

// gitTarget is the staged changes or a commit, HEAD unless rev names one.
func gitTarget(cwd, kind, rev string) (prompt.Target, error) {
	switch {
	case !filepath.IsAbs(cwd):
		return prompt.Target{}, errors.New("No workspace folder open.")
	case kind == "staged":
		return targets.Staged(cwd)
	case kind == "commit":
		return targets.Commit(cwd, cmp.Or(rev, "HEAD"))
	}
	return prompt.Target{}, fmt.Errorf("unknown target kind %q", kind)
}

// LSP serves inline completion on stdio.
func LSP(a Args) (int, error) {
	var lease *engine.Lease
	defer func() {
		if lease != nil {
			lease.Release()
		}
	}()
	cwd, _ := os.Getwd()
	target := func(ctx context.Context, endpoint, model string, progress func(string)) (string, string, string, error) {
		s := config.Load(cwd)
		key := s.APIKey
		if endpoint != "" {
			// The chat key is not sent to a separate FIM server.
			if fim.Root(endpoint) != fim.Root(chat.NormalizeEndpoint(s.Endpoint)) {
				key = ""
			}
			s.Endpoint, s.EndpointConfigured, s.Model = endpoint, true, model
		} else if !s.EndpointConfigured {
			// The server found here, such as the one `hackl serve` started on
			// its own port, is the target with the model it lists.
			if d := engine.DetectServer(ctx); d != nil {
				s.Endpoint, s.EndpointConfigured = d.Endpoint, true
				if s.Model == "" {
					s.Model = d.Model
				}
			} else {
				l, err := engine.Acquire(ctx, engine.AcquireOptions{Kind: "editor", HostCommand: HostCommand(), Log: progress})
				if err != nil {
					return "", "", "", err
				}
				lease = l
				s.Endpoint, s.EndpointConfigured = l.Status.Endpoint, l.Status.Endpoint != ""
				if s.Model == "" {
					s.Model = l.Status.Model
				}
			}
		}
		t, err := engine.ResolveTarget(ctx, s.Endpoint, s.EndpointConfigured, s.Model, key, nil)
		if err != nil {
			return "", "", "", err
		}
		if t.Model == engine.DefaultChatModel {
			t.Model = ""
		}
		return t.Endpoint, t.Model, key, nil
	}
	if err := lsp.Serve(context.Background(), os.Stdin, os.Stdout, target); err != nil {
		return 1, err
	}
	return 0, nil
}
