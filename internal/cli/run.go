package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/app"
	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/checkpoint"
	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/engine"
	"github.com/computor-org/hackl/internal/policy"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/sessions"
	"github.com/computor-org/hackl/internal/tools"
	"github.com/computor-org/hackl/internal/update"
)

// errReported marks a failure the renderer already printed.
var errReported = errors.New("reported")

// Main runs the command and returns the exit code.
func Main(argv []string) int {
	if len(argv) > 0 && argv[0] == "__engine-host" {
		return engineHost()
	}
	if len(argv) > 0 && argv[0] == "__update" {
		return update.Child(app.Version)
	}
	a, err := Parse(argv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hackl: %s\n", err)
		return 2
	}
	switch {
	case a.Help:
		fmt.Print(Help)
		return 0
	case a.Version:
		fmt.Println(app.Version)
		return 0
	}
	// The engine host is a child process, so these travel through the environment.
	if a.Runtime != "" {
		os.Setenv("HACKL_RUNTIME", a.Runtime)
	}
	if a.Workflow != "" {
		os.Setenv("HACKL_WORKFLOW", a.Workflow)
	}
	if a.Command != "update" {
		update.Background(app.Version)
	}
	var code int
	switch a.Command {
	case "update":
		code, err = Update()
	case "serve":
		code, err = Serve(a)
	case "models":
		code, err = Models(a)
	case "acp":
		code, err = ACP(a)
	case "lsp":
		code, err = LSP(a)
	case "doctor":
		code, err = Doctor(a)
	default:
		code, err = run(a)
	}
	if err != nil {
		if !errors.Is(err, errReported) {
			fmt.Fprintf(os.Stderr, "hackl: %s\n", err)
		}
		if code == 0 {
			code = 1
		}
	}
	return code
}

func engineHost() int {
	h := &engine.Host{Mode: "leased", AllowDownload: true}
	ok, err := h.Listen(context.Background(), "", nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hackl: %s\n", err)
		return 1
	}
	if !ok {
		return 0
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, termSignal)
	select {
	case <-sig:
		h.Close()
	case <-h.Done():
	}
	return 0
}

// HostCommand starts a leased coordinator from this binary.
func HostCommand() []string {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	return []string{exe, "__engine-host"}
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// lines reads stdin lines on one goroutine, so the REPL and approval
// prompts share it.
type lines struct {
	ch   chan string
	once sync.Once
}

func newLines(r io.Reader) *lines {
	l := &lines{ch: make(chan string)}
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			l.ch <- sc.Text()
		}
		close(l.ch)
	}()
	return l
}

func (l *lines) ask(ctx context.Context, q string) (string, bool) {
	fmt.Fprint(os.Stdout, q)
	select {
	case s, ok := <-l.ch:
		return s, ok
	case <-ctx.Done():
		return "", false
	}
}

// approver: non-interactive runs deny unless --yes, which never covers a
// run outside the sandbox.
func approver(yes bool, in *lines) tools.Approver {
	var mu sync.Mutex
	return func(ctx context.Context, r tools.ApprovalRequest) tools.Approval {
		if yes {
			return tools.Approval{Approved: !r.Unsandboxed}
		}
		if in == nil {
			return tools.Approval{}
		}
		mu.Lock()
		defer mu.Unlock()
		warning := ""
		if r.Risky {
			warning = "WARNING: "
		}
		if r.Prefix != "" && len(r.Scopes) > 0 {
			ans, _ := in.ask(ctx, fmt.Sprintf("\n%s%s\n%s\n[y] once  [s] %q for this session  [a] %q always  [N] no: ", warning, r.Title, r.Detail, r.Prefix, r.Prefix))
			switch strings.ToLower(strings.TrimSpace(ans)) {
			case "s", "session":
				return tools.Approval{Approved: true, Scope: policy.Session}
			case "a", "always":
				return tools.Approval{Approved: true, Scope: policy.Always}
			case "y", "yes":
				return tools.Approval{Approved: true, Scope: policy.Once}
			}
			return tools.Approval{}
		}
		ans, _ := in.ask(ctx, fmt.Sprintf("\n%s%s\n%s\n%s/%s? [y/N] ", warning, r.Title, r.Detail, r.ApproveLabel, r.DenyLabel))
		a := strings.ToLower(strings.TrimSpace(ans))
		return tools.Approval{Approved: a == "y" || a == "yes", Scope: policy.Once}
	}
}

