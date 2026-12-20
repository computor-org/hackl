package engine

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/computor-org/hackl/internal/config"
)

// The test binary doubles as a fake llama-server.
func TestMain(m *testing.M) {
	if os.Getenv("HACKL_FAKE_LLAMA") == "1" {
		fakeServer()
		return
	}
	os.Exit(m.Run())
}

func flag(name, fallback string) string {
	for i, a := range os.Args {
		if a == name && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
	}
	return fallback
}

func fakeServer() {
	if os.Getenv("HACKL_FAKE_EXIT") == "1" {
		os.Exit(7)
	}
	alias := flag("--alias", "qwen")
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, `{"data":[{"id":%q}]}`, alias) })
	srv := &http.Server{Addr: flag("--host", "127.0.0.1") + ":" + flag("--port", "8080"), Handler: mux}
	record := func(e string) {
		if f := os.Getenv("HACKL_FAKE_EVENTS"); f != "" {
			fh, _ := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			fmt.Fprintf(fh, "%s %d\n", e, os.Getpid())
			fh.Close()
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, os.Interrupt)
	go func() { <-sig; record("stop"); os.Exit(0) }()
	record("start")
	srv.ListenAndServe()
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// isolated gives the test its own config, state and model cache, a fake
// model file and no other local servers.
func isolated(t *testing.T) (events string) {
	t.Helper()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "LLAMACPP_CACHE_ROOT"} {
		t.Setenv(v, t.TempDir())
	}
	t.Setenv("HACKL_FAKE_LLAMA", "1")
	events = filepath.Join(t.TempDir(), "events")
	t.Setenv("HACKL_FAKE_EVENTS", events)
	saved := LocalCandidates
	LocalCandidates = nil
	t.Cleanup(func() { LocalCandidates = saved; StopAndWait(2 * time.Second) })
	m, _ := FindModel("qwen2.5-coder-1.5b-q4")
	os.MkdirAll(CacheDir(m), 0o755)
	os.WriteFile(filepath.Join(CacheDir(m), "qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"), []byte("gguf"), 0o644)
	port := freePort(t)
	SaveConfig(func(c *Config) { c.Model = m.Alias; c.Port = port })
	return events
}

func lines(file string) []string {
	b, _ := os.ReadFile(file)
	return strings.Fields(string(b))
}

