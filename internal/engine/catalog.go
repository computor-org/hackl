// Package engine runs a local inference server for Hackl: it probes the
// hardware, recommends and downloads a model, installs a pinned llama.cpp
// build or uses oMLX, starts and stops the server, and shares one server
// between all clients through a lease coordinator.
package engine

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/computor-org/hackl/internal/config"
)

// Model is a catalog entry. Sizes are approximate resident weights in GB.
type Model struct {
	Alias            string  `json:"alias"`
	Repo             string  `json:"repo"`
	Include          string  `json:"include"`
	Quant            string  `json:"quant"`
	ApproxSizeGB     float64 `json:"approxSizeGB"`
	MinRAMGB         float64 `json:"minRamGB"`
	RecommendedRAMGB float64 `json:"recommendedRamGB"`
	Family           string  `json:"family"`
	Kind             string  `json:"kind"`
	FIM              bool    `json:"fim"`
	MMProj           string  `json:"mmproj,omitempty"`
	MTP              bool    `json:"mtp,omitempty"`
	// Engram models read an n-gram table from SSD on demand.
	Engram bool `json:"engram,omitempty"`
	// SplashDraft is the DFlash2 draft repository with which Splash serves
	// the model's family on Apple Silicon; empty when Splash does not.
	SplashDraft string `json:"splashDraft,omitempty"`
	// SplashUpstreamOnly: only the upstream Splash release serves the family.
	SplashUpstreamOnly bool    `json:"splashUpstreamOnly,omitempty"`
	DownloadGB         float64 `json:"downloadGB,omitempty"`
	MLX                string  `json:"mlx,omitempty"`
	License            string  `json:"license"`
	Note               string  `json:"note,omitempty"`
}

