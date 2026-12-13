package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/computor-org/hackl/internal/edit"
	"github.com/computor-org/hackl/internal/policy"
	"github.com/computor-org/hackl/internal/sandbox"
)

func workspace(t *testing.T, files map[string]string) *Workspace {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(text), 0o644)
	}
	w := NewWorkspace(root)
	w.Scratch = nil
	return w
}

func TestReadFileListsFoldersWithoutIgnoredTrees(t *testing.T) {
	w := workspace(t, map[string]string{"src/a.f90": "x", "README.md": "r", "node_modules/m/i.js": "", ".hidden": "", "build/o": ""})
	r := w.ReadFile(context.Background(), ReadFileRequest{Path: "."}, 10000)
	if !r.OK || r.Content != "README.md\nsrc/" {
		t.Errorf("%q", r.Content)
	}
}

func TestDirectoryListingIsCapped(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 230; i++ {
		files[filepath.Join("d", strings.Repeat("f", 3)+string(rune('a'+i%26))+strings.Repeat("x", i/26))] = ""
	}
	w := workspace(t, files)
	r := w.ReadFile(context.Background(), ReadFileRequest{Path: "d"}, 300)
	if !strings.Contains(r.Content, "more not listed]") {
		t.Error(r.Content)
	}
}

func TestReadFileSaysWhichLinesOfHowMany(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 300; i++ {
		b.WriteString("line\n")
	}
	w := workspace(t, map[string]string{"big.txt": b.String()})
	r := w.ReadFile(context.Background(), ReadFileRequest{Path: "big.txt"}, 1000)
	if !strings.HasPrefix(r.Content, "1: line") || !strings.HasSuffix(r.Content, "[lines 1-200 of 301; read on with offset=201]") {
		t.Error(r.Content[len(r.Content)-120:])
	}
	r = w.ReadFile(context.Background(), ReadFileRequest{Path: "big.txt", Start: 290, End: 400}, 100000)
	if !strings.HasPrefix(r.Content, "290: line") || !strings.HasSuffix(r.Content, "301: ") {
		t.Error(r.Content)
	}
}

func TestPathsOutsideTheWorkspaceAreRefused(t *testing.T) {
	w := workspace(t, map[string]string{"a.txt": "a"})
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o644)
	os.Symlink(outside, filepath.Join(w.Root, "link"))
	for _, p := range []string{"../x", outside + "/secret", "link/secret"} {
		if r := w.ReadFile(context.Background(), ReadFileRequest{Path: p}, 1000); r.OK || r.Content != outsideWorkspace {
			t.Errorf("%s: %+v", p, r)
		}
	}
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: "link/new.txt", Content: "x"}); r.OK {
		t.Error("created through a symlink that leaves the workspace")
	}
	if r := w.ReadFile(context.Background(), ReadFileRequest{Path: "missing.txt"}, 1000); r.Content != "File does not exist: missing.txt" {
		t.Error(r.Content)
	}
}

func TestScratchFilesGoToTheTempFolder(t *testing.T) {
	w := workspace(t, nil)
	// The real path, as NewWorkspace keeps it: macOS keeps temp folders
	// under a symlink, Windows may give a short name.
	scratch, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w.Scratch = []string{scratch}
	p := filepath.Join(scratch, "check.f90")
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: p, Content: "print *, 1\nend\n"}); !r.OK {
		t.Fatal(r)
	}
	if r := w.ReplaceText(context.Background(), ReplaceTextRequest{Path: p, Hunks: []edit.Hunk{{Old: "1", New: "2"}}}); !r.OK {
		t.Fatal(r)
	}
	if got, _ := os.ReadFile(p); string(got) != "print *, 2\nend\n" {
		t.Errorf("%q", got)
	}
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: filepath.Join(t.TempDir(), "x"), Content: "x"}); r.OK {
		t.Error("wrote outside the workspace and the scratch folders")
	}
}

