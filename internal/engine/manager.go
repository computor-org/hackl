package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/sandbox"
)

// Status is the local server as Hackl sees it.
type Status struct {
	State    string `json:"state"`
	Endpoint string `json:"endpoint,omitempty"`
	Model    string `json:"model,omitempty"`
	Port     int    `json:"port,omitempty"`
	PID      int    `json:"pid,omitempty"`
}

// ModelEntry is a catalog model with its local state.
type ModelEntry struct {
	Alias        string  `json:"alias"`
	Present      bool    `json:"present"`
	HasMMProj    bool    `json:"hasMmproj"`
	ApproxSizeGB float64 `json:"approxSizeGB"`
	DownloadGB   float64 `json:"downloadGB,omitempty"`
	SizeBytes    int64   `json:"sizeBytes"`
	Note         string  `json:"note,omitempty"`
}

// Doctor is the hardware and install report.
type Doctor struct {
	Probe          Probe          `json:"probe"`
	Recommendation Recommendation `json:"recommendation"`
	ServerFound    bool           `json:"serverInstalled"`
	ServerSource   string         `json:"serverSource,omitempty"`
	Status         Status         `json:"status"`
	Models         []ModelEntry   `json:"models"`
	Notes          []string       `json:"notes"`
}

// StartArgs choose a model and what the start may do.
type StartArgs struct {
	Alias         string
	AllowDownload bool
	AllowRemote   bool
	Log           func(string)
}

// Manager is the one place that decides about the local server, shared by
// the CLI, the editors and the web server.
type Manager struct {
	// ServerBin and ServerArgs replace the found llama-server, for tests.
	ServerBin  string
	ServerArgs []string
	once       sync.Once
	probe      Probe
}

// Probe probes the hardware once.
func (m *Manager) Probe() Probe {
	m.once.Do(func() { m.probe = ProbeSystem() })
	return m.probe
}

// Config reads the engine block.
func (m *Manager) Config() Config { return LoadConfig() }

// SetConfig changes the engine block.
func (m *Manager) SetConfig(mutate func(*Config)) (Config, error) { return SaveConfig(mutate) }

func (m *Manager) omlx() bool { return m.Config().Runtime == "omlx" }

// Recommend suggests a model for this machine.
func (m *Manager) Recommend() Recommendation {
	return Recommend(m.Probe(), m.omlx(), m.Config().Workflow)
}

// installed means ready to start: the files, and Splash when it runs the model.
func (m *Manager) installed(model Model) bool {
	if m.omlx() {
		return MLXPresent(model)
	}
	if m.useSplash(model) && (!SplashInstalled(SplashFlavor(m.Probe())) || !SplashDraftPresent(model)) {
		return false
	}
	return ModelPath(model) != ""
}

// Models lists the catalog with local state.
func (m *Manager) Models() []ModelEntry {
	omlx := m.omlx()
	var out []ModelEntry
	for _, model := range Catalog {
		if omlx && model.MLX == "" {
			continue
		}
		e := ModelEntry{Alias: model.Alias, Present: m.installed(model), HasMMProj: !omlx && model.MMProj != "", ApproxSizeGB: model.ApproxSizeGB, Note: model.Note}
		if omlx {
			e.SizeBytes = FolderSize(MLXServeDir(model))
		} else {
			e.DownloadGB, e.SizeBytes = model.DownloadGB, ModelSize(model)
		}
		out = append(out, e)
	}
	return out
}

// RemoveModel deletes a model and forgets it as the default.
func (m *Manager) RemoveModel(alias string) (int64, error) {
	model, ok := FindModel(alias)
	if !ok {
		return 0, fmt.Errorf("unknown model alias: %s", alias)
	}
	var freed int64
	if m.omlx() {
		freed = RemoveMLX(model)
	} else {
		freed = RemoveModel(model)
	}
	if m.Config().Model == alias {
		m.SetConfig(func(c *Config) { c.Model = "" })
	}
	return freed, nil
}

// Status probes the local servers.
func (m *Manager) Status(ctx context.Context) Status {
	d := DetectServer(ctx)
	if d == nil {
		return Status{State: "stopped"}
	}
	s := Status{State: "running-external", Endpoint: d.Endpoint, Model: d.Model}
	if st := ReadState(); st != nil {
		s.Port = st.Port
		if d.Managed {
			s.State, s.PID = "running-managed", st.PID
		}
	}
	return s
}

// EnsureServer finds llama-server, or installs the pinned build.
func (m *Manager) EnsureServer(ctx context.Context, log func(string), allowDownload bool) (*Server, error) {
	if m.ServerBin != "" {
		return &Server{Bin: m.ServerBin, Source: "env"}, nil
	}
	flavor := ReleaseFlavor(m.Probe(), runtime.GOOS, runtime.GOARCH)
	if s := ResolveServer(flavor); s != nil && !(s.Stale && allowDownload) {
		return s, nil
	}
	if !allowDownload {
		return nil, errors.New("no llama-server found and downloading was not allowed; install llama.cpp or set LLAMACPP_HOME")
	}
	return InstallManaged(ctx, flavor, log)
}