// Catalog is ordered small to large; Recommend picks the largest that fits.
var Catalog = []Model{
	{Alias: "qwen2.5-coder-1.5b-q4", Repo: "Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF", MLX: "mlx-community/Qwen2.5-Coder-1.5B-Instruct-4bit", Include: "*-q4_k_m.gguf", Quant: "Q4_K_M", ApproxSizeGB: 1.1, MinRAMGB: 3, RecommendedRAMGB: 4, Family: "qwen-coder", Kind: "coder", FIM: true, License: "Apache-2.0"},
	{Alias: "qwen2.5-coder-3b-q4", Repo: "Qwen/Qwen2.5-Coder-3B-Instruct-GGUF", MLX: "mlx-community/Qwen2.5-Coder-3B-Instruct-4bit", Include: "*-q4_k_m.gguf", Quant: "Q4_K_M", ApproxSizeGB: 2.2, MinRAMGB: 4, RecommendedRAMGB: 5, Family: "qwen-coder", Kind: "coder", FIM: true, License: "Apache-2.0"},
	{Alias: "qwen3.5-4b-q4", Repo: "bartowski/Qwen_Qwen3.5-4B-GGUF", MLX: "mlx-community/Qwen3.5-4B-MLX-4bit", Include: "*Q4_K_M*.gguf", Quant: "Q4_K_M", ApproxSizeGB: 2.8, MinRAMGB: 5, RecommendedRAMGB: 6, Family: "qwen", Kind: "chat", FIM: true, License: "Apache-2.0"},
	{Alias: "qwen2.5-coder-7b-q4", Repo: "Qwen/Qwen2.5-Coder-7B-Instruct-GGUF", MLX: "mlx-community/Qwen2.5-Coder-7B-Instruct-4bit", Include: "*-q4_k_m.gguf", Quant: "Q4_K_M", ApproxSizeGB: 4.7, MinRAMGB: 7, RecommendedRAMGB: 8, Family: "qwen-coder", Kind: "coder", FIM: true, License: "Apache-2.0"},
	{Alias: "qwen3.5-9b-q4", Repo: "bartowski/Qwen_Qwen3.5-9B-GGUF", MLX: "mlx-community/Qwen3.5-9B-4bit", Include: "*Q4_K_M*.gguf", Quant: "Q4_K_M", ApproxSizeGB: 6, MinRAMGB: 8, RecommendedRAMGB: 10, Family: "qwen", Kind: "chat", FIM: true, License: "Apache-2.0", Note: "Preferred over Gemma 12B at ~16 GB: fits better, ships FIM tokens, stronger at code."},
	{Alias: "gemma-12b-q4", Repo: "unsloth/gemma-4-12B-it-GGUF", Include: "*Q4_K_M*.gguf", Quant: "Q4_K_M", ApproxSizeGB: 7.3, MinRAMGB: 10, RecommendedRAMGB: 12, Family: "gemma", Kind: "chat", License: "Gemma", Note: "Chat-only (no FIM). Repo verified at install time."},
	{Alias: "gpt-oss-20b", Repo: "ggml-org/gpt-oss-20b-GGUF", Include: "*mxfp4*.gguf", Quant: "MXFP4", ApproxSizeGB: 11.3, MinRAMGB: 13, RecommendedRAMGB: 16, Family: "gpt-oss", Kind: "moe", License: "Apache-2.0", Note: "MoE ~3.6B active, GPU-friendly. No FIM, no MTP."},
	{Alias: "qwen4-35b-a3b-iq4", Repo: "unsloth/Qwen4-35B-A3B-GGUF", Include: "*UD-IQ4_XS*.gguf", Quant: "UD-IQ4_XS", ApproxSizeGB: 20.5, DownloadGB: 32, MinRAMGB: 18, RecommendedRAMGB: 21, Family: "qwen", Kind: "moe", FIM: true, MMProj: "mmproj-F16.gguf", MTP: true, Engram: true, SplashDraft: "incoai/Qwen4-35B-A3B-DFlash2", License: "Apache-2.0", Note: "MoE, 3B active. The 11.5 GB n-gram table stays on SSD, so 20.5 GB are resident. Fits a 24 GB Mac."},
	{Alias: "qwen3-coder-30b-a3b-q4", Repo: "unsloth/Qwen3-Coder-30B-A3B-Instruct-GGUF", MLX: "mlx-community/Qwen3-Coder-30B-A3B-Instruct-4bit", Include: "*UD-Q4_K_XL*.gguf", Quant: "UD-Q4_K_XL", ApproxSizeGB: 17.7, MinRAMGB: 20, RecommendedRAMGB: 22, Family: "qwen-coder", Kind: "moe", FIM: true, License: "Apache-2.0", Note: "MoE, 3.3B active, no reasoning phase. Best FIM pass rate in Hackl's HumanEval single-line test (92.2 %)."},
	{Alias: "qwen3.8-27b-q4", Repo: "bartowski/Qwen3.8-27B-GGUF", MLX: "mlx-community/Qwen3.8-27B-4bit", Include: "*Q4_K_M*.gguf", Quant: "Q4_K_M", ApproxSizeGB: 17.1, MinRAMGB: 20, RecommendedRAMGB: 22, Family: "qwen", Kind: "chat", FIM: true, MMProj: "mmproj-*f16.gguf", SplashDraft: "incoai/Qwen3.8-27B-DFlash2", License: "Apache-2.0", Note: "Dense 27B Q4: the largest catalog model for a 32 GB Mac, with chat, vision and FIM support."},
	{Alias: "muse-glimmer-1.5-30b-int4", Repo: "meta-models/Muse-Glimmer-1.5-30B-GGUF", Include: "Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf", Quant: "INT4-Q4_K", ApproxSizeGB: 15.7, MinRAMGB: 19, RecommendedRAMGB: 22, Family: "muse-glimmer", Kind: "chat", MMProj: "mmproj-Muse-Glimmer-1.5-30B-INT4.gguf", SplashDraft: "meta-models/Muse-Glimmer-1.5-30B-assistant", SplashUpstreamOnly: true, License: "Apache-2.0", Note: "Meta's dense 30B, trained for INT4, with images and video. No FIM tokens, so autocomplete needs a second model."},
	{Alias: "qwen3.6-35b-a3b-q4", Repo: "unsloth/Qwen3.6-35B-A3B-GGUF", MLX: "mlx-community/Qwen3.6-35B-A3B-4bit", Include: "*UD-Q4_K_XL*.gguf", Quant: "UD-Q4_K_XL", ApproxSizeGB: 23, MinRAMGB: 22, RecommendedRAMGB: 26, Family: "qwen", Kind: "moe", FIM: true, MMProj: "mmproj-BF16.gguf", SplashDraft: "incoai/Qwen3.6-35B-A3B-DFlash2", License: "Apache-2.0", Note: "MoE, 3B active, without an n-gram table. For llama.cpp builds that predate Qwen4."},
	{Alias: "qwen4-35b-a3b-q4", Repo: "unsloth/Qwen4-35B-A3B-GGUF", MLX: "mlx-community/Qwen4-35B-A3B-oQ4e-mtp", Include: "*UD-Q4_K_XL*.gguf", Quant: "UD-Q4_K_XL", ApproxSizeGB: 24.7, DownloadGB: 36.2, MinRAMGB: 24, RecommendedRAMGB: 30, Family: "qwen", Kind: "moe", FIM: true, MMProj: "mmproj-F16.gguf", MTP: true, Engram: true, SplashDraft: "incoai/Qwen4-35B-A3B-DFlash2", License: "Apache-2.0", Note: "MoE, 3B active, n-gram table on SSD. Beats Qwen3.8 27B on Qwen's agentic benchmarks and decodes about 3x faster."},
}