func TestCreateFileRewritesSmallFilesAndItsOwn(t *testing.T) {
	big := strings.Repeat("x\n", edit.MaxOverwriteLines+1)
	w := workspace(t, map[string]string{"old.py": "a\n", "big.py": big})
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: "pkg/new.py", Content: "  x = 1\n\n"}); !r.OK {
		t.Fatal(r)
	}
	if got, _ := os.ReadFile(filepath.Join(w.Root, "pkg/new.py")); string(got) != "  x = 1\n\n" {
		t.Errorf("%q", got)
	}
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: "old.py", Content: "b\n"}); !r.OK || r.Content != "Rewrote old.py." {
		t.Error(r)
	}
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: "old.py", Content: "# ... rest unchanged\n"}); r.OK {
		t.Error("elided rewrite accepted")
	}
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: "big.py", Content: "y\n"}); r.OK {
		t.Error("large file it did not write was rewritten")
	}
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: "pkg/gen.py", Content: big}); !r.OK {
		t.Fatal(r)
	}
	if r := w.CreateFile(context.Background(), CreateFileRequest{Path: "pkg/gen.py", Content: big + "y\n"}); !r.OK {
		t.Error("large file it wrote itself refused:", r)
	}
}

func TestReplaceTextAppliesAllHunksOrNone(t *testing.T) {
	w := workspace(t, map[string]string{"a.py": "x = 1\ny = 2\n"})
	r := w.ReplaceText(context.Background(), ReplaceTextRequest{Path: "a.py", Hunks: []edit.Hunk{{Old: "x = 1", New: "x = 3"}, {Old: "nope", New: "z"}}})
	got, _ := os.ReadFile(filepath.Join(w.Root, "a.py"))
	if r.OK || string(got) != "x = 1\ny = 2\n" {
		t.Error(r, string(got))
	}
	r = w.ReplaceText(context.Background(), ReplaceTextRequest{Path: "a.py", Hunks: []edit.Hunk{{Old: "x = 1", New: "x = 3"}, {Old: "y = 2", New: "y = 4"}}})
	got, _ = os.ReadFile(filepath.Join(w.Root, "a.py"))
	if !r.OK || string(got) != "x = 3\ny = 4\n" {
		t.Error(r, string(got))
	}
}

func TestBinaryFilesAreRefused(t *testing.T) {
	w := workspace(t, map[string]string{"b.bin": "a\x00b", "u.txt": "größe " + strings.Repeat("ä", 5000)})
	if r := w.ReadFile(context.Background(), ReadFileRequest{Path: "b.bin"}, 1000); r.OK {
		t.Error("binary read")
	}
	if r := w.ReadFile(context.Background(), ReadFileRequest{Path: "u.txt"}, 100000); !r.OK {
		t.Error(r.Content)
	}
}

func TestSearchFilesMatchesNamesLinesAndGlobs(t *testing.T) {
	w := workspace(t, map[string]string{"src/solver.f90": "subroutine solve\nend subroutine\n", "src/io.f90": "! Solve later\n", "doc/notes.md": "solver notes\n", "node_modules/x/solver.js": "solve"})
	r := w.SearchFiles(context.Background(), SearchFilesRequest{Query: "solve", Glob: "**/*.f90"})
	want := []string{"src/io.f90:1: ! Solve later", "src/solver.f90: file name match", "src/solver.f90:1: subroutine solve", "src/solver.f90:2: end subroutine"}
	got := strings.Split(r.Content, "\n")
	if !reflect.DeepEqual(got, want[:3]) && !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	if r := w.SearchFiles(context.Background(), SearchFilesRequest{Glob: "*.md"}); r.Content != "doc/notes.md: file name match" {
		t.Errorf("%q", r.Content)
	}
	if r := w.SearchFiles(context.Background(), SearchFilesRequest{Query: `^end\s+sub`}); r.Content != "src/solver.f90:2: end subroutine" {
		t.Errorf("%q", r.Content)
	}
}

func TestImagesAreReadAsDataURLs(t *testing.T) {
	w := workspace(t, map[string]string{"shot.png": "\x89PNG\r\n\x1a\nxx"})
	r := w.ReadFile(context.Background(), ReadFileRequest{Path: "shot.png"}, 1000)
	if !r.OK || len(r.Images) != 1 || !strings.HasPrefix(r.Images[0], "data:image/png;base64,") {
		t.Errorf("%+v", r)
	}
}