func TestLeasedHostSharesOneServerAndStopsItAfterTheLastRelease(t *testing.T) {
	events := isolated(t)
	exe, _ := os.Executable()
	h := &Host{Mode: "leased", Manager: &Manager{ServerBin: exe}, AllowDownload: false}
	if ok, err := h.Listen(context.Background(), "", nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	defer h.Close()
	a, err := Acquire(context.Background(), AcquireOptions{Kind: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Acquire(context.Background(), AcquireOptions{Kind: "vscode"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Status.State != "running-managed" || b.Status.Leases != 2 {
		t.Fatalf("%+v %+v", a.Status, b.Status)
	}
	if n := strings.Count(strings.Join(lines(events), " "), "start"); n != 1 {
		t.Errorf("%d servers started", n)
	}
	a.Release()
	if s := QuerySession(context.Background()); s == nil || s.Leases != 1 {
		t.Fatalf("%+v", s)
	}
	b.Release()
	select {
	case <-h.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("host did not close")
	}
	// The server's own pid follows its start event; Windows ends it by force,
	// before it can record a stop.
	words := lines(events)
	pid, _ := strconv.Atoi(words[slices.Index(words, "start")+1])
	deadline := time.Now().Add(3 * time.Second)
	for Alive(pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if Alive(pid) {
		t.Error("server not stopped")
	}
}

func TestOnlyTheFirstHostBindsTheSocket(t *testing.T) {
	isolated(t)
	h1 := &Host{Mode: "leased", Manager: &Manager{}}
	if ok, _ := h1.Listen(context.Background(), "", nil); !ok {
		t.Fatal("first host did not bind")
	}
	defer h1.Close()
	h2 := &Host{Mode: "leased", Manager: &Manager{}}
	if ok, _ := h2.Listen(context.Background(), "", nil); ok {
		t.Error("second host bound")
	}
}

func TestMissingHeartbeatsExpireALease(t *testing.T) {
	isolated(t)
	exe, _ := os.Executable()
	h := &Host{Mode: "leased", LeaseTimeout: 200 * time.Millisecond, Manager: &Manager{ServerBin: exe}}
	h.Listen(context.Background(), "", nil)
	defer h.Close()
	if _, err := Acquire(context.Background(), AcquireOptions{Kind: "cli", Heartbeat: time.Hour}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("expired lease kept the host")
	}
}

func TestFailedLaunchCleansUpStateAndTheSocket(t *testing.T) {
	isolated(t)
	t.Setenv("HACKL_FAKE_EXIT", "1")
	exe, _ := os.Executable()
	h := &Host{Mode: "foreground", Manager: &Manager{ServerBin: exe}}
	ok, err := h.Listen(context.Background(), "", nil)
	if ok || err == nil || !strings.Contains(err.Error(), "exited before becoming ready") {
		t.Fatal(ok, err)
	}
	if ReadState() != nil {
		t.Error("state left behind")
	}
	if _, err := os.Stat(config.SessionEndpoint()); err == nil {
		t.Error("socket left behind")
	}
}

func TestNvidiaSMIAndCUDADriver(t *testing.T) {
	vram, name, n := ParseNvidiaSMI("NVIDIA GeForce RTX 5060 Ti, 16311\nNVIDIA GeForce RTX 5060 Ti, 16311\n")
	if n != 2 || vram != 31.9 || name != "2x NVIDIA GeForce RTX 5060 Ti" {
		t.Error(vram, name, n)
	}
	if v := ParseCUDADriver("| NVIDIA-SMI 570.1   Driver Version: 570.1   CUDA Version: 12.8 |"); v != 12.08 {
		t.Error(v)
	}
}

func TestRecommendation(t *testing.T) {
	cases := []struct {
		p        Probe
		workflow string
		want     string
	}{
		{Probe{Accelerator: "cpu", TotalRAMGB: 16}, "", "qwen3.5-9b-q4"},
		{Probe{Accelerator: "cpu", TotalRAMGB: 6}, "", "qwen2.5-coder-1.5b-q4"},
		{Probe{Accelerator: "metal", TotalRAMGB: 128}, "", "qwen4-35b-a3b-q4"},
		{Probe{Accelerator: "metal", TotalRAMGB: 24}, "", "qwen4-35b-a3b-iq4"},
		{Probe{Accelerator: "metal", TotalRAMGB: 32}, "", "qwen4-35b-a3b-iq4"},
		{Probe{Accelerator: "metal", TotalRAMGB: 36}, "", "qwen4-35b-a3b-q4"},
		{Probe{Accelerator: "metal", TotalRAMGB: 32}, "completion", "qwen3-coder-30b-a3b-q4"},
	}
	for _, c := range cases {
		if got := Recommend(c.p, false, c.workflow).Primary.Alias; got != c.want {
			t.Errorf("%+v %s: %s", c.p, c.workflow, got)
		}
	}
	for _, m := range []Model{Recommend(Probe{Accelerator: "metal", TotalRAMGB: 128}, true, "").Primary} {
		if m.MLX == "" {
			t.Error("MLX recommendation without MLX build")
		}
	}
	if b := MemoryBudgetGB(Probe{Accelerator: "cuda", VRAMGB: 8, TotalRAMGB: 64}); b != 32 {
		t.Error(b)
	}
}

func TestKnobsAndServerArgs(t *testing.T) {
	q4, _ := FindModel("qwen4-35b-a3b-q4")
	linux := Probe{OS: "linux", Accelerator: "cuda", VRAMGB: 16, TotalRAMGB: 64, CPUs: 16}
	k := ResolveKnobs(linux, &q4, DefaultConfig())
	if k.NCPUMoe != 35 || k.CacheTypeK != "q8_0" || k.Host != "127.0.0.1" || !k.MTP || k.Threads != 14 {
		t.Errorf("%+v", k)
	}
	big := linux
	big.VRAMGB = 48
	if k := ResolveKnobs(big, &q4, DefaultConfig()); k.NCPUMoe != 0 {
		t.Error("experts moved to the CPU although the model fits")
	}
	c := DefaultConfig()
	c.MTP = "off"
	if k := ResolveKnobs(linux, &q4, c); k.MTP {
		t.Error("mtp off ignored")
	}
	mac := ResolveKnobs(Probe{OS: "darwin", Accelerator: "metal", TotalRAMGB: 128, VRAMGB: 128}, &q4, DefaultConfig())
	if mac.NCPUMoe != 0 || mac.Threads != 0 {
		t.Errorf("%+v", mac)
	}
	args := strings.Join(ServerArgs("/m.gguf", "/p.gguf", &q4, k), " ")
	for _, want := range []string{"--host 127.0.0.1", "-fa on", "--mmproj /p.gguf", "--n-cpu-moe 35", "--spec-type draft-mtp", "--load-mode mmap --lazy-mode on", "--temp 1.0", "--reasoning-budget -1"} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in %s", want, args)
		}
	}
	// Qwen3 keeps its own card's thinking temperature.
	dense, _ := FindModel("qwen3.8-27b-q4")
	if a := strings.Join(ServerArgs("/m.gguf", "", &dense, k), " "); !strings.Contains(a, "--temp 0.6") {
		t.Errorf("qwen3.8 sampler: %s", a)
	}
	coder, _ := FindModel("qwen3-coder-30b-a3b-q4")
	k2 := ResolveKnobs(Probe{OS: "darwin", Accelerator: "metal", TotalRAMGB: 64}, &coder, c)
	k2.NoMmap = true
	a2 := strings.Join(ServerArgs("/m", "", &coder, k2), " ")
	if !strings.Contains(a2, "--load-mode none") || strings.Contains(a2, "--no-mmap") || strings.Contains(a2, "--reasoning-budget") {
		t.Error(a2)
	}
	ngl := 0
	c.Override.NGL = &ngl
	if k := ResolveKnobs(linux, &q4, c); k.NGL != 0 {
		t.Error("an override of 0 was ignored")
	}
}

func TestReleaseFlavor(t *testing.T) {
	cases := map[string]string{
		ReleaseFlavor(Probe{Accelerator: "cuda", CUDADriver: 13.0}, "linux", "amd64"):    "ubuntu-cuda-13.5-x64",
		ReleaseFlavor(Probe{Accelerator: "cuda", CUDADriver: 12.08}, "linux", "amd64"):   "ubuntu-cuda-12.8-x64",
		ReleaseFlavor(Probe{Accelerator: "cuda", CUDADriver: 12.04}, "linux", "amd64"):   "ubuntu-vulkan-x64",
		ReleaseFlavor(Probe{Accelerator: "cuda", CUDADriver: 12.04}, "windows", "amd64"): "win-cuda-12.4-x64",
		ReleaseFlavor(Probe{}, "darwin", "arm64"):                                        "macos-arm64",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("%s want %s", got, want)
		}
	}
}

func TestSplitGGUFCountsOnlyWhenComplete(t *testing.T) {
	isolated(t)
	m, _ := FindModel("qwen4-35b-a3b-q4")
	dir := CacheDir(m)
	os.MkdirAll(dir, 0o755)
	first := filepath.Join(dir, "Qwen4-UD-Q4_K_XL-00001-of-00002.gguf")
	os.WriteFile(first, []byte("x"), 0o644)
	if ModelPath(m) != "" {
		t.Error("incomplete split counted")
	}
	os.WriteFile(filepath.Join(dir, "Qwen4-UD-Q4_K_XL-00002-of-00002.gguf"), []byte("x"), 0o644)
	if ModelPath(m) != first {
		t.Error(ModelPath(m))
	}
	if freed := RemoveModel(m); freed != 2 || ModelPath(m) != "" {
		t.Error(freed)
	}
}

func TestConfigEnvOverridesAndSet(t *testing.T) {
	isolated(t)
	t.Setenv("HACKL_RUNTIME", "omlx")
	t.Setenv("HACKL_WORKFLOW", "bogus")
	c := LoadConfig()
	if c.Runtime != "omlx" || c.Workflow != "" {
		t.Errorf("%+v", c)
	}
	if _, err := c.Set("ctx", "65536"); err != nil || *c.Override.Context != 65536 {
		t.Error(err)
	}
	if msg, _ := c.Set("host", "any"); !strings.Contains(msg, "WARNING") {
		t.Error(msg)
	}
	if _, err := c.Set("nope", "1"); err == nil {
		t.Error("unknown key accepted")
	}
	m, _ := FindModel("qwen3.8-27b-q4")
	k := ResolveKnobs(Probe{OS: "darwin"}, &m, DefaultConfig())
	if got := OMLXArgs(m, k); !reflect.DeepEqual(got[:5], []string{"serve", "--model-dir", MLXServeDir(m), "--no-hf-cache", "--host"}) {
		t.Error(got)
	}
}

func TestSelectModelPrefersAnInstalledModel(t *testing.T) {
	isolated(t)
	SaveConfig(func(c *Config) { c.Model = "" })
	m := &Manager{probe: Probe{Accelerator: "metal", TotalRAMGB: 128}}
	m.once.Do(func() {})
	got, err := m.SelectModel("")
	if err != nil || got.Alias != "qwen2.5-coder-1.5b-q4" {
		t.Error(got.Alias, err)
	}
}

func TestDownloadResumesAndUnpackKeepsRelativeLinks(t *testing.T) {
	payload := strings.Repeat("0123456789", 1000)
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f", time.Now(), strings.NewReader(payload))
	})}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	go srv.Serve(l)
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "f.bin")
	os.WriteFile(dest+".part", []byte(payload[:3000]), 0o644)
	if err := Download(context.Background(), "http://"+l.Addr().String()+"/f", dest, nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != payload {
		t.Error("resumed download differs")
	}
	if ShortLabel("unsloth/qwen3.8:27b@128k") != "qwen3.8:27b" || ShortLabel("qwen/qwen3-coder-next:80b-a3b-q4km") != "qwen3-coder-next" {
		t.Error("short labels")
	}
}