// Pull downloads a model for the configured runtime.
func (m *Manager) Pull(ctx context.Context, alias string, log func(string)) (string, error) {
	model, ok := FindModel(alias)
	if !ok {
		return "", fmt.Errorf("unknown model alias: %s", alias)
	}
	c := m.Config()
	if c.Runtime == "omlx" {
		return PullMLX(ctx, model, log)
	}
	// The model will run in Splash, so installing it installs Splash too and
	// the next start needs no download.
	if m.useSplash(model) {
		if _, err := InstallSplash(ctx, SplashFlavor(m.Probe()), log); err != nil {
			return "", err
		}
		if err := PullSplashDraft(ctx, model, log); err != nil {
			return "", err
		}
	}
	return PullModel(ctx, model, c.MMProj != "off" && model.MMProj != "", log)
}

// SelectModel takes the alias, the configured model, the recommendation if
// installed, else the largest installed model that fits: it starts at once,
// while the recommended one may be a long download nobody asked for.
func (m *Manager) SelectModel(alias string) (Model, error) {
	if alias == "" {
		alias = m.Config().Model
	}
	if alias != "" {
		model, ok := FindModel(alias)
		if !ok {
			return Model{}, fmt.Errorf("unknown model alias: %s", alias)
		}
		return model, nil
	}
	rec := m.Recommend()
	if m.installed(rec.Primary) {
		return rec.Primary, nil
	}
	var candidates []Model
	for _, model := range Catalog {
		if model.FIM && model.RecommendedRAMGB <= rec.BudgetGB && (!m.omlx() || model.MLX != "") && m.installed(model) {
			candidates = append(candidates, model)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].RecommendedRAMGB > candidates[j].RecommendedRAMGB })
	if len(candidates) > 0 {
		return candidates[0], nil
	}
	return rec.Primary, nil
}

// Start starts the managed server unless one runs already.
func (m *Manager) Start(ctx context.Context, a StartArgs) (State, error) {
	log := a.Log
	if log == nil {
		log = func(string) {}
	}
	switch cur := m.Status(ctx); cur.State {
	case "running-external":
		return State{}, fmt.Errorf("an external server is already running at %s; hackl uses it (not managed). Stop it where it is managed, or pick another port.", cur.Endpoint)
	case "running-managed":
		return *ReadState(), nil
	}
	model, err := m.SelectModel(a.Alias)
	if err != nil {
		return State{}, err
	}
	c := m.Config()
	k := ResolveKnobs(m.Probe(), &model, c)
	if a.AllowRemote {
		k.Host = "0.0.0.0"
	}
	if c.Runtime == "omlx" {
		return m.startOMLX(ctx, model, k, a, log)
	}
	if m.useSplash(model) {
		return m.startSplash(ctx, model, k, a, log)
	}
	server, err := m.EnsureServer(ctx, log, a.AllowDownload)
	if err != nil {
		return State{}, err
	}
	path, err := m.ensureGGUF(ctx, model, a, log)
	if err != nil {
		return State{}, err
	}
	projector := ""
	if k.MMProj {
		projector = MMProjPath(model)
	}
	argv := append(append([]string(nil), m.ServerArgs...), ServerArgs(path, projector, &model, k)...)
	return Start(ctx, StartOptions{Bin: server.Bin, Argv: argv, Alias: model.Alias, ServedModel: k.ServedAlias,
		Host: k.Host, Port: k.Port, Env: withLib(server.LibDir), Log: log})
}

// ensureGGUF returns the model file, downloading it and its vision projector
// when allowed.
func (m *Manager) ensureGGUF(ctx context.Context, model Model, a StartArgs, log func(string)) (string, error) {
	path := ModelPath(model)
	wantsProjector := m.Config().MMProj != "off" && model.MMProj != ""
	if path != "" && (!wantsProjector || MMProjPath(model) != "") {
		return path, nil
	}
	if !a.AllowDownload {
		return "", fmt.Errorf("model %s is not downloaded. Run: hackl models install %s", model.Alias, model.Alias)
	}
	return PullModel(ctx, model, wantsProjector, log)
}