func TestPDFsAreReadAsText(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("no pdftotext")
	}
	pdf := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>endobj\n4 0 obj<</Length 44>>stream\nBT /F1 12 Tf 20 100 Td (Hello PDF) Tj ET\nendstream endobj\n5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
	w := workspace(t, map[string]string{"a.pdf": pdf})
	r := w.ReadFile(context.Background(), ReadFileRequest{Path: "a.pdf"}, 10000)
	if !r.OK || !strings.Contains(r.Content, "Hello PDF") {
		t.Errorf("%+v", r)
	}
}

func TestDecodeAcceptsTheAliasesModelsUse(t *testing.T) {
	r, _ := DecodeRunCommand(map[string]any{"command": "git commit -m fix"})
	if r.Cmd != "git" || !reflect.DeepEqual(r.Args, []string{"commit", "-m", "fix"}) {
		t.Errorf("%+v", r)
	}
	r, _ = DecodeRunCommand(map[string]any{"cmd": "cd build && make -j4"})
	if r.Cmd != "cd build && make -j4" || r.Args != nil {
		t.Errorf("%+v", r)
	}
	r, _ = DecodeRunCommand(map[string]any{"command": []any{"bash", "-lc", "make test"}})
	if r.Cmd != "make test" {
		t.Errorf("%+v", r)
	}
	r, _ = DecodeRunCommand(map[string]any{"cmd": "python3", "args": `-c "print(1 + 1)"`, "timeout_ms": 9e9})
	if !reflect.DeepEqual(r.Args, []string{"-c", "print(1 + 1)"}) || r.TimeoutMS != 600000 {
		t.Errorf("%+v", r)
	}
	rt, _ := DecodeReplaceText(map[string]any{"file": "a.py", "old": "    x\n", "new": "    y\n"})
	if rt.Hunks[0].Old != "    x\n" {
		t.Errorf("%+v", rt)
	}
	if _, err := DecodeReplaceText(map[string]any{"path": "a", "old_text": "  ", "new_text": "x"}); err == nil {
		t.Error("blank old_text accepted")
	}
	s, _ := DecodeSearchFiles(map[string]any{"pattern": "foo", "max_results": 500.0})
	if s.Query != "foo" || s.MaxResults != 50 {
		t.Errorf("%+v", s)
	}
	if Normalize("run_command") != RunCommand || Normalize("write_file") != CreateFile {
		t.Error("aliases")
	}
}

func TestTheSchemasUseTheCommonArgumentNames(t *testing.T) {
	r, _ := DecodeRunCommand(map[string]any{"command": "make -j4", "timeout": 30.0})
	if r.Cmd != "make" || r.TimeoutMS != 30000 {
		t.Errorf("%+v", r)
	}
	rf, _ := DecodeReadFile(map[string]any{"path": "a", "offset": 10.0, "limit": 5.0})
	if rf.Start != 10 || rf.End != 14 {
		t.Errorf("%+v", rf)
	}
	rf, _ = DecodeReadFile(map[string]any{"path": "a", "limit": 5.0})
	if rf.End != 5 {
		t.Errorf("%+v", rf)
	}
	var names []string
	for _, s := range Specs(true, true, false, false) {
		names = append(names, s.Name)
	}
	if !reflect.DeepEqual(names, []string{"read_file", "replace_text", "create_file", "bash"}) {
		t.Error(names)
	}
}

func TestParseTextReadsEveryCallAndForeignMarkup(t *testing.T) {
	known := Builtin
	calls := ParseText(`I will look. HACKL_TOOL {"name":"read","path":"a {b}.py"} and HACKL_TOOL {"name":"search_files","query":"x"}`, known)
	if len(calls) != 2 || calls[0].Name != ReadFile || calls[0].Args["path"] != "a {b}.py" || calls[1].Name != SearchFiles {
		t.Fatalf("%+v", calls)
	}
	cases := map[string]string{
		`<tool_call>{"name":"read_file","arguments":{"path":"a.py"}}</tool_call>`:                            "a.py",
		`<tool_call>{"name":"read_file","arguments":"{\"path\":\"b.py\"}"}</tool_call>`:                      "b.py",
		"<tool_call>\n<function=read_file>\n<parameter=path>\nc.py\n</parameter>\n</function>\n</tool_call>": "c.py",
		`<tool_name>read_file</tool_name><args>{"path":"d.py"}</args>`:                                       "d.py",
		`<tool_call><function=hackl_tool>{"name":"read_file","path":"e.py"}</function>`:                      "e.py",
	}
	for text, path := range cases {
		calls := ParseText(text, known)
		if len(calls) != 1 || calls[0].Args["path"] != path {
			t.Errorf("%s: %+v", text, calls)
		}
	}
	if calls := ParseText(`HACKL_TOOL {"name":"rm_rf","path":"/"}`, known); len(calls) != 0 {
		t.Error("unknown tool parsed")
	}
	if got := StripToolCalls(`Answer. HACKL_TOOL {"name":"read_file","path":"a"} <tool_call>x</tool_call>`); got != "Answer." {
		t.Errorf("%q", got)
	}
}

