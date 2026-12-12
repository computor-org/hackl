package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func fakeHost(goos string, files ...string) Host {
	return Host{OS: goos, TmpDir: "/tmp", Home: "/home/u",
		Exists: func(f string) bool { return slices.Contains(files, f) || f == "/w" || f == "/tmp" },
		IsDir:  func(string) bool { return true }}
}

func TestAutoPicksThePlatformSandbox(t *testing.T) {
	cases := []struct {
		c    Config
		h    Host
		want Mode
	}{
		{Config{Mode: Auto}, fakeHost("linux", "/usr/bin/bwrap"), Bwrap},
		{Config{Mode: Auto}, fakeHost("linux"), Off},
		{Config{Mode: Auto}, fakeHost("darwin", "/usr/bin/sandbox-exec"), Seatbelt},
		{Config{Mode: Auto}, fakeHost("windows"), Off},
		{Config{Mode: Auto, Wrapper: []string{"wsl.exe"}}, fakeHost("windows"), Wrapper},
	}
	for _, c := range cases {
		if got := Resolve(c.c, c.h); got != c.want {
			t.Errorf("%+v on %s: %s", c.c, c.h.OS, got)
		}
	}
}

func argv(c Command) []string { return append([]string{c.Path}, c.Args...) }

func TestWrapperSubstitutesWorkspaceAndRunsShellLinesThroughSh(t *testing.T) {
	wsl, _ := Wrap([]string{"npm test && echo ok"}, true, `C:\work\repo`, Config{Mode: Wrapper, Wrapper: []string{"wsl.exe", "--cd", "{cwd}", "-e"}}, fakeHost("windows"))
	if want := []string{"wsl.exe", "--cd", `C:\work\repo`, "-e", "/bin/sh", "-c", "npm test && echo ok"}; !reflect.DeepEqual(argv(wsl), want) {
		t.Error(argv(wsl))
	}
	split, _ := Wrap([]string{"echo", "hi", "&&", "echo", "done"}, true, "/w", Config{Mode: Bwrap}, fakeHost("linux", "/usr/bin/bwrap"))
	if got := split.Args[len(split.Args)-3:]; !reflect.DeepEqual(got, []string{"/bin/sh", "-c", "echo hi && echo done"}) {
		t.Error(got)
	}
	incus, _ := Wrap([]string{"make", "-j4"}, false, "/w", Config{Mode: Wrapper, Wrapper: []string{"incus", "exec", "ai", "--cwd", "{cwd}", "--"}}, fakeHost("linux"))
	if want := []string{"incus", "exec", "ai", "--cwd", "/w", "--", "make", "-j4"}; !reflect.DeepEqual(argv(incus), want) {
		t.Error(argv(incus))
	}
	if _, err := Wrap([]string{"ls"}, false, "/w", Config{Mode: Wrapper}, fakeHost("linux")); err == nil || !strings.Contains(err.Error(), "needs a wrapper command") {
		t.Error(err)
	}
	off, _ := Wrap([]string{"dir && echo x"}, true, `C:\w`, Config{Mode: Off}, fakeHost("windows"))
	if argv(off)[0] != "cmd.exe" {
		t.Error(argv(off))
	}
}

func TestSeatbeltDeniesWritesBeforeGrantingTheWorkspace(t *testing.T) {
	p := SeatbeltProfile([]string{"/w", "/tmp"}, false, Limits{})
	if strings.Index(p, `(deny file-write* (subpath "/"))`) > strings.Index(p, `(allow file-write* (subpath "/w"))`) {
		t.Error("order")
	}
	if !strings.Contains(p, `(allow file-write* (subpath "/private/tmp"))`) || !strings.Contains(p, "(deny network*)") {
		t.Error(p)
	}
	if strings.Contains(SeatbeltProfile([]string{"/w"}, true, Limits{}), "deny network") {
		t.Error("network denied")
	}
}

func TestParseKeepsDefaultsForMalformedFields(t *testing.T) {
	got := Parse(map[string]any{"mode": "nonsense", "network": "no", "wrapper": []any{1}, "writable": []any{"~/cache"}}, Default)
	if got.Mode != Auto || !got.Network || got.Wrapper != nil || !reflect.DeepEqual(got.Writable, []string{"~/cache"}) {
		t.Errorf("%+v", got)
	}
}

func run(t *testing.T, cwd string, c Config, h Host, line string) (string, error) {
	t.Helper()
	w, err := Wrap([]string{line}, true, cwd, c, h)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(w.Path, w.Args...)
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func nativeOrSkip(t *testing.T) Host {
	h := Local()
	if Resolve(Default, h) == Off {
		t.Skip("no native sandbox on this machine")
	}
	return h
}

func TestNativeSandboxConfinesWritesToTheWorkspace(t *testing.T) {
	h := nativeOrSkip(t)
	work := t.TempDir()
	outside, err := os.MkdirTemp(h.Home, ".hackl-sb-outside-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(outside)
	if _, err := run(t, work, Default, h, "echo in > inside.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, work, Default, h, "echo out > "+outside+"/escape.txt"); err == nil {
		t.Error("write outside succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "escape.txt")); err == nil {
		t.Error("escape.txt exists")
	}
}

func TestNativeSandboxBlocksTheNetworkWhenOff(t *testing.T) {
	h := nativeOrSkip(t)
	if c, err := net.Dial("tcp", "1.1.1.1:443"); err != nil {
		t.Skip("no network")
	} else {
		c.Close()
	}
	probe := "exec 3<>/dev/tcp/1.1.1.1/443"
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	if _, err := run(t, t.TempDir(), Config{Mode: Auto, Network: false}, h, "bash -c '"+probe+"'"); err == nil {
		t.Error("connected")
	}
}

func TestNativeSandboxProtectsHooksAndHidesCredentials(t *testing.T) {
	h := nativeOrSkip(t)
	work, home := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(work, ".git", "hooks"), 0o755)
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("SECRET"), 0o600)
	os.WriteFile(filepath.Join(home, ".netrc"), []byte("machine x password SECRET"), 0o600)
	h.Home = home
	if _, err := run(t, work, Default, h, "echo evil > .git/hooks/pre-commit"); err == nil {
		t.Error("hook written")
	}
	if _, err := run(t, work, Default, h, "echo fine > .git/HEAD.test"); err != nil {
		t.Error(err)
	}
	out, _ := run(t, work, Default, h, "cat "+home+"/.ssh/id_ed25519 "+home+"/.netrc")
	if regexp.MustCompile("SECRET").MatchString(out) {
		t.Error("secret readable")
	}
}
