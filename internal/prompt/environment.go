package prompt

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/computor-org/hackl/internal/sandbox"
)

// Environment is what the model cannot see but needs to pick commands that
// work: the system, the shell and what the sandbox allows. It goes into the
// system prompt and changes at most daily, so the cached prompt prefix stays
// valid.
func Environment(mode Mode, root string, sb sandbox.Config, now time.Time) string {
	if root == "" {
		root = "none"
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "sh"
		if runtime.GOOS == "windows" {
			shell = "cmd.exe"
		}
	}
	lines := []string{
		"environment:",
		"- system: " + osName() + " " + arch() + ", shell " + filepath.Base(shell),
		"- date: " + now.Format("2006-01-02"),
		"- workspace: " + root,
	}
	if mode == Agent || mode == Yolo {
		lines = append(lines, "- commands: start in the workspace, "+sandboxSummary(sb))
	}
	if mode == Agent {
		if sandbox.Resolve(sb, sandbox.Local()) == sandbox.Off {
			lines = append(lines, "- approval: read-only commands run directly, others wait for the user's approval")
		} else {
			lines = append(lines, "- approval: commands run without asking, git commands that change history wait for the user's approval")
		}
	}
	return strings.Join(lines, "\n")
}

func arch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	}
	return runtime.GOARCH
}

func sandboxSummary(sb sandbox.Config) string {
	switch mode := sandbox.Resolve(sb, sandbox.Local()); mode {
	case sandbox.Off:
		return "no sandbox"
	case sandbox.Wrapper:
		if len(sb.Wrapper) > 0 {
			return "run through " + sb.Wrapper[0]
		}
		return "run through a wrapper"
	default:
		network := "network on"
		if !sb.Network {
			network = "no network"
		}
		return "sandboxed (" + string(mode) + "): writes only in the workspace and temp folders, .git/hooks and credentials such as ~/.ssh blocked, " + network
	}
}

func osName() string {
	switch runtime.GOOS {
	case "darwin":
		return "macOS"
	case "windows":
		return "Windows"
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft") {
		return "Linux (WSL2)"
	}
	return "Linux"
}
