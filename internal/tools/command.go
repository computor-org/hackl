package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/computor-org/hackl/internal/policy"
	"github.com/computor-org/hackl/internal/sandbox"
)

// ApprovalRequest is a question to the user. For commands it carries the
// prefix an approval covers, whether to warn, and the scopes a frontend may
// offer.
type ApprovalRequest struct {
	Title        string         `json:"title"`
	Detail       string         `json:"detail"`
	ApproveLabel string         `json:"approveLabel"`
	DenyLabel    string         `json:"denyLabel"`
	Prefix       string         `json:"prefix,omitempty"`
	Risky        bool           `json:"risky,omitempty"`
	Scopes       []policy.Scope `json:"scopes,omitempty"`
	// Leaves the sandbox: never approved by a blanket --yes.
	Unsandboxed bool `json:"unsandboxed,omitempty"`
}

// Approval is the user's answer.
type Approval struct {
	Approved bool
	Scope    policy.Scope
}

// Approver asks the user. A nil Approver denies everything.
type Approver func(context.Context, ApprovalRequest) Approval

var allScopes = []policy.Scope{policy.Once, policy.Session, policy.Always}

// Commands runs run_command in a workspace.
type Commands struct {
	Root    string
	Sandbox sandbox.Config
	Host    sandbox.Host
	// Yolo skips the policy and approvals and runs lines through a shell.
	Yolo  bool
	Audit func(string)
	Ask   Approver
	Git   *GitGate
}

const (
	defaultCommandTimeout = 120 * time.Second
	opaqueReason          = "The line uses shell features Hackl cannot check, such as variables or here-documents. It runs in the sandbox."
	chainRefusal          = "Only plain commands joined by &&, ||, ; or | and redirections to files run in Agent mode. $(...), backticks, variables, here-documents and & need Yolo mode."
)

func (c *Commands) ask(ctx context.Context, r ApprovalRequest) Approval {
	if c.Ask == nil {
		return Approval{}
	}
	a := c.Ask(ctx, r)
	if a.Scope == "" {
		a.Scope = policy.Once
	}
	return a
}