// FindModel looks an alias up.
func FindModel(alias string) (Model, bool) {
	for _, m := range Catalog {
		if m.Alias == alias {
			return m, true
		}
	}
	return Model{}, false
}

// Probe describes the machine.
type Probe struct {
	OS          string  `json:"platform"`
	Arch        string  `json:"arch"`
	CPUs        int     `json:"cpuCount"`
	TotalRAMGB  float64 `json:"totalRamGB"`
	FreeRAMGB   float64 `json:"freeRamGB"`
	Accelerator string  `json:"accelerator"`
	VRAMGB      float64 `json:"vramGB,omitempty"`
	GPUName     string  `json:"gpuName,omitempty"`
	// OSVersion is the macOS release, which decides whether Splash runs.
	OSVersion string `json:"osVersion,omitempty"`
	// CUDADriver is the highest CUDA version the driver supports, as
	// major + minor/100 (12.8 is 12.08), so 12.10 sorts above 12.9.
	CUDADriver float64 `json:"cudaDriverVersion,omitempty"`
}

// MemoryBudgetGB is the memory usable for weights. Dedicated GPUs are bound
// by VRAM; unified memory and CPU decode leave room for the OS and KV cache.
func MemoryBudgetGB(p Probe) float64 {
	if p.Accelerator == "cuda" || p.Accelerator == "rocm" {
		// A MoE with CPU offload can exceed VRAM, so allow VRAM plus half the RAM.
		return max(p.VRAMGB, float64(int(p.TotalRAMGB*0.5)))
	}
	return max(2, p.TotalRAMGB-3)
}

// Recommendation is the suggested model and alternatives.
type Recommendation struct {
	Primary      Model   `json:"primary"`
	Alternatives []Model `json:"alternatives"`
	BudgetGB     float64 `json:"budgetGB"`
	Reason       string  `json:"reason"`
}

