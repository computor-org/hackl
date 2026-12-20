package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/computor-org/hackl/internal/config"
)

// Splash (github.com/incoai/splash) serves Qwen4, Qwen3.8-27B,
// Qwen3.6-35B-A3B and, from 1.9.0, Muse Glimmer 1.5 on Apple Silicon with DFlash2 speculative decoding, 2.5 to
// 5 times as fast as llama.cpp on the same GGUF. Upstream needs an M3 or
// newer; the community port paperniuk/splash runs the same engine on M1 and
// M2. Both need macOS 26.4.
// The M1/M2 port follows upstream releases with a lag, so each flavor pins
// its own version.
var SplashVersions = map[string]string{"upstream": "1.9.0", "m1": "1.8.0"}

// SplashAssets are keyed by flavor. Bump them together with SplashVersions
// from `gh api repos/incoai/splash/releases/tags/<v>` and
// `gh api repos/paperniuk/splash/releases/tags/<v>-m1`.
var SplashAssets = map[string]Asset{
	"upstream": {Name: "splash-1.9.0-arm64-macos26.tar.gz",
		URL:    "https://github.com/incoai/splash/releases/download/1.9.0/splash-1.9.0-arm64-macos26.tar.gz",
		SHA256: "96a41123b4618e9023dbea8360a407200884be4b99f16c18652344a395a8bfe3"},
	"m1": {Name: "splash-1.8.0-m1-arm64-macos26.tar.gz",
		URL:    "https://github.com/paperniuk/splash/releases/download/1.8.0-m1/splash-1.8.0-m1-arm64-macos26.tar.gz",
		SHA256: "b9769f297f63d2bdad450464a9e56fdca4838e1800523083c9d513820bd8d377"},
}

// SplashSupported: Apple Silicon on macOS 26.4 or later.
func SplashSupported(p Probe) bool {
	return p.OS == "darwin" && p.Arch == "arm64" && versionAtLeast(p.OSVersion, 26, 4)
}

func versionAtLeast(v string, major, minor int) bool {
	parts := strings.Split(strings.TrimSpace(v), ".")
	m, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	n := 0
	if len(parts) > 1 {
		n, _ = strconv.Atoi(parts[1])
	}
	return m > major || (m == major && n >= minor)
}

// SplashFlavor picks the M1/M2 port for Apple7 and Apple8 GPUs.
func SplashFlavor(p Probe) string {
	chip := strings.ToLower(p.GPUName)
	if strings.Contains(chip, "apple m1") || strings.Contains(chip, "apple m2") {
		return "m1"
	}
	return "upstream"
}

// SplashDir holds one unpacked release per version and flavor.
func SplashDir(flavor string) string {
	return filepath.Join(config.ManagedBinRoot(), "splash-"+SplashVersions[flavor]+"-"+flavor)
}

func splashLauncher(dir string) (python, launcher string) {
	return filepath.Join(dir, "python", "bin", "python3"), filepath.Join(dir, "install", "launcher.py")
}

// SplashInstalled reports whether the pinned release is unpacked.
func SplashInstalled(flavor string) bool {
	python, launcher := splashLauncher(SplashDir(flavor))
	return exists(python) && exists(launcher)
}

// InstallSplash downloads, verifies and unpacks the pinned release. The
// archive carries its own Python, so nothing else is installed.
func InstallSplash(ctx context.Context, flavor string, log func(string)) (string, error) {
	a, ok := SplashAssets[flavor]
	if !ok {
		return "", fmt.Errorf("no pinned Splash release for %s", flavor)
	}
	dest := SplashDir(flavor)
	if SplashInstalled(flavor) {
		return dest, nil
	}
	tmp := dest + ".download"
	os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	root, err := fetchAndUnpack(ctx, a, tmp, log, true)
	if err != nil {
		return "", err
	}
	os.RemoveAll(dest)
	if err := os.Rename(root, dest); err != nil {
		return "", err
	}
	if !SplashInstalled(flavor) {
		os.RemoveAll(dest)
		return "", errors.New("the Splash archive has no python/bin/python3 and install/launcher.py")
	}
	exec.Command("xattr", "-cr", dest).Run()
	if log != nil {
		log(fmt.Sprintf("installed Splash %s (%s) at %s", SplashVersions[flavor], flavor, dest))
	}
	return dest, nil
}

