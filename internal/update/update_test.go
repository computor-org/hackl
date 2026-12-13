package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func release(tag string, pre bool, assets ...string) Release {
	r := Release{Tag: tag, Prerelease: pre}
	for _, a := range assets {
		r.Assets = append(r.Assets, struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		}{a, "https://example.invalid/" + a})
	}
	return r
}

func TestPickFollowsTheChannelOfTheInstall(t *testing.T) {
	both := func(v string) []string { return []string{"hackl-" + v + "-linux-amd64", "SHA256SUMS"} }
	releases := []Release{
		release("v0.11.0", true, both("0.11.0")...),
		release("v0.10.2", false, both("0.10.2")...),
		release("v0.10.3", false, "hackl-0.10.3-darwin-arm64", "SHA256SUMS"),
		release("v0.10.0", false, both("0.10.0")...),
	}
	cases := []struct{ current, want string }{
		{"0.10.1", "0.10.2"}, // stable skips the pre-release and the release without a Linux binary
		{"0.9.6", "0.11.0"},  // a pre-release install takes the newest of either
		{"0.11.0", ""},       // current
	}
	for _, c := range cases {
		cur, _ := Parse(c.current)
		_, v, ok := Pick(releases, cur, "linux", "amd64")
		got := ""
		if ok {
			got = v.String()
		}
		if got != c.want {
			t.Errorf("from %s: got %q want %q", c.current, got, c.want)
		}
	}
	if _, ok := Parse("0.9.0-dev"); ok {
		t.Error("a dev build must not parse as a release")
	}
}

// fakeRelease serves a release list, SHA256SUMS and a binary that prints
// version.
func fakeRelease(t *testing.T, version string, corrupt bool) string {
	v, _ := Parse(version)
	name := AssetName(v, runtime.GOOS, runtime.GOARCH)
	bin := []byte("#!/bin/sh\necho " + version + "\n")
	sum := sha256.Sum256(bin)
	if corrupt {
		sum[0] ^= 1
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases":
			rel := release("v"+version, false)
			for _, a := range []string{name, "SHA256SUMS"} {
				rel.Assets = append(rel.Assets, struct {
					Name string `json:"name"`
					URL  string `json:"browser_download_url"`
				}{a, srv.URL + "/" + a})
			}
			json.NewEncoder(w).Encode([]Release{rel})
		case "/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), name)
		case "/" + name:
			w.Write(bin)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/releases"
}

func installed(t *testing.T) *Updater {
	if runtime.GOOS == "windows" {
		t.Skip("the fake release binary is a shell script")
	}
	t.Setenv("HOME", t.TempDir())
	exe := Target()
	os.MkdirAll(filepath.Dir(exe), 0o755)
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho 0.10.1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Updater{Exe: exe, Current: "0.10.1", GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
}

func TestRunReplacesTheInstalledBinary(t *testing.T) {
	u := installed(t)
	u.API = fakeRelease(t, "0.10.2", false)
	if !u.Managed() {
		t.Fatal("the binary at Target() must count as installed by the script")
	}
	v, err := u.Run(context.Background())
	if err != nil || v != "0.10.2" {
		t.Fatalf("got %q, %v", v, err)
	}
	data, _ := os.ReadFile(u.Exe)
	if string(data) != "#!/bin/sh\necho 0.10.2\n" {
		t.Errorf("binary not replaced: %q", data)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(u.Exe), ".*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestRunKeepsTheBinaryWhenTheChecksumIsWrong(t *testing.T) {
	u := installed(t)
	u.API = fakeRelease(t, "0.10.2", true)
	if _, err := u.Run(context.Background()); err == nil {
		t.Fatal("a checksum mismatch must fail")
	}
	data, _ := os.ReadFile(u.Exe)
	if string(data) != "#!/bin/sh\necho 0.10.1\n" {
		t.Errorf("binary changed: %q", data)
	}
}

func TestOtherCopiesAreNotManaged(t *testing.T) {
	u := installed(t)
	other := filepath.Join(t.TempDir(), "hackl")
	os.WriteFile(other, []byte("x"), 0o755)
	u.Exe = other
	if u.Managed() {
		t.Error("a copy outside Target() must not update itself")
	}
}