// Recommend picks a model. Autocomplete reuses the chat model, so the largest
// model with infill tokens wins over a larger chat-only one. Without agent
// work, a Coder model is the stronger single model.
func Recommend(p Probe, requireMLX bool, workflow string) Recommendation {
	budget := MemoryBudgetGB(p)
	var sorted []Model
	for _, m := range Catalog {
		if !requireMLX || m.MLX != "" {
			sorted = append(sorted, m)
		}
	}
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].RecommendedRAMGB < sorted[j-1].RecommendedRAMGB; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	var fits, fim, coder []Model
	for _, m := range sorted {
		if m.RecommendedRAMGB <= budget {
			fits = append(fits, m)
			if m.FIM {
				fim = append(fim, m)
				if workflow == "completion" && m.Family == "qwen-coder" {
					coder = append(coder, m)
				}
			}
		}
	}
	primary := sorted[0]
	for _, list := range [][]Model{fits, fim, coder} {
		if len(list) > 0 {
			primary = list[len(list)-1]
		}
	}
	// Qwen4 beats the larger Qwen3.8-27B and Qwen3.6-35B-A3B on Qwen's agentic
	// benchmarks, so the largest Qwen4 build that fits wins agent work.
	if len(coder) == 0 {
		for i := len(fim) - 1; i >= 0; i-- {
			if fim[i].Engram {
				primary = fim[i]
				break
			}
		}
	}
	accel := p.Accelerator
	if p.VRAMGB > 0 {
		accel += fmt.Sprintf(", %g GiB VRAM", p.VRAMGB)
	}
	reason := fmt.Sprintf("~%g GiB usable for weights (%s).", budget, accel)
	if primary.RecommendedRAMGB > budget {
		reason = fmt.Sprintf("~%g GiB usable (%s) is below any catalog model's recommended size; expect slow or limited output.", budget, accel)
	}
	var alts []Model
	for _, m := range sorted {
		if m.Alias != primary.Alias && m.RecommendedRAMGB <= budget+8 {
			alts = append(alts, m)
		}
	}
	if len(alts) > 3 {
		alts = alts[len(alts)-3:]
	}
	return Recommendation{Primary: primary, Alternatives: alts, BudgetGB: budget, Reason: reason}
}

// Knobs are one llama-server launch's parameters.
type Knobs struct {
	Host            string `json:"host"`
	Port            int    `json:"port"`
	Context         int    `json:"context"`
	NCPUMoe         int    `json:"nCpuMoe"`
	NGL             int    `json:"ngl"`
	UBatch          int    `json:"ubatch,omitempty"`
	Batch           int    `json:"batch"`
	CacheTypeK      string `json:"cacheTypeK"`
	CacheTypeV      string `json:"cacheTypeV"`
	Threads         int    `json:"threads,omitempty"`
	ThreadsHTTP     int    `json:"threadsHttp,omitempty"`
	ReasoningBudget int    `json:"reasoningBudget"`
	Parallel        int    `json:"parallel"`
	FlashAttn       bool   `json:"flashAttn"`
	MTP             bool   `json:"mtp"`
	SpecDraftNMax   int    `json:"specDraftNMax"`
	MMProj          bool   `json:"mmproj"`
	MMProjOffload   bool   `json:"mmprojOffload"`
	ServedAlias     string `json:"servedAlias"`
	TensorSplit     string `json:"tensorSplit,omitempty"`
	NoMmap          bool   `json:"noMmap"`
	Fit             string `json:"fit"`
	CacheReuse      int    `json:"cacheReuse"`
}