// Run classifies, asks where needed, and runs the command.
func (c *Commands) Run(ctx context.Context, r RunCommandRequest) Result {
	if c.Root == "" {
		return Fail("No workspace is open.")
	}
	if c.Host.Exists == nil {
		c.Host = sandbox.Local()
	}
	words := append([]string{r.Cmd}, r.Args...)
	if c.Yolo {
		line := strings.Join(words, " ")
		audit := c.Audit
		if audit == nil {
			audit = func(s string) { fmt.Fprintf(os.Stderr, "[hackl] %s\n", s) }
		}
		audit(fmt.Sprintf("yolo run_command: %s (cwd: %s)", line, c.Root))
		return c.spawn(ctx, []string{line}, true, c.Sandbox, r.TimeoutMS)
	}
	mode := sandbox.Resolve(c.Sandbox, c.Host)
	sandboxed := mode != sandbox.Off
	// Without a sandbox Windows runs chains through cmd.exe; a wrapper such
	// as WSL runs them through /bin/sh.
	cmdExe := c.Host.OS == "windows" && !sandboxed
	o := policy.Options{WorkspaceRoot: c.Root, PackageScripts: packageScripts(c.Root), Sandboxed: sandboxed, AllowedPrefixes: policy.AllowedPrefixes()}
	// A line like `cd build && make` runs through the shell once every command
	// in it passes on its own.
	var verdict policy.Result
	var line string
	shell := false
	// A whole line in cmd with quotes, such as grep -n "a b" f, is a shell
	// line too: run as one argv entry it named a program that does not exist.
	if policy.LooksLikeShellLine(words) || len(r.Args) == 0 && strings.ContainsAny(r.Cmd, " \t") {
		line = strings.Join(words, " ")
		chain := policy.ParseChain(line, cmdExe)
		switch {
		case chain != nil:
			verdict = policy.ClassifyChain(chain, o)
		case !sandboxed:
			return Fail(chainRefusal)
		default:
			// The policy cannot read $?, variables or here-documents, but the
			// sandbox still bounds what the line can touch, so the user decides
			// once instead of the model rewriting the line.
			verdict = policy.Result{Decision: policy.Ask, Risky: true, Reason: opaqueReason}
		}
		shell = true
	} else {
		verdict = policy.Classify(r.Cmd, r.Args, o)
		verdict.Prefix = policy.Prefix(r.Cmd, r.Args)
		line = policy.CommandLine(r.Cmd, r.Args, false)
	}
	if verdict.Decision == policy.Deny {
		return Fail("%s", verdict.Reason)
	}
	if res := c.Git.Check(ctx, c.Root, c.ask); !res.OK {
		return res
	}
	if verdict.Decision == policy.Ask {
		prefix := verdict.Prefix
		if prefix == "" {
			prefix = policy.Prefix(r.Cmd, r.Args)
		}
		title := "Run command?"
		if verdict.Risky {
			title = "Run risky command?"
		}
		scopes := allScopes
		if verdict.Reason == opaqueReason {
			scopes = []policy.Scope{policy.Once}
		}
		a := c.ask(ctx, ApprovalRequest{Title: title, Detail: line + "\n\n" + verdict.Reason, ApproveLabel: "Run", DenyLabel: "Deny",
			Prefix: prefix, Risky: verdict.Risky, Scopes: scopes})
		if !a.Approved {
			return Fail("Command denied by user.")
		}
		switch a.Scope {
		case policy.Session:
			policy.AllowForSession(prefix)
		case policy.Always:
			policy.AllowForSession(prefix)
			policy.PersistAllowedCommand(prefix)
		}
	}
	argv := words
	if shell {
		argv = []string{line}
	}
	res := c.spawn(ctx, argv, shell, c.Sandbox, r.TimeoutMS)
	if sandboxed && !res.OK && LooksLikeSandboxDenial(res.Content) {
		return c.offerUnsandboxed(ctx, argv, shell, line, res, r.TimeoutMS)
	}
	return res
}

var (
	notRunnable   = regexp.MustCompile(`^exit 12[67]\b`)
	sandboxDenial = regexp.MustCompile(`(?i)read-only file system|operation not permitted|permission denied|\bE(?:ROFS|PERM|ACCES)\b|sandbox`)
)

// LooksLikeSandboxDenial: exit codes 126 and 127 mean "not executable" and
// "not found", not a denial.
func LooksLikeSandboxDenial(content string) bool {
	return !notRunnable.MatchString(content) && sandboxDenial.MatchString(content)
}

// offerUnsandboxed: a command the sandbox stopped, such as git push needing
// ~/.ssh, may run outside it once the user agrees, for this one run.
func (c *Commands) offerUnsandboxed(ctx context.Context, argv []string, shell bool, line string, failed Result, timeoutMS int) Result {
	tail := strings.Split(failed.Content, "\n")
	tail = tail[max(0, len(tail)-3):]
	a := c.ask(ctx, ApprovalRequest{Title: "Run without the sandbox?",
		Detail:       line + "\n\nThe command failed inside the sandbox, which keeps writes in the workspace and hides credentials such as ~/.ssh:\n" + strings.Join(tail, "\n"),
		ApproveLabel: "Run unsandboxed", DenyLabel: "Keep the failure", Risky: true, Unsandboxed: true})
	if !a.Approved {
		return failed
	}
	return c.spawn(ctx, argv, shell, sandbox.Config{Mode: sandbox.Off}, timeoutMS)
}

