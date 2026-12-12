// Package sandbox isolates run_command. Reads stay unrestricted so compilers,
// interpreters and caches keep working. Writes are limited to the workspace,
// the temp directories and configured extra paths, and the network can be
// switched off. "wrapper" prefixes every command with a configured argv
// instead, for an existing container (Incus, Apple container) or WSL2.
package sandbox

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/computor-org/hackl/internal/config"
)

// Mode names an isolation method.
type Mode string

const (
	Off      Mode = "off"
	Auto     Mode = "auto"
	Bwrap    Mode = "bwrap"
	Seatbelt Mode = "seatbelt"
	Wrapper  Mode = "wrapper"
)

var modes = []Mode{Off, Auto, Bwrap, Seatbelt, Wrapper}

// Config is the "sandbox" block of the global config.
type Config struct {
	Mode Mode `json:"mode"`
	// argv prefix for Wrapper; "{cwd}" is replaced by the workspace root.
	Wrapper  []string `json:"wrapper,omitempty"`
	Network  bool     `json:"network"`
	Writable []string `json:"writable,omitempty"`
}

// Default sandboxes when the platform can, with network.
var Default = Config{Mode: Auto, Network: true}

// Host is the machine the sandbox runs on; tests replace it.
type Host struct {
	OS     string
	TmpDir string
	Home   string
	Exists func(string) bool
	IsDir  func(string) bool
}

// Local is the real machine.
func Local() Host {
	home, _ := os.UserHomeDir()
	return Host{
		OS: runtime.GOOS, TmpDir: os.TempDir(), Home: home,
		Exists: func(f string) bool { _, err := os.Stat(f); return err == nil },
		IsDir:  func(f string) bool { s, err := os.Stat(f); return err == nil && s.IsDir() },
	}
}

// Credentials a sandboxed command never reads. Reads stay open otherwise, and
// with the network on, a build script the model wrote could send these out.
var secretPaths = []string{
	".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".netrc", ".git-credentials", ".npmrc", ".pypirc",
	".config/gh", ".config/gcloud", ".config/hackl",
}

// Workspace paths a sandboxed command never writes: git hooks and config run
// later outside the sandbox, and editor and Hackl settings change what runs.
var protectedPaths = []string{".git/hooks", ".git/config", ".hackl", ".vscode"}

// Hidden is a path replaced by an empty one.
type Hidden struct {
	Path string
	Dir  bool
}

// Limits are the paths hidden from and write-protected in the sandbox.
type Limits struct {
	Hidden   []Hidden
	ReadOnly []string
}

// LimitsFor lists the existing secret and protected paths.
func LimitsFor(cwd string, h Host) Limits {
	var l Limits
	for _, e := range secretPaths {
		f := filepath.Join(h.Home, e)
		if h.Exists(f) {
			l.Hidden = append(l.Hidden, Hidden{f, h.IsDir == nil || h.IsDir(f)})
		}
	}
	for _, e := range protectedPaths {
		if f := filepath.Join(cwd, e); h.Exists(f) {
			l.ReadOnly = append(l.ReadOnly, f)
		}
	}
	return l
}

// Command is what actually runs.
type Command struct {
	Path string
	Args []string
	// Label says what isolation applies, for the tool result and audit line.
	Label string
}

var bwrapCandidates = []string{"/usr/bin/bwrap", "/bin/bwrap", "/usr/local/bin/bwrap"}

const sandboxExec = "/usr/bin/sandbox-exec"

// Wrap turns argv into the sandboxed command. With shell, argv is one shell
// line run by /bin/sh -c (cmd.exe /C on Windows without a sandbox).
func Wrap(argv []string, shell bool, cwd string, c Config, h Host) (Command, error) {
	mode := Resolve(c, h)
	if shell {
		// A wrapper such as WSL runs a POSIX shell even on a Windows host.
		argv = shellArgv(strings.Join(argv, " "), h.OS == "windows" && mode == Off)
	}
	switch mode {
	case Off:
		return Command{Path: argv[0], Args: argv[1:], Label: "no sandbox"}, nil
	case Wrapper:
		var prefix []string
		for _, p := range c.Wrapper {
			prefix = append(prefix, strings.ReplaceAll(p, "{cwd}", cwd))
		}
		if len(prefix) == 0 {
			return Command{}, errors.New("sandbox mode wrapper needs a wrapper command")
		}
		return Command{Path: prefix[0], Args: append(prefix[1:], argv...), Label: "wrapper " + prefix[0]}, nil
	}
	writable := writablePaths(cwd, c, h)
	limits := LimitsFor(cwd, h)
	if mode == Bwrap {
		bwrap := "bwrap"
		for _, f := range bwrapCandidates {
			if h.Exists(f) {
				bwrap = f
				break
			}
		}
		return Command{Path: bwrap, Args: append(BwrapArgs(cwd, writable, c.Network, limits), argv...), Label: "bwrap"}, nil
	}
	return Command{Path: sandboxExec, Args: append([]string{"-p", SeatbeltProfile(writable, c.Network, limits)}, argv...), Label: "seatbelt"}, nil
}

func shellArgv(line string, cmdExe bool) []string {
	if cmdExe {
		return []string{"cmd.exe", "/d", "/s", "/c", line}
	}
	return []string{"/bin/sh", "-c", line}
}