func (m *Manager) startOMLX(ctx context.Context, model Model, k Knobs, a StartArgs, log func(string)) (State, error) {
	if !OMLXSupported() {
		return State{}, errors.New("the oMLX runtime needs a Mac with Apple Silicon; set runtime llama.cpp")
	}
	if model.MLX == "" {
		return State{}, fmt.Errorf("%s has no MLX build; pick another model or set runtime llama.cpp", model.Alias)
	}
	bin := OMLXBin()
	if bin == "" {
		return State{}, errors.New("oMLX not found. Install it with: brew install jundot/omlx/omlx (or set OMLX_BIN)")
	}
	if !MLXPresent(model) {
		if !a.AllowDownload {
			return State{}, fmt.Errorf("model %s is not downloaded. Run: hackl models install %s", model.Alias, model.Alias)
		}
		if _, err := PullMLX(ctx, model, log); err != nil {
			return State{}, err
		}
	}
	// oMLX names the served model after its folder, which is the alias.
	k.ServedAlias = model.Alias
	return Start(ctx, StartOptions{Bin: bin, Argv: OMLXArgs(model, k), Alias: model.Alias, ServedModel: model.Alias, Host: k.Host, Port: k.Port, Env: os.Environ(), Log: log})
}

func withLib(libDir string) []string {
	env := os.Environ()
	if libDir == "" {
		return env
	}
	for _, name := range []string{"LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		v := libDir
		if old := os.Getenv(name); old != "" {
			v = libDir + string(os.PathListSeparator) + old
		}
		env = append(env, name+"="+v)
	}
	if runtime.GOOS == "windows" {
		env = append(env, "PATH="+libDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return env
}

// Doctor reports the hardware, the install and hints.
func (m *Manager) Doctor(ctx context.Context) Doctor {
	p := m.Probe()
	server := ResolveServer(ReleaseFlavor(p, runtime.GOOS, runtime.GOARCH))
	d := Doctor{Probe: p, Recommendation: m.Recommend(), ServerFound: server != nil, Status: m.Status(ctx), Models: m.Models(),
		Notes: []string{
			"Qwen4 35B-A3B keeps its n-gram table on SSD: IQ4_XS fits Macs with 24 or 32 GB, Q4_K_XL those with 36 GB or more.",
			"The recommended model always ships FIM tokens, because autocomplete reuses the chat model.",
		}}
	if server != nil {
		d.ServerSource = server.Source
	}
	if SplashSupported(p) && m.Config().Runtime == "" {
		state := "downloaded on the first start"
		if SplashInstalled(SplashFlavor(p)) {
			state = "installed"
		}
		families := "Qwen4, Qwen3.8-27B, Qwen3.6-35B-A3B and Muse Glimmer 1.5"
		if SplashFlavor(p) == "m1" {
			families = "Qwen4, Qwen3.8-27B and Qwen3.6-35B-A3B"
		}
		d.Notes = append(d.Notes, fmt.Sprintf("Runtime: Splash %s (%s build, %s) for %s, llama.cpp for other models. Set runtime llama.cpp to opt out.", SplashVersions[SplashFlavor(p)], SplashFlavor(p), state, families))
	}
	// Where Splash runs, it is the faster runtime, so oMLX is not advertised.
	if OMLXSupported() && (m.omlx() || !SplashSupported(p)) {
		installed := OMLXBin() != ""
		switch {
		case m.omlx() && installed:
			d.Notes = append(d.Notes, "Runtime: oMLX.")
		case m.omlx():
			d.Notes = append(d.Notes, "Runtime: oMLX, not installed: brew install jundot/omlx/omlx")
		case installed:
			d.Notes = append(d.Notes, "oMLX is installed: --runtime omlx runs MLX models, usually faster than llama.cpp on Apple Silicon.")
		default:
			d.Notes = append(d.Notes, "On Apple Silicon, oMLX usually decodes faster than llama.cpp: brew install jundot/omlx/omlx, then --runtime omlx.")
		}
	}
	// Without bubblewrap, auto mode on Linux and WSL2 leaves agent commands unconfined.
	if runtime.GOOS == "linux" && sandbox.Resolve(sandbox.Default, sandbox.Local()) == sandbox.Off {
		d.Notes = append(d.Notes, "Agent commands run without a sandbox: install bubblewrap (apt install bubblewrap, dnf install bubblewrap).")
	}
	return d
}

// ShortLabel compacts a model id for display: no vendor prefix, no
// @context suffix, and the size only where the name has no descriptor.
func ShortLabel(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	id = strings.SplitN(id, "@", 2)[0]
	name, params, ok := strings.Cut(id, ":")
	if !ok {
		return id
	}
	for _, seg := range strings.Split(name, "-")[1:] {
		if strings.ContainsAny(strings.ToLower(seg), "abcdefghijklmnopqrstuvwxyz") {
			return name
		}
	}
	for _, seg := range strings.Split(params, "-") {
		s := strings.ToLower(seg)
		if strings.HasSuffix(s, "b") && len(s) > 1 && strings.Trim(s[:len(s)-1], "0123456789.") == "" {
			return name + ":" + seg
		}
	}
	return name
}
