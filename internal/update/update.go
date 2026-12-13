// Package update keeps an installed hackl current. The install scripts put
// the binary at Target(); only a binary there replaces itself, so copies in
// the VS Code extension, a package manager or a build tree are left alone.
package update

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/computor-org/hackl/internal/engine"
)

// DefaultAPI lists the GitHub releases.
const DefaultAPI = "https://api.github.com/repos/computor-org/hackl/releases?per_page=30"

// Interval is the time between background checks.
const Interval = 24 * time.Hour

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// Target is where the install scripts put hackl.
func Target() string {
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = filepath.Join(home(), "AppData", "Local")
		}
		return filepath.Join(base, "Programs", "hackl", "hackl.exe")
	}
	return filepath.Join(home(), ".local", "bin", "hackl")
}

func stateFile() string { return filepath.Join(home(), ".cache", "hackl", "update.json") }

// Version is major.minor.patch. An odd minor is a pre-release.
type Version [3]int

// Parse reads "1.2.3" or "v1.2.3"; anything else, such as a dev build, fails.
func Parse(s string) (Version, bool) {
	var v Version
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(s), "v"), ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func (v Version) Less(w Version) bool {
	for i := range v {
		if v[i] != w[i] {
			return v[i] < w[i]
		}
	}
	return false
}

func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]) }

// Prerelease reports an odd minor version.
func (v Version) Prerelease() bool { return v[1]%2 == 1 }

// Release is one entry of the GitHub releases list.
type Release struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// AssetName is the release file for this platform.
func AssetName(v Version, goos, goarch string) string {
	name := fmt.Sprintf("hackl-%s-%s-%s", v, goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// Pick returns the newest release above current that carries the platform's
// binary. A stable install follows stable releases, a pre-release install
// follows both.
func Pick(releases []Release, current Version, goos, goarch string) (Release, Version, bool) {
	var best Release
	bestV := current
	found := false
	for _, r := range releases {
		v, ok := Parse(r.Tag)
		if !ok || r.Draft || !bestV.Less(v) {
			continue
		}
		if (r.Prerelease || v.Prerelease()) && !current.Prerelease() {
			continue
		}
		if r.url(AssetName(v, goos, goarch)) == "" || r.url("SHA256SUMS") == "" {
			continue
		}
		best, bestV, found = r, v, true
	}
	return best, bestV, found
}

func (r Release) url(name string) string {
	for _, a := range r.Assets {
		if a.Name == name {
			return a.URL
		}
	}
	return ""
}

// Updater replaces Exe with the newest release.
type Updater struct {
	API     string
	Exe     string
	Current string
	GOOS    string
	GOARCH  string
	Log     func(string)
}

// New is an updater for this binary.
func New(current string) *Updater {
	exe, _ := os.Executable()
	return &Updater{API: DefaultAPI, Exe: exe, Current: current, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
}

// Managed reports whether Exe is the binary at Target().
func (u *Updater) Managed() bool {
	exe, err := filepath.EvalSymlinks(u.Exe)
	if err != nil {
		return false
	}
	target, err := filepath.EvalSymlinks(Target())
	return err == nil && sameFile(exe, target)
}

func sameFile(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

// Run installs the newest release and returns its version, or "" when this
// one is current.
func (u *Updater) Run(ctx context.Context) (string, error) {
	current, ok := Parse(u.Current)
	if !ok {
		return "", fmt.Errorf("development build %s does not update", u.Current)
	}
	releases, err := u.list(ctx)
	if err != nil {
		return "", err
	}
	r, v, ok := Pick(releases, current, u.GOOS, u.GOARCH)
	if !ok {
		return "", nil
	}
	name := AssetName(v, u.GOOS, u.GOARCH)
	dir := filepath.Dir(u.Exe)
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.%d.new", filepath.Base(u.Exe), os.Getpid()))
	defer os.Remove(tmp)
	defer os.Remove(tmp + ".part")
	want, err := u.checksum(ctx, r.url("SHA256SUMS"), name)
	if err != nil {
		return "", err
	}
	if err := engine.Download(ctx, r.url(name), tmp, nil, nil); err != nil {
		return "", err
	}
	got, err := engine.SHA256File(tmp)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("sha256 mismatch for %s: expected %s, got %s", name, want, got)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, tmp, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != v.String() {
		return "", fmt.Errorf("downloaded %s does not report version %s", name, v)
	}
	if err := replace(tmp, u.Exe); err != nil {
		return "", err
	}
	return v.String(), nil
}

// replace moves the new binary over the running one. Windows refuses to
// overwrite a running program but lets it be renamed away first.
func replace(next, exe string) error {
	if runtime.GOOS == "windows" {
		old := exe + ".old"
		os.Remove(old)
		if err := os.Rename(exe, old); err != nil {
			return err
		}
		if err := os.Rename(next, exe); err != nil {
			os.Rename(old, exe)
			return err
		}
		return nil
	}
	return os.Rename(next, exe)
}

func (u *Updater) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "hackl/"+u.Current)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return resp, nil
}

func (u *Updater) list(ctx context.Context) ([]Release, error) {
	resp, err := u.get(ctx, u.API)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var releases []Release
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, fmt.Errorf("release list: %w", err)
	}
	return releases, nil
}

func (u *Updater) checksum(ctx context.Context, url, name string) (string, error) {
	resp, err := u.get(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("SHA256SUMS has no entry for %s", name)
}

type state struct {
	Checked time.Time `json:"checked"`
}

// Disabled reports HACKL_DISABLE_AUTOUPDATE set to anything but 0 or empty.
func Disabled() bool {
	v := strings.TrimSpace(os.Getenv("HACKL_DISABLE_AUTOUPDATE"))
	return v != "" && v != "0"
}

// Background starts a detached `hackl __update` at most once per Interval,
// so the new version is in place for the next start and this one never
// waits for the network.
func Background(current string) {
	if runtime.GOOS == "windows" {
		os.Remove(Target() + ".old")
	}
	if Disabled() {
		return
	}
	if _, ok := Parse(current); !ok {
		return
	}
	u := New(current)
	if !u.Managed() {
		return
	}
	file := stateFile()
	var s state
	if data, err := os.ReadFile(file); err == nil && json.Unmarshal(data, &s) == nil && time.Since(s.Checked) < Interval {
		return
	}
	// Recorded before the check, so an offline machine tries once a day
	// rather than on every start.
	s.Checked = time.Now()
	os.MkdirAll(filepath.Dir(file), 0o755)
	data, _ := json.Marshal(s)
	if os.WriteFile(file, data, 0o644) != nil {
		return
	}
	cmd := exec.Command(u.Exe, "__update")
	detach(cmd)
	if cmd.Start() == nil {
		cmd.Process.Release()
	}
}

// Child is the detached background update. It stays quiet, since nobody
// reads its output.
func Child(current string) int {
	u := New(current)
	if !u.Managed() {
		return 0
	}
	lock := stateFile() + ".lock"
	if st, err := os.Stat(lock); err == nil && time.Since(st.ModTime()) > 10*time.Minute {
		os.Remove(lock)
	}
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0
	}
	f.Close()
	defer os.Remove(lock)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, err := u.Run(ctx); err != nil {
		return 1
	}
	return 0
}