// SplashArgs serves Hackl's own GGUF, so llama.cpp and Splash share one copy
// of the weights, with the draft Hackl downloaded. Hackl starts and stops the
// server, so it never unloads on its own.
func SplashArgs(dir, model, draft, projector string, m Model, k Knobs) []string {
	_, launcher := splashLauncher(dir)
	// Splash wants owner/repo even for local files; the API reports the alias.
	argv := []string{"-u", launcher, "serve", "--model", "hackl/" + m.Alias, "--served-model-name", m.Alias, "--model-dir", model, "--draft-model", draft,
		"--host", k.Host, "--port", strconv.Itoa(k.Port), "--idle-release", "off", "--no-webui"}
	if projector != "" {
		argv = append(argv, "--mmproj", projector)
	} else {
		argv = append(argv, "--language-only")
	}
	return argv
}

// useSplash: Splash is the default on a Mac that runs it, for the models it
// serves, unless the configuration names another runtime.
func (m *Manager) useSplash(model Model) bool {
	switch m.Config().Runtime {
	case "splash":
		return true
	case "":
		p := m.Probe()
		return SplashServes(model, SplashFlavor(p)) && SplashSupported(p) && runtime.GOOS == "darwin"
	}
	return false
}

// SplashServes: the M1/M2 port's pinned release predates Muse Glimmer.
func SplashServes(model Model, flavor string) bool {
	return model.SplashDraft != "" && (flavor != "m1" || !model.SplashUpstreamOnly)
}

func (m *Manager) startSplash(ctx context.Context, model Model, k Knobs, a StartArgs, log func(string)) (State, error) {
	p := m.Probe()
	if !SplashSupported(p) {
		return State{}, errors.New("Splash needs a Mac with Apple Silicon and macOS 26.4 or later; set runtime llama.cpp")
	}
	flavor := SplashFlavor(p)
	if !SplashServes(model, flavor) {
		return State{}, fmt.Errorf("Splash %s (%s build) does not serve %s; pick a Qwen4, Qwen3.8-27B or Qwen3.6-35B-A3B model, or set runtime llama.cpp", SplashVersions[flavor], flavor, model.Alias)
	}
	if !SplashInstalled(flavor) && !a.AllowDownload {
		return State{}, errors.New("Splash is not installed and downloading was not allowed")
	}
	dir, err := InstallSplash(ctx, flavor, log)
	if err != nil {
		return State{}, err
	}
	path, err := m.ensureGGUF(ctx, model, a, log)
	if err != nil {
		return State{}, err
	}
	draft := SplashDraftDir(model)
	if !SplashDraftPresent(model) {
		if !a.AllowDownload {
			return State{}, fmt.Errorf("the Splash draft for %s is not downloaded. Run: hackl models install %s", model.Alias, model.Alias)
		}
		if err := PullSplashDraft(ctx, model, log); err != nil {
			return State{}, err
		}
	}
	projector := ""
	if k.MMProj {
		projector = MMProjPath(model)
	}
	python, _ := splashLauncher(dir)
	k.ServedAlias = model.Alias
	return Start(ctx, StartOptions{Bin: python, Argv: SplashArgs(dir, path, draft, projector, model, k), Alias: model.Alias,
		ServedModel: model.Alias, Host: k.Host, Port: k.Port, Env: os.Environ(), Log: log})
}

// SplashDraftDir holds the model family's DFlash2 draft in the model cache.
func SplashDraftDir(m Model) string {
	return filepath.Join(config.ModelCacheRoot(), strings.ReplaceAll(m.SplashDraft, "/", "_"))
}

// SplashDraftPresent reports whether the draft's weights are downloaded.
func SplashDraftPresent(m Model) bool {
	d := SplashDraftDir(m)
	return exists(filepath.Join(d, "config.json")) && exists(filepath.Join(d, "model.safetensors"))
}

// PullSplashDraft downloads the draft (0.8 GB, Muse Glimmer's 5.5 GB): Splash looks for it
// only in the Hugging Face cache when it serves local files.
func PullSplashDraft(ctx context.Context, m Model, log func(string)) error {
	if log != nil {
		log(fmt.Sprintf("downloading the Splash draft %s for %s", m.SplashDraft, m.Alias))
	}
	return PullRepo(ctx, m.SplashDraft, SplashDraftDir(m), []string{"config.json", "*.safetensors"}, log)
}

// RuntimeFor names the runtime that would serve the model on this machine.
func (m *Manager) RuntimeFor(model Model) string {
	switch {
	case m.Config().Runtime == "omlx":
		return "oMLX"
	case m.useSplash(model):
		flavor := SplashFlavor(m.Probe())
		return fmt.Sprintf("Splash %s (%s build)", SplashVersions[flavor], flavor)
	}
	return "llama.cpp " + LlamacppTag
}