func TestFromModelsPrefersLoadedWindow(t *testing.T) {
	for body, want := range map[string]int{
		`{"data":[{"id":"qwen","meta":{"n_ctx":196608,"n_ctx_train":1048576}}]}`: 196608,
		`{"data":[{"id":"q","max_model_len":32000}]}`:                            32000,
		`{"data":[{"id":"q","context_length":262144}]}`:                          262144,
		`{"data":[{"id":"q"}]}`:                                                  0,
	} {
		if got := fromModels([]byte(body)); got != want {
			t.Errorf("fromModels(%s) = %d, want %d", body, got, want)
		}
	}
}

// A gateway such as Slopgate lists its models only for a client with its key.
func TestContextTokensSendsKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"qwen","context_length":262144}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	if n := ContextTokens(context.Background(), srv.URL+"/v1", "qwen", "secret"); n != 262144 {
		t.Fatalf("ContextTokens = %d, want 262144", n)
	}
}

func TestSplashRunsOnRecentAppleSiliconWithTheRightBuild(t *testing.T) {
	for _, c := range []struct {
		p    Probe
		want bool
	}{
		{Probe{OS: "darwin", Arch: "arm64", OSVersion: "26.4"}, true},
		{Probe{OS: "darwin", Arch: "arm64", OSVersion: "27.2.1"}, true},
		{Probe{OS: "darwin", Arch: "arm64", OSVersion: "26.3.1"}, false},
		{Probe{OS: "darwin", Arch: "x64", OSVersion: "26.6"}, false},
		{Probe{OS: "linux", Arch: "arm64", OSVersion: "26.6"}, false},
	} {
		if got := SplashSupported(c.p); got != c.want {
			t.Errorf("%+v: %v", c.p, got)
		}
	}
	if f := SplashFlavor(Probe{GPUName: "Apple M1 Pro"}); f != "m1" {
		t.Error(f)
	}
	if f := SplashFlavor(Probe{GPUName: "Apple M2 Max"}); f != "m1" {
		t.Error(f)
	}
	if f := SplashFlavor(Probe{GPUName: "Apple M3 Ultra"}); f != "upstream" {
		t.Error(f)
	}
	q4, _ := FindModel("qwen4-35b-a3b-iq4")
	argv := strings.Join(SplashArgs("/s", "/m/a-00001-of-00002.gguf", "/d", "", q4, Knobs{Host: "127.0.0.1", Port: 8080}), " ")
	for _, want := range []string{filepath.Join("/s", "install", "launcher.py") + " serve", "--model hackl/qwen4-35b-a3b-iq4", "--served-model-name qwen4-35b-a3b-iq4", "--draft-model /d", "--model-dir /m/a-00001-of-00002.gguf", "--port 8080", "--idle-release off", "--language-only"} {
		if !strings.Contains(argv, want) {
			t.Errorf("missing %q in %s", want, argv)
		}
	}
	coder, _ := FindModel("qwen3-coder-30b-a3b-q4")
	if q4.SplashDraft == "" || coder.SplashDraft != "" {
		t.Error("Splash serves Qwen4 but not Qwen3-Coder")
	}
}