// Resolve picks the concrete mode for Auto.
func Resolve(c Config, h Host) Mode {
	if c.Mode != Auto && c.Mode != "" {
		return c.Mode
	}
	if len(c.Wrapper) > 0 {
		return Wrapper
	}
	if h.OS == "linux" && slices.ContainsFunc(bwrapCandidates, h.Exists) {
		return Bwrap
	}
	if h.OS == "darwin" && h.Exists(sandboxExec) {
		return Seatbelt
	}
	return Off
}

func writablePaths(cwd string, c Config, h Host) []string {
	var out []string
	for _, e := range append([]string{cwd, h.TmpDir, "/tmp"}, c.Writable...) {
		if strings.HasPrefix(e, "~/") {
			e = filepath.Join(h.Home, e[2:])
		}
		if filepath.IsAbs(e) && h.Exists(e) && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// BwrapArgs binds the root read-only and the writable paths again on top, at
// their real absolute paths and under the same uid, so file ownership and
// paths in compiler output match the host.
func BwrapArgs(cwd string, writable []string, network bool, l Limits) []string {
	args := []string{"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc"}
	for _, d := range writable {
		args = append(args, "--bind", d, d)
	}
	// After the writable binds, so these win inside the workspace.
	for _, f := range l.ReadOnly {
		args = append(args, "--ro-bind", f, f)
	}
	for _, e := range l.Hidden {
		if e.Dir {
			args = append(args, "--tmpfs", e.Path)
		} else {
			args = append(args, "--ro-bind", "/dev/null", e.Path)
		}
	}
	if !network {
		args = append(args, "--unshare-net")
	}
	return append(args, "--die-with-parent", "--chdir", cwd, "--")
}

// SeatbeltProfile relies on Seatbelt applying the last matching rule, so the
// write grants follow the blanket write denial.
func SeatbeltProfile(writable []string, network bool, l Limits) string {
	lines := []string{
		"(version 1)",
		"(allow default)",
		`(deny file-write* (subpath "/"))`,
		`(allow file-write* (literal "/dev/null") (literal "/dev/stdout") (literal "/dev/stderr") (regex #"^/dev/tty") (regex #"^/dev/fd/"))`,
	}
	for _, d := range writable {
		for _, v := range macosAliases(d) {
			lines = append(lines, "(allow file-write* (subpath "+sbpl(v)+"))")
		}
	}
	for _, f := range l.ReadOnly {
		for _, v := range macosAliases(f) {
			lines = append(lines, "(deny file-write* (subpath "+sbpl(v)+"))")
		}
	}
	for _, e := range l.Hidden {
		kind := "literal"
		if e.Dir {
			kind = "subpath"
		}
		for _, v := range macosAliases(e.Path) {
			lines = append(lines, "(deny file-read* file-write* ("+kind+" "+sbpl(v)+"))")
		}
	}
	if !network {
		lines = append(lines, "(deny network*)", "(allow network* (remote unix-socket))",
			// Only the remote side: a (local ip ...) filter also matched outbound
			// connections to the internet on macOS 26.
			`(allow network-outbound (remote ip "localhost:*"))`)
	}
	return strings.Join(lines, "\n")
}

// macosAliases: /tmp, /var and /etc are symlinks into /private on macOS, and
// Seatbelt matches the resolved path.
func macosAliases(dir string) []string {
	out := []string{dir}
	for _, p := range []string{"/tmp", "/var", "/etc"} {
		if dir == p || strings.HasPrefix(dir, p+"/") {
			out = append(out, "/private"+dir)
		}
	}
	return out
}

func sbpl(v string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), `"`, `\"`) + `"`
}

// Parse validates a "sandbox" block. Unknown or malformed fields fall back to
// base instead of weakening isolation.
func Parse(raw map[string]any, base Config) Config {
	out := base
	if m, ok := raw["mode"].(string); ok && slices.Contains(modes, Mode(m)) {
		out.Mode = Mode(m)
	}
	if n, ok := raw["network"].(bool); ok {
		out.Network = n
	}
	if w, ok := stringList(raw["wrapper"]); ok && len(w) > 0 {
		out.Wrapper = w
	}
	if w, ok := stringList(raw["writable"]); ok {
		out.Writable = w
	}
	return out
}

func stringList(v any) ([]string, bool) {
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, i := range items {
		s, ok := i.(string)
		if !ok || s == "" {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// FromEnv applies HACKL_SANDBOX=off|auto|bwrap|seatbelt|wrapper,
// HACKL_SANDBOX_NETWORK=0|1 and HACKL_SANDBOX_WRAPPER='["wsl.exe","--cd","{cwd}","-e"]'.
func FromEnv(base Config) Config {
	out := base
	if m := strings.TrimSpace(os.Getenv("HACKL_SANDBOX")); slices.Contains(modes, Mode(m)) {
		out.Mode = Mode(m)
	}
	switch strings.TrimSpace(os.Getenv("HACKL_SANDBOX_NETWORK")) {
	case "0", "false":
		out.Network = false
	case "1", "true":
		out.Network = true
	}
	if w := strings.TrimSpace(os.Getenv("HACKL_SANDBOX_WRAPPER")); w != "" {
		var parsed []any
		if json.Unmarshal([]byte(w), &parsed) == nil {
			if list, ok := stringList(any(parsed)); ok && len(list) > 0 {
				out.Wrapper = list
			}
		}
	}
	return out
}

// Load reads the global config plus the environment.
func Load() Config {
	var file struct {
		Sandbox map[string]any `json:"sandbox"`
	}
	config.ReadJSON(config.Path(), &file)
	return FromEnv(Parse(file.Sandbox, Default))
}