func commands(t *testing.T, ask Approver) (*Commands, string) {
	t.Helper()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, ".git"), 0o755)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	policy.ClearSessionApprovals()
	return &Commands{Root: root, Sandbox: sandbox.Config{Mode: sandbox.Off}, Host: sandbox.Local(), Ask: ask, Git: NewGitGate()}, root
}

func TestCommandsKeepTheEndOfLongOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	c, _ := commands(t, func(context.Context, ApprovalRequest) Approval { return Approval{Approved: true} })
	r := c.Run(context.Background(), RunCommandRequest{Cmd: "seq", Args: []string{"1", "20000"}})
	if !r.OK || !strings.Contains(r.Content, "characters cut") || !strings.HasSuffix(r.Content, "20000") || !strings.Contains(r.Content, "20000 lines of output") {
		t.Error(r.Content[:min(200, len(r.Content))])
	}
}

func TestApprovalsCoverThePrefixForTheSessionOrAlways(t *testing.T) {
	asked := 0
	c, _ := commands(t, func(ctx context.Context, r ApprovalRequest) Approval {
		asked++
		return Approval{Approved: true, Scope: policy.Session}
	})
	c.Run(context.Background(), RunCommandRequest{Cmd: "touch", Args: []string{"a"}})
	c.Run(context.Background(), RunCommandRequest{Cmd: "touch", Args: []string{"b"}})
	if asked != 1 {
		t.Errorf("asked %d times", asked)
	}
	if len(policy.LoadAllowedCommands()) != 0 {
		t.Error("session approval persisted")
	}
	c.Ask = func(context.Context, ApprovalRequest) Approval { return Approval{Approved: true, Scope: policy.Always} }
	c.Run(context.Background(), RunCommandRequest{Cmd: "mkdir", Args: []string{"d"}})
	if got := policy.LoadAllowedCommands(); !reflect.DeepEqual(got, []string{"mkdir"}) {
		t.Error(got)
	}
}

func TestDeniedCommandsNeverRun(t *testing.T) {
	c, root := commands(t, func(context.Context, ApprovalRequest) Approval { return Approval{} })
	r := c.Run(context.Background(), RunCommandRequest{Cmd: "touch", Args: []string{"x"}})
	if r.OK || r.Content != "Command denied by user." {
		t.Error(r)
	}
	if _, err := os.Stat(filepath.Join(root, "x")); err == nil {
		t.Error("ran")
	}
}

func TestChainsRunThroughTheShellAndOpaqueLinesAreRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	var asked []ApprovalRequest
	c, root := commands(t, func(ctx context.Context, r ApprovalRequest) Approval {
		asked = append(asked, r)
		return Approval{Approved: true}
	})
	os.Mkdir(filepath.Join(root, "sub"), 0o755)
	r := c.Run(context.Background(), RunCommandRequest{Cmd: "cd sub && pwd | wc -l"})
	if !r.OK || !regexp.MustCompile(`\n\s*1$`).MatchString(r.Content) || len(asked) != 0 {
		t.Error(r, asked)
	}
	if r := c.Run(context.Background(), RunCommandRequest{Cmd: "echo $(id)"}); r.OK || r.Content != chainRefusal {
		t.Error(r)
	}
	c.Run(context.Background(), RunCommandRequest{Cmd: "ls > /tmp/hackl-out.txt"})
	if len(asked) != 1 || !asked[0].Risky {
		t.Errorf("%+v", asked)
	}
}

