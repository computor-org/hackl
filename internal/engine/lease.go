package engine

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/computor-org/hackl/internal/config"
)

// The lease coordinator lets every client (CLI, editors, web server) share
// one managed server. The first client starts a coordinator, which starts
// the model; each client holds a lease it renews by heartbeat, and a leased
// coordinator stops the model when the last lease ends.

const (
	SessionVersion = 1
	LeaseTimeout   = 10 * time.Second
	Heartbeat      = 3 * time.Second
)

// ClientInfo identifies a lease holder.
type ClientInfo struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	PID  int    `json:"pid"`
}

// SessionStatus is the coordinator's view.
type SessionStatus struct {
	State    string `json:"state"`
	HostMode string `json:"hostMode"`
	Endpoint string `json:"endpoint,omitempty"`
	Alias    string `json:"alias,omitempty"`
	Model    string `json:"model,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Owner    string `json:"owner,omitempty"`
	Leases   int    `json:"leases"`
}

type request struct {
	Version  int         `json:"version"`
	Action   string      `json:"action"`
	Client   *ClientInfo `json:"client,omitempty"`
	ClientID string      `json:"clientId,omitempty"`
	Alias    string      `json:"alias,omitempty"`
}

type reply struct {
	Event  string         `json:"event,omitempty"`
	Text   string         `json:"text,omitempty"`
	OK     *bool          `json:"ok,omitempty"`
	Status *SessionStatus `json:"status,omitempty"`
	Error  string         `json:"error,omitempty"`
}

var clientKinds = map[string]bool{"cli": true, "vscode": true, "desktop": true, "serve": true, "editor": true}

// Host is the coordinator. Foreground hosts belong to `hackl serve` and
// keep running; leased hosts stop when no lease remains.
type Host struct {
	Mode          string
	LeaseTimeout  time.Duration
	AllowRemote   bool
	AllowDownload bool
	Manager       *Manager

	mu           sync.Mutex
	leases       map[string]time.Time
	listener     net.Listener
	starting     chan struct{}
	startErr     error
	owner        string
	ownsEngine   bool
	everAcquired bool
	started      time.Time
	closed       chan struct{}
	closeOnce    sync.Once
	logs         map[*func(string)]bool
	// hostLog is the log of the process that runs the host, such as the
	// terminal of `hackl serve`.
	hostLog func(string)
	// restarts records when a crashed server was started again.
	restarts   []time.Time
	restarting bool
	closing    bool
}

// maxRestarts within restartWindow bound the restarts of a server that keeps
// crashing, so a broken model does not loop forever.
const (
	maxRestarts   = 3
	restartWindow = 10 * time.Minute
)

func (h *Host) timeout() time.Duration {
	if h.LeaseTimeout > 0 {
		return h.LeaseTimeout
	}
	return LeaseTimeout
}

// Listen binds the socket; false means another coordinator holds it.
func (h *Host) Listen(ctx context.Context, initialAlias string, log func(string)) (bool, error) {
	h.leases, h.logs, h.closed, h.started = map[string]time.Time{}, map[*func(string)]bool{}, make(chan struct{}), time.Now()
	h.hostLog = log
	if h.Manager == nil {
		h.Manager = &Manager{}
	}
	endpoint := config.SessionEndpoint()
	os.MkdirAll(config.StateDir(), 0o700)
	os.Chmod(config.StateDir(), 0o700)
	if _, err := os.Stat(endpoint); err == nil {
		if c, err := net.DialTimeout("unix", endpoint, 250*time.Millisecond); err == nil {
			c.Close()
			return false, nil
		}
		os.Remove(endpoint)
	}
	l, err := net.Listen("unix", endpoint)
	if err != nil {
		if _, statErr := os.Stat(endpoint); statErr == nil {
			return false, nil
		}
		return false, err
	}
	os.Chmod(endpoint, 0o600)
	h.listener = l
	go h.accept()
	go h.expireLoop()
	if initialAlias != "" || h.Mode == "foreground" {
		h.owner = "serve"
		if err := h.ensureEngine(ctx, initialAlias, log); err != nil {
			h.Close()
			return false, err
		}
	}
	return true, nil
}

// Done is closed when the host closes.
func (h *Host) Done() <-chan struct{} { return h.closed }

// Close stops the model if this host started it, and the socket.
func (h *Host) Close() {
	h.closeOnce.Do(func() {
		// The watch loop must not take the server it sees stop for a crash.
		h.mu.Lock()
		owns := h.ownsEngine
		h.ownsEngine, h.closing = false, true
		h.mu.Unlock()
		if owns {
			StopAndWait(5 * time.Second)
		}
		if h.listener != nil {
			h.listener.Close()
		}
		os.Remove(config.SessionEndpoint())
		close(h.closed)
	})
}

func (h *Host) accept() {
	for {
		c, err := h.listener.Accept()
		if err != nil {
			return
		}
		go h.serve(c)
	}
}

func (h *Host) serve(c net.Conn) {
	defer c.Close()
	var mu sync.Mutex
	send := func(r reply) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(r)
		c.Write(append(b, '\n'))
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return
	}
	// A closed peer ends its connection; reads then fail.
	gone := make(chan struct{})
	go func() {
		buf := make([]byte, 1)
		c.Read(buf)
		close(gone)
	}()
	var req request
	status, err := func() (SessionStatus, error) {
		if json.Unmarshal(line, &req) != nil || !validRequest(req) {
			return SessionStatus{}, errors.New("invalid engine session request")
		}
		if req.Version != SessionVersion {
			return SessionStatus{}, fmt.Errorf("engine session protocol %d is incompatible with %d", req.Version, SessionVersion)
		}
		return h.dispatch(req, func(t string) { send(reply{Event: "log", Text: t}) }, gone)
	}()
	if err != nil {
		send(reply{OK: ptr(false), Error: err.Error()})
		return
	}
	send(reply{OK: ptr(true), Status: &status})
}

func validRequest(r request) bool {
	switch r.Action {
	case "status":
		return true
	case "heartbeat", "release":
		return r.ClientID != ""
	case "acquire":
		return r.Client != nil && r.Client.ID != "" && clientKinds[r.Client.Kind]
	}
	return false
}

func (h *Host) dispatch(r request, log func(string), gone <-chan struct{}) (SessionStatus, error) {
	switch r.Action {
	case "heartbeat":
		h.mu.Lock()
		if _, ok := h.leases[r.ClientID]; ok {
			h.leases[r.ClientID] = time.Now().Add(h.timeout())
		}
		h.mu.Unlock()
	case "release":
		h.mu.Lock()
		delete(h.leases, r.ClientID)
		h.mu.Unlock()
		h.closeIfUnused()
	case "acquire":
		return h.acquire(*r.Client, r.Alias, log, gone)
	}
	return h.Status(context.Background()), nil
}

func (h *Host) acquire(c ClientInfo, alias string, log func(string), gone <-chan struct{}) (SessionStatus, error) {
	h.mu.Lock()
	h.everAcquired = true
	h.logs[&log] = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.logs, &log)
		h.mu.Unlock()
		h.closeIfUnused()
	}()
	if err := h.ensureEngine(context.Background(), alias, h.broadcast); err != nil {
		return SessionStatus{}, err
	}
	if err := compatible(alias); err != nil {
		return SessionStatus{}, err
	}
	select {
	case <-gone:
		return SessionStatus{}, errors.New("engine client disconnected while the model was starting")
	default:
	}
	if alias != "" {
		h.Manager.SetConfig(func(cfg *Config) { cfg.Model = alias })
	}
	h.mu.Lock()
	if h.owner == "" {
		h.owner = c.Kind
	}
	h.leases[c.ID] = time.Now().Add(h.timeout())
	h.mu.Unlock()
	return h.Status(context.Background()), nil
}

func (h *Host) broadcast(t string) {
	h.mu.Lock()
	var fs []func(string)
	for f := range h.logs {
		fs = append(fs, *f)
	}
	h.mu.Unlock()
	for _, f := range fs {
		f(t)
	}
}

func compatible(alias string) error {
	if alias == "" {
		return nil
	}
	if s := ReadState(); s != nil && s.Alias != "" && s.Alias != alias {
		return fmt.Errorf("local engine is owned with model %s; requested %s. Stop the owning client first.", s.Alias, alias)
	}
	return nil
}

// ensureEngine starts the model once; concurrent callers wait for it.
func (h *Host) ensureEngine(ctx context.Context, alias string, log func(string)) error {
	h.mu.Lock()
	if wait := h.starting; wait != nil {
		h.mu.Unlock()
		<-wait
		h.mu.Lock()
		err := h.startErr
		h.mu.Unlock()
		return err
	}
	h.mu.Unlock()
	switch cur := h.Manager.Status(ctx); cur.State {
	case "running-external":
		if alias != "" {
			return fmt.Errorf("an external server already owns %s; Hackl cannot select %s on it", cur.Endpoint, alias)
		}
		return nil
	case "running-managed":
		h.mu.Lock()
		h.ownsEngine = true
		h.mu.Unlock()
		return compatible(alias)
	}
	h.mu.Lock()
	if h.starting != nil {
		h.mu.Unlock()
		return h.ensureEngine(ctx, alias, log)
	}
	done := make(chan struct{})
	h.starting = done
	h.mu.Unlock()
	state, err := h.Manager.Start(ctx, StartArgs{Alias: alias, AllowDownload: h.AllowDownload, AllowRemote: h.AllowRemote, Log: log})
	h.mu.Lock()
	h.startErr, h.starting = err, nil
	if err == nil {
		h.ownsEngine = true
	}
	h.mu.Unlock()
	close(done)
	if err == nil && alias != "" {
		h.Manager.SetConfig(func(c *Config) { c.Model = state.Alias })
	}
	return err
}

// Status describes the coordinator and the server.
func (h *Host) Status(ctx context.Context) SessionStatus {
	st := h.Manager.Status(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	s := SessionStatus{State: st.State, HostMode: h.Mode, Endpoint: st.Endpoint, Model: st.Model, PID: st.PID, Owner: h.owner, Leases: len(h.leases)}
	if h.starting != nil {
		s.State = "starting"
	}
	if st.State == "running-managed" {
		if r := ReadState(); r != nil {
			s.Alias = r.Alias
		}
	}
	return s
}

func (h *Host) expireLoop() {
	t := time.NewTicker(min(time.Second, max(10*time.Millisecond, h.timeout()/10)))
	defer t.Stop()
	for {
		select {
		case <-h.closed:
			return
		case now := <-t.C:
			h.mu.Lock()
			for id, until := range h.leases {
				if !until.After(now) {
					delete(h.leases, id)
				}
			}
			idle := h.Mode == "leased" && !h.everAcquired && now.Sub(h.started) >= 15*time.Second
			h.mu.Unlock()
			if idle {
				h.Close()
				return
			}
			h.closeIfUnused()
			h.reviveEngine(now)
		}
	}
}

func (h *Host) closeIfUnused() {
	h.mu.Lock()
	unused := h.Mode == "leased" && h.everAcquired && h.starting == nil && len(h.leases) == 0
	h.mu.Unlock()
	if unused {
		go h.Close()
	}
}

// Lease is a client's hold on the shared server.
type Lease struct {
	ID     string
	Status SessionStatus
	stop   chan struct{}
	once   sync.Once
}

// AcquireOptions describe a client. HostCommand starts a coordinator when
// none runs; nil only joins an existing one.
type AcquireOptions struct {
	Kind        string
	Alias       string
	HostCommand []string
	Log         func(string)
	Heartbeat   time.Duration
}

func randomID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Acquire joins or starts the coordinator and takes a lease.
func Acquire(ctx context.Context, o AcquireOptions) (*Lease, error) {
	id := randomID()
	st, err := tryAcquire(ctx, id, o)
	if err != nil {
		return nil, err
	}
	if st == nil && len(o.HostCommand) > 0 {
		cmd := exec.Command(o.HostCommand[0], o.HostCommand[1:]...)
		detach(cmd)
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		go cmd.Wait()
		deadline := time.Now().Add(15 * time.Second)
		var last error
		for st == nil && time.Now().Before(deadline) {
			if st, last = tryAcquire(ctx, id, o); st == nil {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		if st == nil {
			if last == nil {
				last = errors.New("timed out starting Hackl engine session")
			}
			return nil, last
		}
	}
	if st == nil {
		return nil, errors.New("no Hackl engine session is running")
	}
	l := &Lease{ID: id, Status: *st, stop: make(chan struct{})}
	if st.State == "running-managed" {
		every := o.Heartbeat
		if every == 0 {
			every = Heartbeat
		}
		go func() {
			t := time.NewTicker(every)
			defer t.Stop()
			for {
				select {
				case <-l.stop:
					return
				case <-t.C:
					call(context.Background(), request{Version: SessionVersion, Action: "heartbeat", ClientID: id}, nil)
				}
			}
		}()
	}
	return l, nil
}

// Release ends the lease.
func (l *Lease) Release() {
	l.once.Do(func() {
		close(l.stop)
		call(context.Background(), request{Version: SessionVersion, Action: "release", ClientID: l.ID}, nil)
	})
}

// QuerySession asks a running coordinator for its status.
func QuerySession(ctx context.Context) *SessionStatus {
	st, err := call(ctx, request{Version: SessionVersion, Action: "status"}, nil)
	if err != nil {
		return nil
	}
	return st
}

var errNoSession = errors.New("no session")

// tryAcquire returns nil, nil when no coordinator listens.
func tryAcquire(ctx context.Context, id string, o AcquireOptions) (*SessionStatus, error) {
	st, err := call(ctx, request{Version: SessionVersion, Action: "acquire", Client: &ClientInfo{ID: id, Kind: o.Kind, PID: os.Getpid()}, Alias: o.Alias}, o.Log)
	if errors.Is(err, errNoSession) {
		return nil, nil
	}
	return st, err
}

func call(ctx context.Context, r request, log func(string)) (*SessionStatus, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", config.SessionEndpoint())
	if err != nil {
		return nil, errNoSession
	}
	defer c.Close()
	b, _ := json.Marshal(r)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return nil, errNoSession
	}
	go func() {
		<-ctx.Done()
		c.SetDeadline(time.Now())
	}()
	rd := bufio.NewReader(c)
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("engine session closed without a response")
		}
		var rep reply
		if json.Unmarshal(line, &rep) != nil {
			continue
		}
		if rep.Event == "log" {
			if log != nil {
				log(rep.Text)
			}
			continue
		}
		if rep.OK != nil && *rep.OK && rep.Status != nil {
			return rep.Status, nil
		}
		return nil, errors.New(rep.Error)
	}
}

// reviveEngine starts the server again when it died while the host owned it:
// a running agent turn retries its request and continues.
func (h *Host) reviveEngine(now time.Time) {
	h.mu.Lock()
	if !h.ownsEngine || h.closing || h.starting != nil || h.restarting {
		h.mu.Unlock()
		return
	}
	st := ReadState()
	if st == nil || st.PID <= 0 || Alive(st.PID) {
		h.mu.Unlock()
		return
	}
	var recent []time.Time
	for _, t := range h.restarts {
		if now.Sub(t) < restartWindow {
			recent = append(recent, t)
		}
	}
	h.restarts = recent
	log := func(t string) {
		if h.hostLog != nil {
			h.hostLog(t)
		}
		h.broadcast(t)
	}
	if len(recent) >= maxRestarts {
		h.ownsEngine = false
		h.mu.Unlock()
		Stop()
		log(fmt.Sprintf("the inference server for %s exited %d times within %s; not restarting it (see %s)", st.Alias, maxRestarts, restartWindow, config.StateFile(config.EngineLog)))
		return
	}
	h.restarts = append(h.restarts, now)
	h.restarting, h.ownsEngine = true, false
	h.mu.Unlock()
	go func() {
		defer func() { h.mu.Lock(); h.restarting = false; h.mu.Unlock() }()
		h.mu.Lock()
		closing := h.closing
		h.mu.Unlock()
		if closing {
			return
		}
		Stop()
		log(fmt.Sprintf("the inference server for %s exited unexpectedly; starting it again", st.Alias))
		if err := h.ensureEngine(context.Background(), st.Alias, log); err != nil {
			log("could not start the inference server again: " + err.Error())
		}
	}()
}