func TestMuseGlimmerRunsInUpstreamSplashOnlyAndIsNeverRecommended(t *testing.T) {
	g, ok := FindModel("muse-glimmer-1.5-30b-int4")
	if !ok {
		t.Fatal("Muse Glimmer missing from the catalog")
	}
	if !SplashServes(g, "upstream") || SplashServes(g, "m1") {
		t.Error("only upstream Splash serves Muse Glimmer")
	}
	if q4, _ := FindModel("qwen4-35b-a3b-iq4"); !SplashServes(q4, "m1") {
		t.Error("the M1 port serves Qwen4")
	}
	args := strings.Join(SamplerArgs(&g, Knobs{}), " ")
	if !strings.Contains(args, "--temp 1.0 --top-p 0.95 --top-k 64") || strings.Contains(args, "draft-mtp") {
		t.Error(args)
	}
	for _, ram := range []float64{24, 32, 64} {
		r := Recommend(Probe{OS: "darwin", Arch: "arm64", TotalRAMGB: ram, Accelerator: "metal"}, false, "agentic")
		if !r.Primary.FIM {
			t.Errorf("%g GB: recommended %s without FIM tokens", ram, r.Primary.Alias)
		}
	}
}

func TestStartupOutputReachesTheLog(t *testing.T) {
	file := filepath.Join(t.TempDir(), "engine.log")
	os.WriteFile(file, []byte("old line\n"), 0o600)
	done := make(chan struct{})
	var got []string
	var mu sync.Mutex
	finished := make(chan struct{})
	go func() {
		follow(file, 9, func(s string) { mu.Lock(); got = append(got, s); mu.Unlock() }, done)
		close(finished)
	}()
	f, _ := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("Downloading draft: 10%\rDownloading draft: 100%\nWarming up · 1 of 16 steps\n")
	f.Close()
	time.Sleep(400 * time.Millisecond)
	close(done)
	<-finished
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, "|") != "Downloading draft: 100%|Warming up · 1 of 16 steps" {
		t.Errorf("%q", got)
	}
}