const yoloWarning = "WARNING: yolo mode is active. Hackl will run any command with no policy and no approval prompts. " +
	"You are responsible for what happens. Use a clean branch or a sandbox.\n"

func run(a Args) (int, error) {
	cwd, _ := os.Getwd()
	if a.Cwd != "" {
		cwd, _ = filepath.Abs(a.Cwd)
	}
	s := config.Load(cwd)
	if a.Endpoint != "" {
		s.Endpoint, s.EndpointConfigured = a.Endpoint, true
	}
	if a.APIKey != "" {
		s.APIKey = a.APIKey
	}
	if a.Model != "" {
		s.Model = a.Model
	}
	if a.Effort != "" {
		s.ReasoningEffort = a.Effort
	}
	if a.Thinking {
		s.EnableThinking = true
	}
	if a.MaxToolCalls > 0 {
		s.MaxToolCalls = a.MaxToolCalls
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	var lease *engine.Lease
	if !a.Codex && !s.EndpointConfigured {
		var err error
		lease, err = engine.Acquire(ctx, engine.AcquireOptions{Kind: "cli", HostCommand: HostCommand(),
			Log: func(t string) { fmt.Fprintln(os.Stderr, t) }})
		if err != nil {
			return 1, err
		}
		defer lease.Release()
		if lease.Status.Endpoint != "" {
			s.Endpoint, s.EndpointConfigured = lease.Status.Endpoint, true
		}
	}

	stdinTTY := isTerminal(os.Stdin)
	p := a.Prompt
	if !stdinTTY && p == "" {
		data, _ := io.ReadAll(os.Stdin)
		p = strings.TrimSpace(string(data))
	}
	interactive := p == "" && !a.JSON && stdinTTY && a.Command != "review"
	color := !a.NoColor && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && isTerminal(os.Stdout) && !a.JSON
	var in *lines
	if stdinTTY && !a.JSON {
		in = newLines(os.Stdin)
	}
	ap, err := app.Open(ctx, app.Options{Cwd: cwd, Settings: s, Codex: a.Codex, MCPFilter: a.MCPFilter, SandboxMode: a.Sandbox, Ask: approver(a.Yes, in)})
	if err != nil {
		return 1, err
	}
	defer ap.Close()

	sess, err := pickSession(a, cwd, ap.Model)
	if sess == nil || err != nil {
		return 0, err
	}
	persist := s.PersistSessions && a.Command != "review"
	save := func() {
		if persist {
			sess.Save()
		}
	}
	if interactive {
		err = repl(ap, in, a, color, sess, save, s.MaxToolCalls)
	} else {
		err = oneShot(ctx, ap, a, color, reviewPrompt(a, p), sess, save, s.MaxToolCalls)
	}
	if persist && len(sess.History) > 0 && !a.JSON {
		fmt.Fprintf(os.Stderr, "session %s (hackl --resume %s)\n", sess.ID, sess.ID)
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func reviewPrompt(a Args, p string) string {
	if a.Command != "review" {
		return p
	}
	return prompt.Review(p)
}

// pickSession lists the folder's sessions for a bare --resume and returns nil.
func pickSession(a Args, cwd, model string) (*sessions.Session, error) {
	switch {
	case a.Resume == "-":
		list := sessions.List(cwd)
		if len(list) == 0 {
			fmt.Println("No saved sessions for this folder.")
		}
		for _, s := range list {
			fmt.Println(s.Describe())
		}
		return nil, nil
	case a.Resume != "":
		s := sessions.Load(a.Resume)
		if s == nil {
			return nil, fmt.Errorf("no saved session %s", a.Resume)
		}
		return s, nil
	case a.Continue:
		if list := sessions.List(cwd); len(list) > 0 {
			return list[0], nil
		}
		fmt.Fprintln(os.Stderr, "hackl: no saved session for this folder, starting a new one.")
	}
	return sessions.New(cwd, a.Mode, model), nil
}

func turn(ctx context.Context, ap *app.App, r *Renderer, p, mode string, history []chat.Message, staged bool, commit string, annotate bool, maxCalls int) ([]chat.Message, error) {
	g := Gather(ap.Session.Root, p, staged, commit)
	ans, err := ap.Session.Turn(ctx, agent.TurnInput{Prompt: p, Context: g.Context, Mode: prompt.ParseMode(mode), Targets: g.Targets,
		History: history, CreateAnnotations: annotate, Images: g.Images, MaxToolCalls: maxCalls}, r.Handle)
	if err != nil {
		if r.ErrorShown {
			return nil, errReported
		}
		return nil, err
	}
	return append(ans.Transcript, chat.Message{Role: chat.Assistant, Content: ans.Content}), nil
}

func oneShot(ctx context.Context, ap *app.App, a Args, color bool, p string, s *sessions.Session, save func(), maxCalls int) error {
	if p == "" {
		fmt.Fprintln(os.Stderr, "hackl: no prompt. Pass a prompt, pipe stdin, or run interactively.")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	r := &Renderer{JSON: a.JSON, Color: color, Thinking: a.Thinking, Out: os.Stdout, Err: os.Stderr}
	review := a.Command == "review"
	mode := a.Mode
	if review {
		mode = "work"
	} else if mode == "yolo" && !a.JSON {
		fmt.Fprint(os.Stderr, yoloWarning)
	}
	added, err := turn(ctx, ap, r, p, mode, s.History, a.Staged, a.Commit, review, maxCalls)
	if err != nil {
		return err
	}
	s.History = append(append(s.History, chat.Message{Role: chat.User, Content: p}), added...)
	save()
	return nil
}

const replHelp = `commands:
  /mode ask|edit|work|agent|yolo  change tool permissions (yolo runs any command)
  /model                      show the model fixed for this session
  /mcp                        show MCP server status
  /clear                      clear conversation context
  /undo                       restore the files the last agent turn changed
  /help                       this help
  /quit                       exit
mention files with @path or @path:start-end.
`

func repl(ap *app.App, in *lines, a Args, color bool, s *sessions.Session, save func(), maxCalls int) error {
	mode := a.Mode
	if len(s.History) > 0 {
		turns := 0
		for _, m := range s.History {
			if prompt.IsTurnStart(m) {
				turns++
			}
		}
		fmt.Printf("Resumed session %s with %d earlier turns.\n", s.ID, turns)
	}
	fmt.Printf("%s  endpoint %s\n", StatusLine(mode, ap.Model, color), ap.Endpoint)
	fmt.Println("Type a prompt, or /help. Ctrl+D to exit.")
	if mode == "yolo" {
		fmt.Print(yoloWarning)
	}
	for {
		line, ok := in.ask(context.Background(), "> ")
		if !ok {
			fmt.Println()
			return nil
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "/") {
			if slash(line, ap, &mode, s) {
				return nil
			}
			continue
		}
		// Ctrl+C cancels the turn, not the REPL.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		r := &Renderer{Color: color, Thinking: a.Thinking, Out: os.Stdout, Err: os.Stderr}
		added, err := turn(ctx, ap, r, line, mode, s.History, a.Staged, "", false, maxCalls)
		stop()
		if err != nil {
			if !errors.Is(err, errReported) && !errors.Is(err, context.Canceled) {
				fmt.Fprintf(os.Stderr, "error: %s\n", err)
			}
			continue
		}
		s.History = append(append(s.History, chat.Message{Role: chat.User, Content: line}), added...)
		save()
	}
}

// slash runs a REPL command and reports whether to quit.
func slash(line string, ap *app.App, mode *string, s *sessions.Session) bool {
	fields := strings.Fields(line[1:])
	cmd, arg := "", ""
	if len(fields) > 0 {
		cmd = fields[0]
		arg = strings.Join(fields[1:], " ")
	}
	switch cmd {
	case "quit", "exit":
		return true
	case "help":
		fmt.Print(replHelp)
	case "clear":
		s.History = s.History[:0]
		fmt.Println("context cleared")
	case "mode":
		if modes[arg] {
			*mode = arg
			fmt.Println("mode: " + arg)
			if arg == "yolo" {
				fmt.Print(yoloWarning)
			}
		} else {
			fmt.Printf("mode: %s (use /mode ask|edit|work|agent|yolo)\n", *mode)
		}
	case "undo":
		msg, err := checkpoint.Undo(ap.Session.Root)
		if err != nil {
			msg = err.Error()
		}
		fmt.Println(msg)
	case "model":
		fmt.Printf("model: %s (change with --model and restart)\n", ap.Model)
	case "mcp":
		status := ap.MCP.Status()
		if len(status) == 0 {
			fmt.Println("mcp: no servers configured")
		}
		for _, st := range status {
			detail := fmt.Sprintf(" %d tools", st.ToolCount)
			if st.State == "failed" {
				detail = " (" + st.Error + ")"
			}
			fmt.Printf("mcp: %s [%s]%s\n", st.Name, st.State, detail)
		}
	default:
		fmt.Printf("unknown command: /%s\n", cmd)
	}
	return false
}