// Overrides are the knobs a user set; nil keeps the hardware default.
type Overrides struct {
	Host            *string `json:"host,omitempty"`
	Port            *int    `json:"port,omitempty"`
	Context         *int    `json:"context,omitempty"`
	NCPUMoe         *int    `json:"nCpuMoe,omitempty"`
	NGL             *int    `json:"ngl,omitempty"`
	UBatch          *int    `json:"ubatch,omitempty"`
	Batch           *int    `json:"batch,omitempty"`
	CacheTypeK      *string `json:"cacheTypeK,omitempty"`
	CacheTypeV      *string `json:"cacheTypeV,omitempty"`
	Threads         *int    `json:"threads,omitempty"`
	ThreadsHTTP     *int    `json:"threadsHttp,omitempty"`
	ReasoningBudget *int    `json:"reasoningBudget,omitempty"`
	Parallel        *int    `json:"parallel,omitempty"`
	FlashAttn       *bool   `json:"flashAttn,omitempty"`
	MTP             *bool   `json:"mtp,omitempty"`
	SpecDraftNMax   *int    `json:"specDraftNMax,omitempty"`
	MMProj          *bool   `json:"mmproj,omitempty"`
	MMProjOffload   *bool   `json:"mmprojOffload,omitempty"`
	ServedAlias     *string `json:"servedAlias,omitempty"`
	TensorSplit     *string `json:"tensorSplit,omitempty"`
	NoMmap          *bool   `json:"noMmap,omitempty"`
	Fit             *string `json:"fit,omitempty"`
	CacheReuse      *int    `json:"cacheReuse,omitempty"`
}

// Config is the "engine" block of the global config: overrides only, so the
// hardware defaults follow the hardware.
type Config struct {
	Model    string               `json:"model,omitempty"`
	Runtime  string               `json:"runtime,omitempty"`
	Workflow string               `json:"workflow,omitempty"`
	Host     string               `json:"host"`
	Port     int                  `json:"port"`
	MMProj   string               `json:"mmproj"`
	MTP      string               `json:"mtp"`
	Override Overrides            `json:"overrides"`
	PerModel map[string]Overrides `json:"perModel"`
}

// DefaultConfig is used when the config has no engine block.
func DefaultConfig() Config {
	return Config{Host: "127.0.0.1", Port: 8080, MMProj: "auto", MTP: "auto", PerModel: map[string]Overrides{}}
}

func ptr[T any](v T) *T { return &v }

var moeAlias = regexp.MustCompile(`-a\d+b`)

// isMoe: experts on the CPU cost a factor of about six in decode speed, so
// they move there only when weights plus KV cache exceed the VRAM.
func isMoe(m *Model) bool { return m != nil && (m.Kind == "moe" || moeAlias.MatchString(m.Alias)) }

// ResolveKnobs computes hardware defaults and layers the overrides on top.
func ResolveKnobs(p Probe, m *Model, c Config) Knobs {
	mac := p.OS == "darwin"
	budget := MemoryBudgetGB(p)
	size := 0.0
	if m != nil {
		size = m.ApproxSizeGB
	}
	fits := m != nil && p.VRAMGB > 0 && m.ApproxSizeGB+3 <= p.VRAMGB
	k := Knobs{Host: c.Host, Port: c.Port, Context: 131072, NGL: 99, Batch: 2048,
		// Q8 KV is the quality-first default; constrained machines override it.
		CacheTypeK: "q8_0", CacheTypeV: "q8_0", ReasoningBudget: -1, Parallel: 1, FlashAttn: true,
		MTP:           tri(c.MTP, m != nil && m.MTP, budget-size >= 1),
		SpecDraftNMax: 2,
		MMProj:        tri(c.MMProj, m != nil && m.MMProj != "", budget-size >= 2),
		MMProjOffload: !(mac && p.TotalRAMGB < 64), ServedAlias: "qwen", Fit: "on", CacheReuse: 256}
	if k.Host == "" {
		k.Host = "127.0.0.1"
	}
	if k.Port == 0 {
		k.Port = 8080
	}
	if !mac {
		k.UBatch, k.Threads, k.ThreadsHTTP = 1024, max(2, p.CPUs-2), 4
		if isMoe(m) && !fits {
			k.NCPUMoe = 35
		}
	}
	k = overlay(k, c.Override)
	if m != nil {
		k = overlay(k, c.PerModel[m.Alias])
	}
	return k
}

