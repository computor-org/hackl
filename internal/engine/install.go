package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/computor-org/hackl/internal/config"
)

// Asset is a pinned release file with its published sha256.
type Asset struct {
	Name, URL, SHA256 string
	// Extra archives unpack into the same folder (CUDA runtime libraries).
	Extra []Asset
}

// LlamacppTag is the pinned llama.cpp release. Bump it deliberately: fetch
// `gh api repos/ggml-org/llama.cpp/releases/tags/<tag>` and update every
// asset's URL and digest.
const LlamacppTag = "b13171"

func asset(name, sum string, extra ...Asset) Asset {
	return Asset{Name: name, URL: "https://github.com/ggml-org/llama.cpp/releases/download/" + LlamacppTag + "/" + name, SHA256: sum, Extra: extra}
}

// LlamacppAssets are keyed by flavor.
var LlamacppAssets = map[string]Asset{
	"macos-arm64":       asset("llama-b13171-bin-macos-arm64.tar.gz", "2aabc6be47f7287c30c734c6af2118a765b8e1db17bde84af3a34c134561d84b"),
	"macos-x64":         asset("llama-b13171-bin-macos-x64.tar.gz", "bae9cd399cb4d676a85c736edbc7c0ef4e186a5be615efd0b8d17bdaaff04b86"),
	"ubuntu-vulkan-x64": asset("llama-b13171-bin-ubuntu-vulkan-x64.tar.gz", "40233e459624654c2d05cc4e43df51c3072be4ac255e3d83e69380fe1a2708b0"),
	"ubuntu-cuda-13.5-x64": asset("llama-b13171-bin-ubuntu-cuda-13.5-x64.tar.gz", "1ebb1a1c3a1bd818a7f8e626ce1722c29cfec232636425f0b5ae750e0d493116",
		asset("cudart-llama-b13171-bin-ubuntu-cuda-13.5-x64.tar.gz", "857bdea2a7756053af923f8773f994c2c249dd338c67a7708a3ba7c28e5b033f")),
	"ubuntu-cuda-12.8-x64": asset("llama-b13171-bin-ubuntu-cuda-12.8-x64.tar.gz", "cf3216ad10c759152cefae78fd99ed06c3463a0fbe0ca90d03acf237cf666742",
		asset("cudart-llama-b13171-bin-ubuntu-cuda-12.8-x64.tar.gz", "ae71fc04fd352174d58f64280ffec8fef0b082e78abab54cf32b711581878699")),
	"win-cuda-13.5-x64": asset("llama-b13171-bin-win-cuda-13.5-x64.zip", "a3dda258640781774c571ad944708a854f8058970c5a64494c8e9af7d13b106a",
		asset("cudart-llama-bin-win-cuda-13.5-x64.zip", "c2bf4cc202bfbaaa7a0b75f5082457c3811326947bb216059b72839d844e9cba")),
	"win-cuda-12.4-x64": asset("llama-b13171-bin-win-cuda-12.4-x64.zip", "eeb76673d161f9711eccc069628d922ed2e21447f9204908a8b51c48bf07207b",
		asset("cudart-llama-bin-win-cuda-12.4-x64.zip", "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6")),
	"win-vulkan-x64": asset("llama-b13171-bin-win-vulkan-x64.zip", "71436f810fce3195ce5f90603184cc14da31f5401c60d1624ef8c723ff74a0cd"),
}

func serverExe() string {
	if runtime.GOOS == "windows" {
		return "llama-server.exe"
	}
	return "llama-server"
}