func (c *Commands) spawn(ctx context.Context, argv []string, shell bool, cfg sandbox.Config, timeoutMS int) Result {
	host := c.Host
	if host.Exists == nil {
		host = sandbox.Local()
	}
	// cmd.exe builtins such as dir and type are no programs of their own.
	if host.OS == "windows" && !shell && sandbox.Resolve(cfg, host) == sandbox.Off && cmdBuiltins[strings.ToLower(argv[0])] {
		for _, w := range argv {
			if strings.ContainsAny(w, `%^!"`) {
				return Fail("cmd.exe would expand or re-quote %s; run it without %%, ^, ! and quotes.", w)
			}
		}
		argv, shell = []string{cmdLine(argv)}, true
	}
	w, err := sandbox.Wrap(argv, shell, c.Root, cfg, host)
	if err != nil {
		return Fail("%s", err)
	}
	timeout := defaultCommandTimeout
	if timeoutMS > 0 {
		timeout = time.Duration(timeoutMS) * time.Millisecond
	}
	return RunProcess(ctx, w.Path, w.Args, c.Root, timeout, w.Label)
}

var cmdBuiltins = map[string]bool{"dir": true, "type": true, "echo": true, "copy": true, "move": true, "del": true, "erase": true,
	"mkdir": true, "md": true, "rmdir": true, "rd": true, "ren": true, "rename": true, "cd": true, "set": true, "ver": true, "vol": true}

// cmdLine quotes arguments for cmd.exe; the policy has already judged them
// word by word, and spawn refuses the characters cmd.exe expands.
func cmdLine(argv []string) string {
	words := make([]string, len(argv))
	for i, w := range argv {
		if w == "" || strings.ContainsAny(w, " \t&|<>()") {
			w = `"` + w + `"`
		}
		words[i] = w
	}
	return strings.Join(words, " ")
}

// RunProcess runs a process with a timeout, keeps the head and tail of its
// output, and kills its whole process group when it ends early.
func RunProcess(ctx context.Context, path string, args []string, dir string, timeout time.Duration, label string) Result {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := NewOutputBuffer(OutputHeadChars, OutputTailChars)
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	// A grandchild that left the group must not keep Wait open forever.
	cmd.WaitDelay = 2 * time.Second
	setProcessGroup(cmd)
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return Fail("%s", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		seconds := time.Since(started).Seconds()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			return Fail("%s", err)
		}
		return Result{OK: code == 0, Content: CommandResultText(fmt.Sprintf("exit %d", code), label, seconds, out)}
	case <-ctx.Done():
		killProcessGroup(cmd)
		<-done
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Fail("Command timed out.\n%s", CommandResultText("timeout", label, time.Since(started).Seconds(), out))
		}
		return Fail("Command cancelled.")
	}
}

func packageScripts(root string) map[string]bool {
	var pkg struct {
		Scripts map[string]any `json:"scripts"`
	}
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil || json.Unmarshal(data, &pkg) != nil {
		return nil
	}
	out := map[string]bool{}
	for name, v := range pkg.Scripts {
		if _, ok := v.(string); ok {
			out[name] = true
		}
	}
	return out
}

// GitGate asks once before the first change in a workspace that is not a Git
// repository, where no diff or history can review or undo it.
type GitGate struct {
	mu       sync.Mutex
	approved map[string]bool
}

// NewGitGate starts with no approvals.
func NewGitGate() *GitGate { return &GitGate{approved: map[string]bool{}} }

// Check returns OK when root is in a repository or the user agreed.
func (g *GitGate) Check(ctx context.Context, root string, ask func(context.Context, ApprovalRequest) Approval) Result {
	if g == nil || root == "" || FindGitRoot(root) != "" {
		return Result{OK: true}
	}
	g.mu.Lock()
	ok := g.approved[root]
	g.mu.Unlock()
	if ok {
		return Result{OK: true}
	}
	a := ask(ctx, ApprovalRequest{Title: "Workspace is not a Git repository",
		Detail:       "Hackl cannot rely on Git diff/history to review or recover changes in this workspace. Continue?",
		ApproveLabel: "Continue", DenyLabel: "Cancel"})
	if !a.Approved {
		return Fail("Action cancelled because the workspace is not a Git repository.")
	}
	g.mu.Lock()
	g.approved[root] = true
	g.mu.Unlock()
	return Result{OK: true}
}

// FindGitRoot returns the folder holding .git at or above start, or "".
func FindGitRoot(start string) string {
	dir, err := filepath.Abs(start)
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}