func tri(state string, supported, auto bool) bool {
	if !supported {
		return false
	}
	switch state {
	case "on":
		return true
	case "off":
		return false
	}
	return auto
}

func put[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

// overlay copies the set fields of o onto k.
func overlay(k Knobs, o Overrides) Knobs {
	put(&k.Host, o.Host)
	put(&k.Port, o.Port)
	put(&k.Context, o.Context)
	put(&k.NCPUMoe, o.NCPUMoe)
	put(&k.NGL, o.NGL)
	put(&k.UBatch, o.UBatch)
	put(&k.Batch, o.Batch)
	put(&k.CacheTypeK, o.CacheTypeK)
	put(&k.CacheTypeV, o.CacheTypeV)
	put(&k.Threads, o.Threads)
	put(&k.ThreadsHTTP, o.ThreadsHTTP)
	put(&k.ReasoningBudget, o.ReasoningBudget)
	put(&k.Parallel, o.Parallel)
	put(&k.FlashAttn, o.FlashAttn)
	put(&k.MTP, o.MTP)
	put(&k.SpecDraftNMax, o.SpecDraftNMax)
	put(&k.MMProj, o.MMProj)
	put(&k.MMProjOffload, o.MMProjOffload)
	put(&k.ServedAlias, o.ServedAlias)
	put(&k.TensorSplit, o.TensorSplit)
	put(&k.NoMmap, o.NoMmap)
	put(&k.Fit, o.Fit)
	put(&k.CacheReuse, o.CacheReuse)
	return k
}

// Set applies one `key value` engine setting, as /set and the engine panel do.
func (c *Config) Set(key, value string) (string, error) {
	num := func(dst **int) (string, error) {
		n, err := strconv.Atoi(value)
		if err != nil {
			return "", fmt.Errorf("invalid number: %s", value)
		}
		*dst = &n
		return fmt.Sprintf("%s = %d", key, n), nil
	}
	triState := func(v string) string {
		if v == "on" || v == "off" {
			return v
		}
		return "auto"
	}
	switch key {
	case "model":
		c.Model = value
		return "model = " + value, nil
	case "workflow":
		if value != "agentic" && value != "completion" {
			return "", fmt.Errorf("workflow must be agentic or completion, not %s", value)
		}
		c.Workflow = value
		return "workflow = " + value, nil
	case "runtime":
		if value != "llama.cpp" && value != "omlx" && value != "splash" {
			return "", fmt.Errorf("runtime must be llama.cpp, omlx or splash, not %s", value)
		}
		c.Runtime = value
		return "runtime = " + value, nil
	case "host":
		h := map[string]string{"loopback": "127.0.0.1", "localhost": "127.0.0.1", "any": "0.0.0.0"}[value]
		if h == "" {
			h = value
		}
		c.Host = h
		if h == "0.0.0.0" {
			return "host = 0.0.0.0  WARNING: reachable beyond localhost", nil
		}
		return "host = " + h, nil
	case "port":
		n, err := strconv.Atoi(value)
		if err != nil {
			return "", fmt.Errorf("invalid number: %s", value)
		}
		c.Port = n
		return fmt.Sprintf("port = %d", n), nil
	case "ctx", "context":
		return num(&c.Override.Context)
	case "ngl":
		return num(&c.Override.NGL)
	case "n-cpu-moe":
		return num(&c.Override.NCPUMoe)
	case "threads":
		return num(&c.Override.Threads)
	case "kv":
		c.Override.CacheTypeK, c.Override.CacheTypeV = ptr(value), ptr(value)
		return "kv = " + value, nil
	case "mtp":
		c.MTP = triState(value)
		return "mtp = " + c.MTP, nil
	case "mmproj":
		c.MMProj = triState(value)
		return "mmproj = " + c.MMProj, nil
	}
	return "", fmt.Errorf("unknown key: %s (model, runtime, workflow, host, port, ctx, ngl, n-cpu-moe, threads, kv, mtp, mmproj)", key)
}

// LoadConfig reads the engine block plus HACKL_RUNTIME and HACKL_WORKFLOW.
func LoadConfig() Config {
	c := DefaultConfig()
	var file struct {
		Engine *Config `json:"engine"`
	}
	file.Engine = &c
	config.ReadJSON(config.Path(), &file)
	if c.PerModel == nil {
		c.PerModel = map[string]Overrides{}
	}
	if r := strings.TrimSpace(os.Getenv("HACKL_RUNTIME")); r == "llama.cpp" || r == "omlx" || r == "splash" {
		c.Runtime = r
	} else if c.Runtime != "" && c.Runtime != "llama.cpp" && c.Runtime != "omlx" && c.Runtime != "splash" {
		c.Runtime = ""
	}
	if w := strings.TrimSpace(os.Getenv("HACKL_WORKFLOW")); w == "agentic" || w == "completion" {
		c.Workflow = w
	} else if c.Workflow != "" && c.Workflow != "agentic" && c.Workflow != "completion" {
		c.Workflow = ""
	}
	return c
}

// SaveConfig changes the engine block and keeps the rest of the config.
func SaveConfig(mutate func(*Config)) (Config, error) {
	full := map[string]any{}
	config.ReadJSON(config.Path(), &full)
	c := DefaultConfig()
	var file struct {
		Engine *Config `json:"engine"`
	}
	file.Engine = &c
	config.ReadJSON(config.Path(), &file)
	mutate(&c)
	full["engine"] = c
	return c, config.WriteJSONAtomic(config.Path(), full)
}

// SamplerArgs are the blessed sampler presets per family. Qwen's thinking
// preset for precise coding is the default for agent loops.
func SamplerArgs(m *Model, k Knobs) []string {
	family := ""
	if m != nil {
		family = m.Family
	}
	switch family {
	case "gpt-oss":
		return []string{"--temp", "1.0", "--top-p", "1.0", "--top-k", "40", "--min-p", "0", "--presence-penalty", "0.0", "--repeat-penalty", "1.0", "--reasoning-format", "none", "--no-context-shift"}
	case "gemma":
		return []string{"--temp", "1.0", "--top-p", "0.95", "--top-k", "40", "--min-p", "0", "--presence-penalty", "0.0", "--repeat-penalty", "1.0", "--no-context-shift"}
	case "muse-glimmer":
		// The model card's preset; its chat template handles reasoning.
		return []string{"--temp", "1.0", "--top-p", "0.95", "--top-k", "64", "--min-p", "0", "--presence-penalty", "0.0", "--repeat-penalty", "1.0", "--no-context-shift"}
	case "qwen-coder":
		// Coder models answer without a reasoning phase.
		return []string{"--temp", "0.7", "--top-p", "0.8", "--top-k", "20", "--min-p", "0", "--presence-penalty", "0.0", "--repeat-penalty", "1.05", "--no-context-shift"}
	}
	// Qwen4's card asks for temperature 1.0 while thinking, Qwen3's for 0.6.
	temp := "0.6"
	if m != nil && strings.HasPrefix(m.Alias, "qwen4") {
		temp = "1.0"
	}
	args := []string{"--temp", temp, "--top-p", "0.95", "--top-k", "20", "--min-p", "0", "--presence-penalty", "0.0", "--repeat-penalty", "1.0",
		"--reasoning-format", "deepseek", "--reasoning-budget", strconv.Itoa(k.ReasoningBudget), "--no-context-shift"}
	if k.MTP {
		args = append(args, "--spec-type", "draft-mtp", "--spec-draft-n-max", strconv.Itoa(k.SpecDraftNMax), "--cache-type-k-draft", k.CacheTypeK, "--cache-type-v-draft", k.CacheTypeV)
	}
	return args
}
