package cli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/computor-org/hackl/internal/acp"
	"github.com/computor-org/hackl/internal/app"
	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/engine"
	"github.com/computor-org/hackl/internal/tools"
)

// ACP serves the Agent Client Protocol on stdio.
func ACP(a Args) (int, error) {
	var lease *engine.Lease
	defer func() {
		if lease != nil {
			lease.Release()
		}
	}()
	// Editors share the managed engine with the CLI: without a configured or
	// running server, the first session takes a lease on it.
	open := func(ctx context.Context, cwd string, extra map[string]any, ask tools.Approver) (*app.App, error) {
		s := config.Load(cwd)
		for k, v := range extra {
			s.MCP[k] = v
		}
		if !s.EndpointConfigured {
			if lease == nil && engine.DetectServer(ctx) == nil {
				l, err := engine.Acquire(ctx, engine.AcquireOptions{Kind: "editor", HostCommand: HostCommand(), Log: func(t string) { fmt.Fprintln(os.Stderr, t) }})
				if err != nil {
					return nil, err
				}
				lease = l
			}
			if lease != nil && lease.Status.Endpoint != "" {
				s.Endpoint, s.EndpointConfigured = lease.Status.Endpoint, true
			}
		}
		return app.Open(ctx, app.Options{Cwd: cwd, Settings: s, Ask: ask})
	}
	if err := acp.Serve(context.Background(), os.Stdin, os.Stdout, open); err != nil {
		return 1, err
	}
	return 0, nil
}

// LSP serves inline completion on stdio.
func LSP(a Args) (int, error) { return 1, errors.New("lsp is not ported yet") }
