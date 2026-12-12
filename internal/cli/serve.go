package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/app"
	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/engine"
	"github.com/computor-org/hackl/internal/server"
	"github.com/computor-org/hackl/internal/tools"
)

// Downloading llama.cpp or a model is consent given to `hackl models
// install`, never to `hackl serve`.
const noEngineHint = "hackl serve downloads nothing. Point it at a running server with\n" +
	"  HACKL_ENDPOINT=http://host:port/v1 hackl serve\n" +
	"or download a managed model first with `hackl models install <model>`."

// Serve runs the web UI against a configured endpoint or the managed engine.
func Serve(a Args) (int, error) {
	ctx := context.Background()
	cwd, _ := os.Getwd()
	if a.Cwd != "" {
		cwd, _ = filepath.Abs(a.Cwd)
	}
	s := config.Load(cwd)
	if a.Endpoint != "" {
		s.Endpoint, s.EndpointConfigured = a.Endpoint, true
	}
	if a.Model != "" {
		s.Model = a.Model
	}
	if a.APIKey != "" {
		s.APIKey = a.APIKey
	}
	if !s.EndpointConfigured {
		log := func(t string) { fmt.Println(t) }
		lease, _ := engine.Acquire(ctx, engine.AcquireOptions{Kind: "serve", Alias: a.EngineArg, Log: log})
		var host *engine.Host
		if lease != nil && a.AllowRemote {
			lease.Release()
			return 1, errors.New("--allow-remote cannot change an engine already owned by another client")
		}
		if lease == nil {
			host = &engine.Host{Mode: "foreground", AllowRemote: a.AllowRemote}
			ok, err := host.Listen(ctx, a.EngineArg, log)
			if err != nil {
				// The hint answers a missing download, not a server that failed.
				if strings.Contains(err.Error(), "not downloaded") || strings.Contains(err.Error(), "not installed") || strings.Contains(err.Error(), "already owns") {
					return 1, fmt.Errorf("%s\n%s", err, noEngineHint)
				}
				return 1, err
			}
			if !ok {
				host = nil
				if lease, err = engine.Acquire(ctx, engine.AcquireOptions{Kind: "serve", Alias: a.EngineArg, Log: log}); err != nil {
					return 1, err
				}
			}
		}
		defer func() {
			if lease != nil {
				lease.Release()
			}
			if host != nil {
				host.Close()
			}
		}()
		var st engine.SessionStatus
		if lease != nil {
			st = lease.Status
		} else {
			st = host.Status(ctx)
		}
		if st.Endpoint == "" {
			return 1, fmt.Errorf("local engine started without an endpoint\n%s", noEngineHint)
		}
		s.Endpoint, s.EndpointConfigured, s.Model = st.Endpoint, true, st.Model
	}
	ap, err := app.Open(ctx, app.Options{Cwd: cwd, Settings: s})
	if err != nil {
		return 1, err
	}
	defer ap.Close()
	base := ap.Session
	srv, err := server.Start(server.Options{Host: a.Host, Port: a.Port, Token: a.Token, AllowYolo: a.AllowYolo, Endpoint: ap.Endpoint, Model: ap.Model,
		NewSession: func(ask tools.Approver) *agent.Session {
			s := *base
			s.Ask = ask
			return &s
		}})
	if err != nil {
		return 1, err
	}
	defer srv.Close()
	fmt.Printf("Hackl WebUI: %s\nendpoint: %s\nmodel: %s\nPress Ctrl+C to stop.\n", srv.URL, ap.Endpoint, ap.Model)
	if a.Open {
		openBrowser(srv.URL)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, termSignal)
	<-sig
	return 0, nil
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", "", strings.ReplaceAll(url, "&", "^&"))
	default:
		cmd = exec.Command("xdg-open", url)
	}
	cmd.Start()
}
