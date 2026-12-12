package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/computor-org/hackl/internal/config"
)

// State is the running managed server, kept in the state folder.
type State struct {
	Alias     string   `json:"alias"`
	Model     string   `json:"model"`
	Host      string   `json:"host"`
	Port      int      `json:"port"`
	PID       int      `json:"pid"`
	Argv      []string `json:"argv"`
	StartedAt string   `json:"startedAt"`
	Managed   bool     `json:"managed"`
}

// ServerArgs composes llama-server's argv (binary excluded), loopback by
// default, with the built-in web UI left on.
func ServerArgs(modelPath, mmproj string, m *Model, k Knobs) []string {
	a := []string{"-m", modelPath, "-c", strconv.Itoa(k.Context), "-b", strconv.Itoa(k.Batch)}
	if k.UBatch > 0 {
		a = append(a, "-ub", strconv.Itoa(k.UBatch))
	}
	fa := "off"
	if k.FlashAttn {
		fa = "on"
	}
	a = append(a, "-ngl", strconv.Itoa(k.NGL), "-fa", fa, "--cache-type-k", k.CacheTypeK, "--cache-type-v", k.CacheTypeV,
		"--host", k.Host, "--port", strconv.Itoa(k.Port), "--alias", k.ServedAlias, "--jinja", "-np", strconv.Itoa(k.Parallel),
		"--metrics", "--log-timestamps")
	if m != nil && m.Engram {
		// Rows of the n-gram table are read from SSD per token instead of staying resident.
		a = append(a, "--load-mode", "mmap", "--lazy-mode", "on", "-ot", "per_layer_token_embd=CPU")
	} else if k.NoMmap {
		a = append(a, "--load-mode", "none")
	}
	if k.Fit != "" {
		a = append(a, "-fit", k.Fit)
	}
	if k.CacheReuse > 0 {
		a = append(a, "--cache-reuse", strconv.Itoa(k.CacheReuse))
	}
	if mmproj != "" {
		off := "--no-mmproj-offload"
		if k.MMProjOffload {
			off = "--mmproj-offload"
		}
		a = append(a, "--mmproj", mmproj, off)
	}
	a = append(a, SamplerArgs(m, k)...)
	if k.NCPUMoe > 0 {
		a = append(a, "--n-cpu-moe", strconv.Itoa(k.NCPUMoe))
	}
	if k.TensorSplit != "" {
		a = append(a, "--tensor-split", k.TensorSplit)
	}
	if k.Threads > 0 {
		a = append(a, "--threads", strconv.Itoa(k.Threads))
		if k.ThreadsHTTP > 0 {
			a = append(a, "--threads-http", strconv.Itoa(k.ThreadsHTTP))
		}
	}
	return a
}

// StartOptions describe one launch.
type StartOptions struct {
	Bin  string
	Argv []string
	// Alias and ServedModel go into the state file.
	Alias, ServedModel string
	Host               string
	Port               int
	Env                []string
	ReadyTimeout       time.Duration
	// Log sees every line the server writes until it is ready: loading,
	// downloads it does itself (Splash's draft), calibration and errors.
	Log func(string)
}

