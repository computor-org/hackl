package policy

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/computor-org/hackl/internal/config"
)

// Decision is what happens to a command before it runs.
type Decision string

const (
	Allow Decision = "allow"
	Ask   Decision = "ask"
	Deny  Decision = "deny"
)

// Result is a decision with its reason. Risky commands ask even when they look
// routine, and the prompt shows the reason as a warning.
type Result struct {
	Decision Decision
	Reason   string
	Risky    bool
	// Prefix is the approval unit, set by ClassifyChain.
	Prefix string
}

// Options describe the workspace a command runs in.
type Options struct {
	WorkspaceRoot  string
	PackageScripts map[string]bool
	// Build and test commands write; they run without asking only when the OS
	// sandbox confines those writes to the workspace.
	Sandboxed bool
	// Command prefixes the user allowed for this session or in their config.
	AllowedPrefixes map[string]bool
}

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

// Not blocked, but never allowed without the user: each run asks, and the
// prompt says why the command is risky.
var dangerous = set("rm", "rmdir", "del", "erase", "format", "sudo", "su", "chmod", "chown",
	"dd", "mkfs", "diskpart", "shutdown", "reboot", "curl", "wget")

var shellTokens = []string{"&&", "||", ";", "|", "|&", "&", "`", "$(", ">", "<", "\n", "\r"}

var (
	gitReadOnly    = set("status", "diff", "log", "show", "blame", "grep", "ls-files", "rev-parse", "describe", "shortlog")
	gitDestructive = set("clean", "reset", "checkout", "restore", "rm", "rebase")
	packageInstall = set("install", "i", "add", "ci", "update", "upgrade")
	readOnly       = set("ls", "cat", "head", "tail", "wc", "pwd", "echo", "grep", "egrep", "rg", "diff", "which", "file", "stat",
		"tree", "sort", "uniq", "cut", "basename", "dirname", "realpath", "du", "df", "date", "whoami", "uname",
		// Windows
		"dir", "type", "where", "findstr")
	findActions = set("-exec", "-execdir", "-delete", "-ok", "-okdir", "-fprint", "-fprintf", "-fls")
	// Build and test entry points whose effects stay inside the workspace when sandboxed.
	buildTest            = set("make", "ninja", "ctest", "pytest", "tsc", "gcc", "g++", "gfortran", "clang", "clang++", "rustc", "javac")
	buildTestSubcommands = map[string]map[string]bool{
		"cargo":  set("build", "test", "check", "clippy", "fmt", "run", "bench"),
		"go":     set("build", "test", "vet", "fmt", "run"),
		"fpm":    set("build", "test", "run"),
		"cmake":  set("--build", "-S", "-B"),
		"dotnet": set("build", "test"),
		"mvn":    set("test", "compile", "verify"),
		"gradle": set("test", "build"),
	}
	// Tools whose first non-flag argument selects what they do; approvals are
	// kept per "tool subcommand" for these and per tool otherwise.
	subcommandTools = set("git", "npm", "pnpm", "yarn", "cargo", "go", "pip", "pip3", "uv", "docker", "podman",
		"kubectl", "gh", "fpm", "dotnet", "mvn", "gradle", "brew", "apt", "conda", "poetry")
	// Global options that take a separate value come before the subcommand
	// ("git -C dir push"); their value is not the subcommand.
	optionsWithValue = map[string]map[string]bool{
		"git":     set("-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path"),
		"npm":     set("--prefix", "-w", "--workspace"),
		"cargo":   set("--manifest-path", "--config", "-Z"),
		"docker":  set("-H", "--host", "--context", "--config", "-c"),
		"kubectl": set("-n", "--namespace", "--context", "--kubeconfig"),
		"gh":      set("-R", "--repo"),
	}
)

func rank(r Result) int {
	switch {
	case r.Decision == Deny:
		return 3
	case r.Risky:
		return 2
	case r.Decision == Ask:
		return 1
	}
	return 0
}

