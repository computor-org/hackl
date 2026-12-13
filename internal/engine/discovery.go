package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/computor-org/hackl/internal/chat"
)

// Candidate is a local server port Hackl looks at.
type Candidate struct {
	Name, Endpoint string
}

// LocalCandidates are the usual local servers.
var LocalCandidates = []Candidate{
	{"llama.cpp", "http://localhost:8080/v1"},
	{"llama.cpp (8081)", "http://localhost:8081/v1"},
	{"LM Studio", "http://localhost:1234/v1"},
	{"oMLX", "http://localhost:8000/v1"},
	{"Strata", "http://localhost:8095/v1"},
	{"Ollama", "http://localhost:11434/v1"},
}

const (
	defaultEndpoint = "http://localhost:8080/v1"
	// DefaultChatModel is what servers that list no models accept.
	DefaultChatModel = "local-model"
	probeTimeout     = 600 * time.Millisecond
	// ConfiguredProbeTimeout: a named endpoint may be remote or cold-starting,
	// and waiting a few seconds once is cheaper than chatting with a wrong model.
	ConfiguredProbeTimeout = 5 * time.Second
)

// Target is the endpoint and model a conversation uses.
type Target struct {
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`
}

type probed struct {
	endpoint     string
	model        string
	authRejected bool
	status       int
	timedOut     bool
}

func get(ctx context.Context, u, key string, timeout time.Duration) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, nil, err
	}
	if k := strings.TrimSpace(key); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp, body, err
}

var embedding = regexp.MustCompile(`(?i)(^|[-_/.])(text-)?embed(ding)?s?([-_/.]|$)|nomic-embed|bge-|e5-|gte-`)

func modelIDs(body []byte) []string {
	var p struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			Model string `json:"model"`
			Name  string `json:"name"`
		} `json:"models"`
	}
	if json.Unmarshal(body, &p) != nil {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			ids = append(ids, s)
		}
	}
	for _, d := range p.Data {
		add(d.ID)
	}
	for _, m := range p.Models {
		add(m.Model)
		add(m.Name)
	}
	return ids
}

// firstChatModel skips embedding models unless nothing else is listed.
func firstChatModel(ids []string) string {
	for _, id := range ids {
		if !embedding.MatchString(id) {
			return id
		}
	}
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}

var availableList = regexp.MustCompile(`(?i)available:\s*([^)]+)`)

func probe(ctx context.Context, endpoint, key string, timeout time.Duration) *probed {
	base := chat.NormalizeEndpoint(endpoint)
	resp, body, err := get(ctx, base+"/models", key, timeout)
	if err != nil {
		var ue *url.Error
		if timeout != probeTimeout && errors.As(err, &ue) && ue.Timeout() {
			return &probed{endpoint: base, timedOut: true}
		}
		return probeHealth(ctx, base)
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		// A health probe would hide a key problem behind a healthy fallback.
		return &probed{endpoint: base, authRejected: true, status: resp.StatusCode}
	}
	if resp.StatusCode != 200 {
		if m := availableList.FindStringSubmatch(string(body)); m != nil {
			for _, s := range strings.Split(m[1], ",") {
				if s = strings.TrimRight(strings.TrimSpace(s), ")."); s != "" {
					return &probed{endpoint: base, model: s}
				}
			}
		}
		return probeHealth(ctx, base)
	}
	ids := modelIDs(body)
	model := firstChatModel(ids)
	if len(ids) > 1 {
		if loaded := loadedLMStudioModel(ctx, base, key); loaded != "" {
			model = loaded
		}
	}
	return &probed{endpoint: base, model: model}
}

func probeHealth(ctx context.Context, base string) *probed {
	root := strings.TrimSuffix(base, "/v1")
	for _, u := range []string{root + "/health", base + "/props", root + "/props"} {
		if resp, _, err := get(ctx, u, "", probeTimeout); err == nil && resp.StatusCode == 200 {
			return &probed{endpoint: base}
		}
	}
	return nil
}

// loadedLMStudioModel: LM Studio lists downloaded but unloaded models in
// /v1/models; /api/v0/models says which one is loaded.
func loadedLMStudioModel(ctx context.Context, base, key string) string {
	resp, body, err := get(ctx, strings.TrimSuffix(base, "/v1")+"/api/v0/models", key, probeTimeout)
	if err != nil || resp.StatusCode != 200 {
		return ""
	}
	var p struct {
		Data []struct {
			ID, State, Type string
		} `json:"data"`
	}
	json.Unmarshal(body, &p)
	for _, m := range p.Data {
		if m.State == "loaded" && (m.Type == "llm" || m.Type == "vlm") {
			return m.ID
		}
	}
	return ""
}

// ResolveTarget picks the endpoint and model. An explicit model wins: a
// routed gateway lists several, and the first is not necessarily for chat.
func ResolveTarget(ctx context.Context, endpoint string, configured bool, model, key string, candidates []Candidate) (Target, error) {
	ep := chat.NormalizeEndpoint(endpoint)
	model = strings.TrimSpace(model)
	if configured && ep != "" {
		if model != "" {
			return Target{ep, model}, nil
		}
		p := probe(ctx, ep, key, ConfiguredProbeTimeout)
		switch {
		case p != nil && p.model != "":
			return Target{ep, p.model}, nil
		case p != nil && p.authRejected:
			return Target{}, fmt.Errorf("%s refused the request with HTTP %d: no API key or a wrong API key was sent. "+
				"Set the key with \"Hackl: Set API Key\", --api-key or HACKL_API_KEY, or set a model with hackl.model, --model or HACKL_MODEL.", ep, p.status)
		case p != nil && p.timedOut:
			return Target{}, fmt.Errorf("The model list from %s did not arrive within %d s. Set the model with hackl.model, --model or HACKL_MODEL.", ep, int(ConfiguredProbeTimeout.Seconds()))
		}
		// An offline endpoint fails in the chat request with its real error.
		return Target{ep, DefaultChatModel}, nil
	}
	if candidates == nil {
		candidates = LocalCandidates
	}
	for _, c := range candidates {
		if p := probe(ctx, c.Endpoint, "", probeTimeout); p != nil {
			if model == "" {
				model = p.model
			}
			if model == "" {
				model = DefaultChatModel
			}
			return Target{p.endpoint, model}, nil
		}
	}
	if model == "" {
		model = DefaultChatModel
	}
	return Target{defaultEndpoint, model}, nil
}

// ListModels returns every model id an endpoint lists.
func ListModels(ctx context.Context, endpoint, key string) []string {
	resp, body, err := get(ctx, chat.NormalizeEndpoint(endpoint)+"/models", key, probeTimeout)
	if err != nil || resp.StatusCode != 200 {
		return nil
	}
	return modelIDs(body)
}

// NonLocal reports an endpoint outside this machine. One without a host it
// cannot place counts as outside, so privacy gates fail closed.
func NonLocal(endpoint string) bool {
	e := strings.TrimSpace(endpoint)
	u, err := url.Parse(e)
	if err != nil || u.Host == "" {
		return e != ""
	}
	h := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	return !(h == "localhost" || h == "::1" || strings.HasPrefix(h, "127."))
}

// ProbeResult describes one candidate.
type ProbeResult struct {
	Candidate string `json:"candidate"`
	Endpoint  string `json:"endpoint"`
	OK        bool   `json:"ok"`
	Model     string `json:"model,omitempty"`
	Ctx       int    `json:"ctx,omitempty"`
	LatencyMS int64  `json:"latencyMs"`
}

// ProbeAll probes candidates concurrently.
func ProbeAll(ctx context.Context, candidates []Candidate, key string) []ProbeResult {
	out := make([]ProbeResult, len(candidates))
	var wg sync.WaitGroup
	for i, c := range candidates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			r := ProbeResult{Candidate: c.Name, Endpoint: c.Endpoint}
			if p := probe(ctx, c.Endpoint, key, probeTimeout); p != nil {
				r.OK, r.Endpoint, r.Model = true, p.endpoint, p.model
				r.Ctx = ContextTokens(ctx, p.endpoint, "", key)
			}
			r.LatencyMS = time.Since(start).Milliseconds()
			out[i] = r
		}()
	}
	wg.Wait()
	return out
}

// ContextTokens reads the server's context size from llama.cpp's /props,
// LM Studio's loaded context, or a model listing; 0 when none says. Gateways
// such as Slopgate list models only for a client with its key.
func ContextTokens(ctx context.Context, endpoint, preferred, key string) int {
	base := chat.NormalizeEndpoint(endpoint)
	root := strings.TrimSuffix(base, "/v1")
	for _, u := range []string{base + "/props", root + "/props"} {
		if n := fetchNumber(ctx, u, key, fromProps); n > 0 {
			return n
		}
	}
	if n := fetchNumber(ctx, root+"/api/v0/models", key, func(b []byte) int {
		var p struct {
			Data []struct {
				ID     string  `json:"id"`
				Loaded float64 `json:"loaded_context_length"`
				Max    float64 `json:"max_context_length"`
			} `json:"data"`
		}
		json.Unmarshal(b, &p)
		for pass := 0; pass < 2; pass++ {
			for _, m := range p.Data {
				if pass == 0 && preferred != "" && m.ID != preferred {
					continue
				}
				if m.Loaded > 0 {
					return int(m.Loaded)
				}
				if m.Max > 0 {
					return int(m.Max)
				}
			}
		}
		return 0
	}); n > 0 {
		return n
	}
	return fetchNumber(ctx, base+"/models", key, fromModels)
}

func fetchNumber(ctx context.Context, u, key string, extract func([]byte) int) int {
	resp, body, err := get(ctx, u, key, probeTimeout)
	if err != nil || resp.StatusCode != 200 {
		return 0
	}
	return extract(body)
}

func fromProps(b []byte) int {
	var p struct {
		NCtx     float64 `json:"n_ctx"`
		Settings struct {
			NCtx   float64 `json:"n_ctx"`
			Params struct {
				NCtx float64 `json:"n_ctx"`
			} `json:"params"`
		} `json:"default_generation_settings"`
	}
	json.Unmarshal(b, &p)
	return int(max(p.NCtx, max(p.Settings.NCtx, p.Settings.Params.NCtx)))
}

func fromModels(b []byte) int {
	type entry struct {
		NCtx      float64 `json:"n_ctx"`
		NCtxTrain float64 `json:"n_ctx_train"`
		MaxLen    float64 `json:"max_model_len"`
		Context   float64 `json:"context_length"`
		Window    float64 `json:"context_window"`
		Meta      struct {
			NCtx      float64 `json:"n_ctx"`
			NCtxTrain float64 `json:"n_ctx_train"`
			Context   float64 `json:"context_length"`
		} `json:"meta"`
	}
	var p struct {
		Data   []entry `json:"data"`
		Models []entry `json:"models"`
	}
	json.Unmarshal(b, &p)
	for _, m := range append(p.Data, p.Models...) {
		for _, v := range []float64{m.NCtx, m.Meta.NCtx, m.MaxLen, m.Context, m.Window, m.Meta.Context, m.NCtxTrain, m.Meta.NCtxTrain} {
			if v > 0 {
				return int(v)
			}
		}
	}
	return 0
}

// Detected is the first reachable local server, managed when Hackl started it.
type Detected struct {
	Endpoint string `json:"endpoint"`
	Model    string `json:"model,omitempty"`
	Ctx      int    `json:"ctx,omitempty"`
	Managed  bool   `json:"managed"`
}

// Candidates adds the managed server's port to the usual ones.
func Candidates() []Candidate {
	list := append([]Candidate(nil), LocalCandidates...)
	if s := ReadState(); s != nil {
		host := s.Host
		if host == "0.0.0.0" {
			host = "127.0.0.1"
		}
		ep := fmt.Sprintf("http://%s:%d/v1", host, s.Port)
		found := false
		for _, c := range list {
			found = found || c.Endpoint == ep
		}
		if !found {
			list = append([]Candidate{{"hackl-managed", ep}}, list...)
		}
	}
	return list
}

// DetectServer finds the first reachable server. A server someone else
// runs is adopted read-only and never stopped.
func DetectServer(ctx context.Context) *Detected {
	for _, r := range ProbeAll(ctx, Candidates(), "") {
		if !r.OK {
			continue
		}
		s := ReadState()
		managed := s != nil && Alive(s.PID) && strings.Contains(r.Endpoint, fmt.Sprintf(":%d", s.Port))
		return &Detected{Endpoint: r.Endpoint, Model: r.Model, Ctx: r.Ctx, Managed: managed}
	}
	return nil
}
