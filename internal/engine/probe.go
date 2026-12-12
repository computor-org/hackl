package engine

import (
	"context"
	"math"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func gib(bytes uint64) float64 { return math.Round(float64(bytes)/(1<<30)*10) / 10 }

func output(name string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return string(out), err == nil
}

// CommandExists reports a program on PATH.
func CommandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// ParseNvidiaSMI reads `nvidia-smi --query-gpu=name,memory.total
// --format=csv,noheader,nounits`, one line per GPU. llama.cpp splits layers
// over all GPUs, so the usable VRAM is their sum.
func ParseNvidiaSMI(out string) (vramGB float64, name string, count int) {
	mib := 0.0
	var names []string
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(strings.TrimSpace(line), ",")
		if len(parts) < 2 {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(parts[len(parts)-1]), 64)
		if err != nil || v <= 0 {
			continue
		}
		mib += v
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		names = append(names, strings.Join(parts[:len(parts)-1], ", "))
	}
	if len(names) == 0 {
		return 0, "", 0
	}
	same := len(names) > 1
	for _, n := range names {
		same = same && n == names[0]
	}
	name = strings.Join(names, " + ")
	if same {
		name = strconv.Itoa(len(names)) + "x " + names[0]
	}
	return math.Round(mib/1024*10) / 10, name, len(names)
}

var cudaVersion = regexp.MustCompile(`CUDA (?:UMD )?Version:\s*(\d+)\.(\d+)`)

// ParseCUDADriver reads "CUDA Version: 12.8" from nvidia-smi's banner as
// major + minor/100.
func ParseCUDADriver(out string) float64 {
	m := cudaVersion.FindStringSubmatch(out)
	if m == nil {
		return 0
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return float64(major) + float64(minor)/100
}

// ProbeSystem looks at CPUs, memory and the GPU.
func ProbeSystem() Probe {
	total, free := memory()
	p := Probe{OS: runtime.GOOS, Arch: nodeArch(), CPUs: runtime.NumCPU(), TotalRAMGB: gib(total), FreeRAMGB: gib(free), Accelerator: "cpu"}
	if out, ok := output("nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader,nounits"); ok {
		if vram, name, n := ParseNvidiaSMI(out); n > 0 {
			p.Accelerator, p.VRAMGB, p.GPUName = "cuda", vram, name
			banner, _ := output("nvidia-smi")
			p.CUDADriver = ParseCUDADriver(banner)
			return p
		}
	}
	if p.OS == "darwin" && runtime.GOARCH == "arm64" {
		p.Accelerator, p.VRAMGB, p.GPUName = "metal", p.TotalRAMGB, "Apple Silicon (unified memory)"
		if chip, ok := output("sysctl", "-n", "machdep.cpu.brand_string"); ok && strings.TrimSpace(chip) != "" {
			p.GPUName = strings.TrimSpace(chip)
		}
		if v, ok := output("sw_vers", "-productVersion"); ok {
			p.OSVersion = strings.TrimSpace(v)
		}
		return p
	}
	if CommandExists("rocm-smi") {
		p.Accelerator = "rocm"
	}
	return p
}

// nodeArch names architectures as release assets do.
func nodeArch() string {
	if runtime.GOARCH == "amd64" {
		return "x64"
	}
	return runtime.GOARCH
}