// ClassifyChain judges each command of a chain alone, and the strictest
// result wins. cd only moves inside the workspace.
func ClassifyChain(chain *ShellChain, o Options) Result {
	worst := Result{Decision: Allow, Reason: "Every command in the line is allowed."}
	for _, words := range chain.Commands {
		cmd, args := words[0], words[1:]
		var r Result
		if commandName(cmd) == "cd" {
			target := args
			if len(target) == 0 {
				target = []string{"~"}
			}
			if outside := outsideWorkspace(target, o.WorkspaceRoot); outside != "" {
				r = risky("cd leaves the workspace: " + target[0])
			} else {
				r = Result{Decision: Allow, Reason: "cd inside the workspace."}
			}
		} else {
			// The parser already split the line at its operators; what is
			// left inside a quoted word, such as grep "a\|b", is literal text.
			r = classify(cmd, args, o, false)
		}
		if rank(r) > rank(worst) {
			r.Prefix = Prefix(cmd, args)
			worst = r
		}
	}
	var targets []string
	for _, file := range chain.Redirects {
		if file != "/dev/null" {
			targets = append(targets, file)
		}
	}
	if outside := outsideWorkspace(targets, o.WorkspaceRoot); outside != "" && rank(worst) < 2 {
		prefix := worst.Prefix
		if prefix == "" {
			prefix = Prefix(chain.Commands[0][0], nil)
		}
		worst = risky("Redirection " + strings.ToLower(outside[:1]) + outside[1:])
		worst.Prefix = prefix
	}
	return worst
}

// Classify judges one command given as argv.
func Classify(cmd string, args []string, o Options) Result { return classify(cmd, args, o, true) }

func classify(cmd string, args []string, o Options, checkTokens bool) Result {
	command := commandName(cmd)
	if command == "" {
		return Result{Decision: Deny, Reason: "Command is empty."}
	}
	tokens := append([]string{cmd}, args...)
	for _, t := range tokens {
		for _, op := range shellTokens {
			if checkTokens && strings.Contains(t, op) {
				return Result{Decision: Deny, Reason: "Shell operators and redirection are blocked."}
			}
		}
	}
	// The sandbox keeps writes in the workspace and temp folders, blocks the
	// network, and checkpoints undo a turn's file changes, so asking about
	// each command there only interrupts the work. Git can change history,
	// which checkpoints do not restore, so it keeps its own rules.
	if o.Sandboxed && command != "git" {
		return Result{Decision: Allow, Reason: fmt.Sprintf("%s runs inside the sandbox.", command)}
	}
	prefix := Prefix(cmd, args)
	allowed := o.AllowedPrefixes[prefix]
	youAllowed := Result{Decision: Allow, Reason: fmt.Sprintf("You allowed %s.", prefix)}
	if dangerous[command] {
		if allowed {
			return youAllowed
		}
		return risky(command + " can delete data, change permissions or reach the network.")
	}
	if outside := outsideWorkspace(tokens, o.WorkspaceRoot); outside != "" {
		return risky(outside)
	}
	if command == "powershell" || command == "pwsh" {
		if allowed {
			return youAllowed
		}
		return risky("PowerShell runs arbitrary script code.")
	}
	var hard *Result
	switch command {
	case "git":
		r := classifyGit(args)
		hard = &r
	case "npm":
		r := classifyNpm(args, o.PackageScripts)
		hard = &r
	}
	if hard != nil && hard.Decision == Allow {
		return *hard
	}
	if hard != nil && hard.Risky && !allowed {
		return *hard
	}
	if allowed {
		return youAllowed
	}
	if hard != nil {
		return *hard
	}
	if readOnly[command] && !(command == "rg" && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--pre") })) {
		return Result{Decision: Allow, Reason: fmt.Sprintf("Read-only %s.", command)}
	}
	if command == "find" && !slices.ContainsFunc(args, func(a string) bool { return findActions[a] }) {
		return Result{Decision: Allow, Reason: "find without actions."}
	}
	if o.Sandboxed && isBuildOrTest(command, args) {
		return Result{Decision: Allow, Reason: fmt.Sprintf("Build or test (%s) inside the sandbox.", prefix)}
	}
	return Result{Decision: Ask, Reason: "Command is not on the auto-allow list."}
}