func TestTheSandboxRunsAnOpaqueLineWithoutAsking(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	var asked []ApprovalRequest
	c, root := commands(t, func(ctx context.Context, r ApprovalRequest) Approval {
		asked = append(asked, r)
		return Approval{}
	})
	// env stands in for a sandbox wrapper such as bwrap, which CI may lack.
	c.Sandbox = sandbox.Config{Mode: sandbox.Wrapper, Wrapper: []string{"env"}}
	r := c.Run(context.Background(), RunCommandRequest{Cmd: "cat > t.txt <<'EOF'\nx=$y\nEOF\necho rc=$?"})
	got, _ := os.ReadFile(filepath.Join(root, "t.txt"))
	if !r.OK || !strings.Contains(r.Content, "rc=0") || string(got) != "x=$y\n" || len(asked) != 0 {
		t.Errorf("%v %q %+v", r, got, asked)
	}
}

func TestAQuotedCommandLineRunsAsItReads(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	c, root := commands(t, func(context.Context, ApprovalRequest) Approval { return Approval{Approved: true} })
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("x\nsubroutine pop_char\n"), 0o644)
	req, err := DecodeRunCommand(map[string]any{"cmd": `grep -n "subroutine pop_char" a.txt`})
	if err != nil {
		t.Fatal(err)
	}
	if r := c.Run(context.Background(), req); !r.OK || !strings.HasSuffix(r.Content, "2:subroutine pop_char") {
		t.Error(r.Content)
	}
}

func TestTimeoutKillsTheCommandTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	c, _ := commands(t, func(context.Context, ApprovalRequest) Approval { return Approval{Approved: true} })
	r := c.Run(context.Background(), RunCommandRequest{Cmd: "sleep", Args: []string{"30"}, TimeoutMS: 200})
	if r.OK || !strings.HasPrefix(r.Content, "Command timed out.") {
		t.Error(r)
	}
}

func TestSandboxDenialOffersOneUnsandboxedRun(t *testing.T) {
	if sandbox.Resolve(sandbox.Default, sandbox.Local()) == sandbox.Off {
		t.Skip("no native sandbox")
	}
	outside, _ := os.MkdirTemp(os.Getenv("HOME"), ".hackl-unsb-")
	defer os.RemoveAll(outside)
	var titles []string
	c, _ := commands(t, func(ctx context.Context, r ApprovalRequest) Approval {
		titles = append(titles, r.Title)
		return Approval{Approved: true}
	})
	c.Sandbox = sandbox.Default
	r := c.Run(context.Background(), RunCommandRequest{Cmd: "touch " + outside + "/x && true"})
	if !r.OK || titles[len(titles)-1] != "Run without the sandbox?" {
		t.Error(r, titles)
	}
	if !LooksLikeSandboxDenial("touch: cannot touch 'x': Read-only file system") || LooksLikeSandboxDenial("exit 127 (bwrap)\nfoo: permission denied") {
		t.Error("denial heuristic")
	}
}

func TestNonGitWorkspacesAskOnce(t *testing.T) {
	asked := 0
	g := NewGitGate()
	root := t.TempDir()
	ask := func(context.Context, ApprovalRequest) Approval { asked++; return Approval{Approved: true} }
	g.Check(context.Background(), root, ask)
	g.Check(context.Background(), root, ask)
	if asked != 1 {
		t.Error(asked)
	}
}

func TestCmdBuiltinsRefuseWhatCmdExpands(t *testing.T) {
	c := &Commands{Root: t.TempDir(), Sandbox: sandbox.Config{Mode: sandbox.Off}, Host: sandbox.Host{OS: "windows", Exists: func(string) bool { return false }}}
	r := c.spawn(context.Background(), []string{"type", `%USERPROFILE%\.ssh\id_rsa`}, false, c.Sandbox, 0)
	if r.OK || !strings.Contains(r.Content, "cmd.exe would expand") {
		t.Error(r)
	}
	if got := cmdLine([]string{"dir", "a b", "c"}); got != `dir "a b" c` {
		t.Error(got)
	}
}
