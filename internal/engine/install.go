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
const LlamacppTag = "b13523"

func asset(name, sum string, extra ...Asset) Asset {
	return Asset{Name: name, URL: "https://github.com/ggml-org/llama.cpp/releases/download/" + LlamacppTag + "/" + name, SHA256: sum, Extra: extra}
}

// LlamacppAssets are keyed by flavor. llama.cpp no longer builds for Intel
// Macs, which bring their own llama-server.
var LlamacppAssets = map[string]Asset{
	"macos-arm64":       asset("llama-b13523-bin-macos-arm64.tar.gz", "66414682d9c2cc6815ece5b824d95eb7733ba0ef131e06caa1e7be7fa318efcb"),
	"ubuntu-vulkan-x64": asset("llama-b13523-bin-ubuntu-vulkan-x64.tar.gz", "5d17fe1c8e495baec612761ebc45ae7448c1d60295561f03d343823aa18f5ff2"),
	"ubuntu-cuda-13.5-x64": asset("llama-b13523-bin-ubuntu-cuda-13.5-x64.tar.gz", "8cbf3a17527d77cac63a7cc9f9f5f0b5d8909cb7e193a4f64395d015cbf8b0f9",
		asset("cudart-llama-b13523-bin-ubuntu-cuda-13.5-x64.tar.gz", "2253eba807bf31756c8495e11d59aa60c0b031621912b590dcf72685699ff587")),
	"ubuntu-cuda-12.8-x64": asset("llama-b13523-bin-ubuntu-cuda-12.8-x64.tar.gz", "98a2bfd4c596848d59043d00c4c3777364280d1cb53dc1531d4d943890f0cb75",
		asset("cudart-llama-b13523-bin-ubuntu-cuda-12.8-x64.tar.gz", "f03a7bd6f6be5cb3f145f982e4aec0dafe9ac80d17e7082623766199c564a18d")),
	"win-cuda-13.5-x64": asset("llama-b13523-bin-win-cuda-13.5-x64.zip", "b05769cd70530d0181522bca93443e9b4350940518566c101f8297ef23830ab1",
		asset("cudart-llama-bin-win-cuda-13.5-x64.zip", "c2bf4cc202bfbaaa7a0b75f5082457c3811326947bb216059b72839d844e9cba")),
	"win-cuda-12.4-x64": asset("llama-b13523-bin-win-cuda-12.4-x64.zip", "a61637ba20b76c02e886e2a3de5c53751730c07c4f94139c01a2b0243c768e56",
		asset("cudart-llama-bin-win-cuda-12.4-x64.zip", "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6")),
	"win-vulkan-x64": asset("llama-b13523-bin-win-vulkan-x64.zip", "6f2583e64c182300175528b444c16830eb3badf535404263049080f6cf25440a"),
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