// Prefix is the unit an approval covers: "git push", "cargo test", "python".
func Prefix(cmd string, args []string) string {
	command := commandName(cmd)
	if !subcommandTools[command] {
		return command
	}
	if sub := firstSubcommand(command, args); sub != "" {
		return command + " " + sub
	}
	return command
}

func firstSubcommand(command string, args []string) string {
	withValue := optionsWithValue[command]
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			return args[i]
		}
		if withValue[args[i]] {
			i++
		}
	}
	return ""
}

func isBuildOrTest(command string, args []string) bool {
	if buildTest[command] {
		return true
	}
	if subs, ok := buildTestSubcommands[command]; ok {
		return slices.ContainsFunc(args, func(a string) bool { return subs[a] })
	}
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	switch command {
	case "python", "python3":
		return arg(0) == "-m" && slices.Contains([]string{"pytest", "unittest", "compileall", "mypy", "ruff"}, arg(1))
	case "node":
		return arg(0) == "--test"
	case "npx":
		return slices.Contains([]string{"tsc", "vitest", "jest", "eslint", "prettier"}, arg(0))
	}
	return false
}

var plainWord = regexp.MustCompile(`^[\w@%+=:,./-]+$`)

// CommandLine renders argv as a POSIX shell line, so what the user approves
// reads the same as what runs. In shell mode the words are joined as they are.
func CommandLine(cmd string, args []string, shell bool) string {
	words := append([]string{cmd}, args...)
	if !shell {
		for i, w := range words {
			words[i] = shellQuote(w)
		}
	}
	return strings.Join(words, " ")
}

func shellQuote(word string) string {
	if plainWord.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

func classifyGit(args []string) Result {
	sub := firstSubcommand("git", args)
	if gitReadOnly[sub] {
		return Result{Decision: Allow, Reason: fmt.Sprintf("Read-only git %s.", sub)}
	}
	if gitDestructive[sub] {
		return risky(fmt.Sprintf("git %s can discard uncommitted work.", sub))
	}
	return Result{Decision: Ask, Reason: "Git command requires approval."}
}

func classifyNpm(args []string, scripts map[string]bool) Result {
	first, second := "", ""
	if len(args) > 0 {
		first = args[0]
	}
	if len(args) > 1 {
		second = args[1]
	}
	if packageInstall[first] {
		return risky("Package installs download and run third-party code.")
	}
	if first == "test" && scripts["test"] {
		return Result{Decision: Allow, Reason: "Declared npm test script."}
	}
	if first == "run" && second != "" && scripts[second] {
		return Result{Decision: Allow, Reason: fmt.Sprintf("Declared npm script: %s.", second)}
	}
	return Result{Decision: Ask, Reason: "Npm command requires approval."}
}

func outsideWorkspace(tokens []string, root string) string {
	for _, t := range tokens {
		if eq := strings.IndexByte(t, '='); eq > 0 {
			t = t[eq+1:]
		}
		if !looksLikePath(t) {
			continue
		}
		resolved := config.ExpandHome(t)
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(root, resolved)
		}
		if !config.Within(root, filepath.Clean(resolved)) {
			return "Path is outside the workspace: " + t
		}
	}
	return ""
}

func looksLikePath(t string) bool {
	return filepath.IsAbs(t) || strings.HasPrefix(t, ".") || strings.ContainsAny(t, `/\`) || t == "~" || strings.HasPrefix(t, "~/")
}

func commandName(raw string) string {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(raw)))
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		base = strings.TrimSuffix(base, ext)
	}
	return strings.TrimFunc(base, unicode.IsSpace)
}

func risky(reason string) Result { return Result{Decision: Ask, Reason: reason, Risky: true} }
