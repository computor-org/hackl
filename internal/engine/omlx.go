package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// oMLX serves every MLX model folder below --model-dir under the folder
// name. Each alias gets its own parent folder, so a managed oMLX lists
// exactly the one model Hackl started.

// MLXRoot holds MLX models.
func MLXRoot() string {
	if r := strings.TrimSpace(os.Getenv("HACKL_MLX_ROOT")); r != "" {
		return r
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "hackl", "mlx")
}

// MLXServeDir is the folder oMLX serves for a model.
func MLXServeDir(m Model) string { return filepath.Join(MLXRoot(), m.Alias) }

// MLXModelDir holds the model's files.
func MLXModelDir(m Model) string { return filepath.Join(MLXServeDir(m), m.Alias) }

// MLXPresent reports a downloaded MLX model.
func MLXPresent(m Model) bool { return exists(filepath.Join(MLXModelDir(m), "config.json")) }

// OMLXSupported: oMLX needs Apple Silicon.
func OMLXSupported() bool { return runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" }

// OMLXBin finds oMLX from OMLX_BIN or PATH (Homebrew and the macOS app).
func OMLXBin() string {
	if e := strings.TrimSpace(os.Getenv("OMLX_BIN")); e != "" && exists(e) {
		return e
	}
	if p, err := exec.LookPath("omlx"); err == nil {
		return p
	}
	return ""
}

// OMLXArgs is oMLX's argv; --no-hf-cache keeps it from also listing every
// MLX model in the Hugging Face cache.
func OMLXArgs(m Model, k Knobs) []string {
	return []string{"serve", "--model-dir", MLXServeDir(m), "--no-hf-cache", "--host", k.Host, "--port", strconv.Itoa(k.Port)}
}

// PullMLX downloads a model's MLX build.
func PullMLX(ctx context.Context, m Model, log func(string)) (string, error) {
	if m.MLX == "" {
		return "", fmt.Errorf("%s has no MLX build; use the llama.cpp runtime", m.Alias)
	}
	dir := MLXModelDir(m)
	if MLXPresent(m) {
		return dir, nil
	}
	if log != nil {
		log(fmt.Sprintf("downloading %s (MLX) from %s (license: %s)", m.Alias, m.MLX, m.License))
	}
	if err := PullRepo(ctx, m.MLX, dir, nil, log); err != nil {
		return "", err
	}
	if !MLXPresent(m) {
		return "", fmt.Errorf("download finished but %s has no config.json", dir)
	}
	return dir, nil
}

// RemoveMLX deletes a model's MLX build and returns the bytes freed.
func RemoveMLX(m Model) int64 {
	size := FolderSize(MLXServeDir(m))
	os.RemoveAll(MLXServeDir(m))
	return size
}