// Start launches the server, records its state and waits until it answers.
func Start(ctx context.Context, o StartOptions) (State, error) {
	if err := os.MkdirAll(config.StateDir(), 0o700); err != nil {
		return State{}, err
	}
	logf, err := os.OpenFile(config.StateFile(config.EngineLog), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return State{}, err
	}
	if o.Log != nil {
		o.Log(fmt.Sprintf("starting %s on %s:%d (server output follows, also in %s)", o.Alias, o.Host, o.Port, config.StateFile(config.EngineLog)))
		if info, err := logf.Stat(); err == nil {
			done := make(chan struct{})
			defer close(done)
			go follow(config.StateFile(config.EngineLog), info.Size(), o.Log, done)
		}
	}
	cmd := exec.Command(o.Bin, o.Argv...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Env = o.Env
	detach(cmd)
	err = cmd.Start()
	logf.Close()
	if err != nil {
		return State{}, fmt.Errorf("could not start %s: %w", o.Bin, err)
	}
	go cmd.Wait()
	s := State{Alias: o.Alias, Model: o.ServedModel, Host: o.Host, Port: o.Port, PID: cmd.Process.Pid,
		Argv: append([]string{o.Bin}, o.Argv...), StartedAt: time.Now().UTC().Format(time.RFC3339), Managed: true}
	config.WriteJSONAtomic(config.StateFile(config.EngineState), s)
	os.WriteFile(config.StateFile(config.EnginePID), []byte(strconv.Itoa(s.PID)), 0o600)
	os.WriteFile(config.StateFile(config.EnginePort), []byte(strconv.Itoa(s.Port)), 0o600)
	timeout := o.ReadyTimeout
	if timeout == 0 {
		timeout = 15 * time.Minute
	}
	if err := waitReady(ctx, o.Host, o.Port, timeout, s.PID); err != nil {
		StopAndWait(5 * time.Second)
		return State{}, err
	}
	return s, nil
}

// ReadState returns the managed server's state, or nil.
func ReadState() *State {
	var s State
	if !config.ReadJSON(config.StateFile(config.EngineState), &s) {
		return nil
	}
	return &s
}

// Stop signals the managed server and removes its state files.
func Stop() bool {
	s := ReadState()
	stopped := false
	if s != nil && s.PID > 0 && Alive(s.PID) {
		stopped = terminate(s.PID) == nil
	}
	for _, f := range []string{config.EnginePID, config.EnginePort, config.EngineState} {
		os.Remove(config.StateFile(f))
	}
	return stopped
}

// StopAndWait stops the server and kills it if it outlives timeout.
func StopAndWait(timeout time.Duration) bool {
	s := ReadState()
	if !Stop() || s == nil {
		return false
	}
	deadline := time.Now().Add(timeout)
	for Alive(s.PID) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if Alive(s.PID) {
		kill(s.PID)
		// Windows releases the process's files only once it is gone.
		for end := time.Now().Add(2 * time.Second); Alive(s.PID) && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
	}
	return true
}

// waitReady polls /health briefly first: a small or cached model is up within
// a second, a big one loads for minutes and needs no tighter polling than 1.5 s.
func waitReady(ctx context.Context, host string, port int, timeout time.Duration, pid int) error {
	if host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	url := fmt.Sprintf("http://%s:%d/health", host, port)
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	for wait := 100 * time.Millisecond; time.Now().Before(deadline); wait = min(1500*time.Millisecond, wait*2) {
		if resp, err := client.Get(url); err == nil {
			resp.Body.Close()
			// 404: up, but without a /health route.
			if resp.StatusCode == 200 || resp.StatusCode == 404 {
				return nil
			}
		}
		if !Alive(pid) {
			return errors.New("the inference server exited before becoming ready (check engine.log)")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	return errors.New("timed out waiting for the inference server to become ready")
}

// follow passes the lines appended to file after offset to log until done,
// then the lines written before done.
func follow(file string, offset int64, log func(string), done <-chan struct{}) {
	f, err := os.Open(file)
	if err != nil {
		return
	}
	defer f.Close()
	f.Seek(offset, io.SeekStart)
	r := bufio.NewReader(f)
	var partial string
	finished := false
	for {
		line, err := r.ReadString('\n')
		partial += line
		if err == nil {
			// Progress bars redraw with carriage returns; the last state counts.
			text := strings.TrimRight(partial, "\r\n")
			if i := strings.LastIndex(text, "\r"); i >= 0 {
				text = text[i+1:]
			}
			if strings.TrimSpace(text) != "" {
				log(text)
			}
			partial = ""
			continue
		}
		if finished {
			return
		}
		select {
		case <-done:
			finished = true
		case <-time.After(250 * time.Millisecond):
		}
	}
}