// Server is a found llama-server.
type Server struct {
	Bin    string `json:"bin"`
	LibDir string `json:"libDir,omitempty"`
	Source string `json:"source"`
	// Stale marks a managed build older than the pinned tag: usable, but it
	// may lack flags and architectures the catalog needs.
	Stale bool `json:"stale,omitempty"`
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// ResolveServer finds llama-server: LLAMACPP_SERVER_BIN, the slopcode-infra
// install, the pinned managed install, PATH, then an older managed build.
func ResolveServer(flavor string) *Server {
	if e := strings.TrimSpace(os.Getenv("LLAMACPP_SERVER_BIN")); e != "" && exists(e) {
		return &Server{Bin: e, LibDir: filepath.Dir(e), Source: "env"}
	}
	if b := filepath.Join(config.LlamacppHome(), serverExe()); exists(b) {
		return &Server{Bin: b, LibDir: filepath.Dir(b), Source: "home"}
	}
	if b := filepath.Join(ManagedInstallDir(flavor), serverExe()); exists(b) {
		return &Server{Bin: b, LibDir: filepath.Dir(b), Source: "managed"}
	}
	if p, err := exec.LookPath("llama-server"); err == nil {
		return &Server{Bin: p, Source: "path"}
	}
	if b := newestManagedBin(); b != "" {
		return &Server{Bin: b, LibDir: filepath.Dir(b), Source: "managed", Stale: true}
	}
	return nil
}

// ManagedInstallDir has one folder per release and flavor, so switching
// from Vulkan to CUDA installs next to the old build.
func ManagedInstallDir(flavor string) string {
	return filepath.Join(config.ManagedBinRoot(), LlamacppTag+"-"+flavor)
}

func newestManagedBin() string {
	entries, _ := os.ReadDir(config.ManagedBinRoot())
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	for _, d := range dirs {
		if b := filepath.Join(config.ManagedBinRoot(), d, serverExe()); exists(b) {
			return b
		}
	}
	return ""
}

// RemoveStaleBins deletes managed builds the pinned one supersedes.
func RemoveStaleBins(flavor string) []string {
	keep := filepath.Base(ManagedInstallDir(flavor))
	entries, _ := os.ReadDir(config.ManagedBinRoot())
	var removed []string
	for _, e := range entries {
		full := filepath.Join(config.ManagedBinRoot(), e.Name())
		if e.Name() == keep || !exists(filepath.Join(full, serverExe())) {
			continue
		}
		os.RemoveAll(full)
		removed = append(removed, full)
	}
	return removed
}

// ReleaseFlavor picks the build: NVIDIA machines get the CUDA build that
// matches the driver, including WSL2, where Vulkan reaches the GPU poorly.
func ReleaseFlavor(p Probe, goos, arch string) string {
	cpu := "x64"
	if arch == "arm64" {
		cpu = "arm64"
	}
	if goos == "darwin" {
		return "macos-" + cpu
	}
	cuda := 0.0
	if p.Accelerator == "cuda" && cpu == "x64" {
		cuda = p.CUDADriver
	}
	if goos == "windows" {
		switch {
		case cuda >= 13:
			return "win-cuda-13.5-x64"
		case cuda >= 12.04:
			return "win-cuda-12.4-x64"
		}
		return "win-vulkan-" + cpu
	}
	switch {
	case cuda >= 13:
		return "ubuntu-cuda-13.5-x64"
	case cuda >= 12.08:
		return "ubuntu-cuda-12.8-x64"
	}
	return "ubuntu-vulkan-" + cpu
}

// InstallManaged downloads, verifies and unpacks the pinned build. Consent
// is the caller's.
func InstallManaged(ctx context.Context, flavor string, log func(string)) (*Server, error) {
	a, ok := LlamacppAssets[flavor]
	if !ok {
		return nil, fmt.Errorf("no pinned llama.cpp asset for %s; install llama.cpp yourself and set LLAMACPP_HOME", flavor)
	}
	dest := ManagedInstallDir(flavor)
	if b := filepath.Join(dest, serverExe()); exists(b) {
		return &Server{Bin: b, LibDir: dest, Source: "managed"}, nil
	}
	tmp := filepath.Join(dest, ".download")
	os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	fail := func(err error) (*Server, error) { os.RemoveAll(dest); return nil, err }
	binDir, err := fetchAndUnpack(ctx, a, filepath.Join(tmp, "main"), log, false)
	if err != nil {
		return fail(err)
	}
	if binDir == "" {
		return fail(errors.New("llama-server not found in the downloaded archive"))
	}
	if err := moveAll(binDir, dest); err != nil {
		return fail(err)
	}
	for _, x := range a.Extra {
		root, err := fetchAndUnpack(ctx, x, filepath.Join(tmp, x.Name), log, true)
		if err != nil {
			return fail(err)
		}
		if err := moveAll(root, dest); err != nil {
			return fail(err)
		}
	}
	bin := filepath.Join(dest, serverExe())
	if runtime.GOOS == "darwin" {
		// ggml-org release binaries are unsigned: clear quarantine and sign ad hoc.
		exec.Command("xattr", "-c", bin).Run()
		exec.Command("codesign", "--force", "--sign", "-", bin).Run()
	}
	os.Chmod(bin, 0o755)
	if log != nil {
		log(fmt.Sprintf("installed llama.cpp %s (%s) at %s", LlamacppTag, flavor, dest))
		for _, d := range RemoveStaleBins(flavor) {
			log("removed superseded llama.cpp build " + d)
		}
	}
	return &Server{Bin: bin, LibDir: dest, Source: "managed"}, nil
}

func fetchAndUnpack(ctx context.Context, a Asset, dir string, log func(string), libraries bool) (string, error) {
	pkg := filepath.Join(dir, a.Name)
	if log != nil {
		log("downloading " + a.URL)
	}
	if err := Download(ctx, a.URL, pkg, nil, log); err != nil {
		return "", err
	}
	sum, err := SHA256File(pkg)
	if err != nil {
		return "", err
	}
	if sum != a.SHA256 {
		return "", fmt.Errorf("sha256 mismatch for %s: expected %s, got %s", a.Name, a.SHA256, sum)
	}
	if log != nil {
		log("sha256 verified: " + a.Name)
	}
	out := filepath.Join(dir, "unpacked")
	if log != nil {
		log("unpacking " + a.Name)
	}
	if err := Unpack(pkg, out); err != nil {
		return "", err
	}
	if libraries {
		entries, _ := os.ReadDir(out)
		if len(entries) == 1 && entries[0].IsDir() {
			return filepath.Join(out, entries[0].Name()), nil
		}
		return out, nil
	}
	found := ""
	filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == serverExe() && found == "" {
			found = filepath.Dir(p)
		}
		return nil
	})
	return found, nil
}

// moveAll renames every entry of from into to; links stay links.
func moveAll(from, to string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		dst := filepath.Join(to, e.Name())
		os.RemoveAll(dst)
		if err := os.Rename(filepath.Join(from, e.Name()), dst); err != nil {
			return err
		}
	}
	return nil
}