// A server that dies while `hackl serve` owns it starts again, so a running
// agent turn continues after its retries.
func TestAHostStartsACrashedServerAgain(t *testing.T) {
	events := isolated(t)
	exe, _ := os.Executable()
	var mu sync.Mutex
	var said []string
	h := &Host{Mode: "foreground", Manager: &Manager{ServerBin: exe}}
	if ok, err := h.Listen(context.Background(), "", func(s string) { mu.Lock(); said = append(said, s); mu.Unlock() }); !ok || err != nil {
		t.Fatal(ok, err)
	}
	defer h.Close()
	words := lines(events)
	pid, _ := strconv.Atoi(words[slices.Index(words, "start")+1])
	if p, err := os.FindProcess(pid); err == nil {
		p.Kill()
	}
	deadline := time.Now().Add(15 * time.Second)
	for strings.Count(strings.Join(lines(events), " "), "start") < 2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if n := strings.Count(strings.Join(lines(events), " "), "start"); n != 2 {
		t.Fatalf("%d starts", n)
	}
	for time.Now().Before(deadline) && (ReadState() == nil || !Alive(ReadState().PID)) {
		time.Sleep(100 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(strings.Join(said, "\n"), "exited unexpectedly; starting it again") {
		t.Errorf("%q", said)
	}
}

// A host that closes stops its server; the watch loop must not restart it.
func TestAClosingHostDoesNotRestartItsServer(t *testing.T) {
	isolated(t)
	h := &Host{Mode: "leased", ownsEngine: true, closing: true, closed: make(chan struct{})}
	config.WriteJSONAtomic(config.StateFile(config.EngineState), State{Alias: "a", PID: 999999, Managed: true})
	h.reviveEngine(time.Now())
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.restarting || len(h.restarts) != 0 {
		t.Fatal("restarted the server of a closing host")
	}
}
