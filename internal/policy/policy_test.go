package policy

import (
	"reflect"
	"runtime"
	"testing"
)

func opts() Options {
	root := "/repo"
	if runtime.GOOS == "windows" {
		root = `C:\repo`
	}
	return Options{WorkspaceRoot: root, PackageScripts: set("test", "compile")}
}

func decide(o Options, cmd string, args ...string) Result { return Classify(cmd, args, o) }

func TestReadOnlyGitAndDeclaredNpmScriptsRunWithoutAsking(t *testing.T) {
	for _, argv := range [][]string{{"git", "status"}, {"npm", "test"}, {"npm", "run", "compile"}} {
		if r := decide(opts(), argv[0], argv[1:]...); r.Decision != Allow {
			t.Errorf("%v: %v", argv, r)
		}
	}
	if r := decide(opts(), "node", "scripts/check.js"); r.Decision != Ask {
		t.Errorf("unknown command: %v", r)
	}
}

func TestRiskyCommandsAskWithWarningAndShellSyntaxIsDenied(t *testing.T) {
	for _, argv := range [][]string{{"sudo", "npm", "test"}, {"rm", "-rf", "build"}, {"npm", "install"}, {"git", "clean", "-fd"}, {"git", "reset", "--hard"}, {"curl", "https://x"}, {"git", "-C", "sub", "reset", "--hard"}} {
		if r := decide(opts(), argv[0], argv[1:]...); r.Decision != Ask || !r.Risky {
			t.Errorf("%v: %v", argv, r)
		}
	}
	if r := decide(opts(), "npm", "test", "&&", "rm", "-rf", "/"); r.Decision != Deny {
		t.Errorf("shell syntax: %v", r)
	}
}

func TestPathsOutsideTheWorkspaceAskWithWarning(t *testing.T) {
	outside := "/tmp"
	if runtime.GOOS == "windows" {
		outside = `C:\Windows`
	}
	for _, arg := range []string{outside, "../outside.js", "~/.ssh/id_rsa"} {
		if r := decide(opts(), "node", arg); r.Decision != Ask || !r.Risky {
			t.Errorf("%s: %v", arg, r)
		}
	}
}

func TestReadOnlyCommandsRunAndTheSandboxRunsAllButGit(t *testing.T) {
	sandboxed := opts()
	sandboxed.Sandboxed = true
	cases := []struct {
		o    Options
		argv []string
		want Decision
	}{
		{opts(), []string{"ls", "-la"}, Allow},
		{opts(), []string{"rg", "TODO", "src"}, Allow},
		{opts(), []string{"rg", "--pre", "evil", "x"}, Ask},
		{opts(), []string{"find", "src", "-name", "*.ts"}, Allow},
		{opts(), []string{"find", "src", "-delete"}, Ask},
		{opts(), []string{"git", "blame", "src/a.ts"}, Allow},
		{opts(), []string{"git", "branch", "-D", "x"}, Ask},
		{opts(), []string{"make", "-j4"}, Ask},
		{sandboxed, []string{"make", "-j4"}, Allow},
		{sandboxed, []string{"cargo", "test"}, Allow},
		{sandboxed, []string{"python", "-m", "pytest"}, Allow},
		{sandboxed, []string{"python", "script.py"}, Allow},
		{sandboxed, []string{"rm", "-rf", "build"}, Allow},
		{sandboxed, []string{"git", "branch", "-D", "x"}, Ask},
		{sandboxed, []string{"git", "reset", "--hard"}, Ask},
	}
	for _, c := range cases {
		if r := decide(c.o, c.argv[0], c.argv[1:]...); r.Decision != c.want {
			t.Errorf("%v: got %v want %v", c.argv, r.Decision, c.want)
		}
	}
}

func TestAllowedPrefixesCoverSubcommandsAndRiskyCommands(t *testing.T) {
	if p := Prefix("git", []string{"-C", "x", "push", "origin"}); p != "git push" {
		t.Errorf("prefix %q", p)
	}
	if p := Prefix("python3", []string{"a.py"}); p != "python3" {
		t.Errorf("prefix %q", p)
	}
	o := opts()
	o.AllowedPrefixes = set("git push", "rm")
	for argv, want := range map[string]Decision{"git push origin main": Allow, "git pull": Ask, "rm -rf build": Allow} {
		words := splitWords(argv)
		if r := decide(o, words[0], words[1:]...); r.Decision != want {
			t.Errorf("%s: %v", argv, r)
		}
	}
	if r := decide(o, "npm", "test", "&&", "ls"); r.Decision != Deny {
		t.Errorf("chain in args: %v", r)
	}
}

func splitWords(s string) []string { return ParseChain(s, false).Commands[0] }

func TestCommandLineQuotesLikeAPosixShell(t *testing.T) {
	if got := CommandLine("python3", []string{"-c", "print(1 + 1)"}, false); got != "python3 -c 'print(1 + 1)'" {
		t.Error(got)
	}
	if got := CommandLine("echo", []string{"it's", "a.txt", ""}, false); got != `echo 'it'\''s' a.txt ''` {
		t.Error(got)
	}
}

func TestPlainChainsSplitIntoCommandsAndRedirects(t *testing.T) {
	cases := map[string]ShellChain{
		"cd build && make -j4":                            {Commands: [][]string{{"cd", "build"}, {"make", "-j4"}}, Redirects: []string{}},
		`grep -n 'a b' src/x.f90 | head -20; echo "done"`: {Commands: [][]string{{"grep", "-n", "a b", "src/x.f90"}, {"head", "-20"}, {"echo", "done"}}, Redirects: []string{}},
		"make 2>&1 | tail -5 > log.txt":                   {Commands: [][]string{{"make"}, {"tail", "-5"}}, Redirects: []string{"log.txt"}},
		"gfortran a.f90 -o a || true":                     {Commands: [][]string{{"gfortran", "a.f90", "-o", "a"}, {"true"}}, Redirects: []string{}},
	}
	for line, want := range cases {
		if got := ParseChain(line, false); got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("%s: %+v", line, got)
		}
	}
}

func TestOpaqueLinesAreNotPlainChains(t *testing.T) {
	for _, line := range []string{"ls $(pwd)", "echo `id`", "diff <(ls) x", "make &", "cat <<EOF", "echo $HOME", `echo "$HOME"`, "ls &&", "| ls", "echo 'open", "a\nb"} {
		if got := ParseChain(line, false); got != nil {
			t.Errorf("%q parsed as %+v", line, got)
		}
	}
}

func TestOperatorWordsMarkAShellLine(t *testing.T) {
	cases := map[bool][][]string{
		true:  {{"cd", "build", "&&", "make"}, {"echo $HOME"}},
		false: {{"make", "-j4"}, {"grep", "-n", "end$", "a|b", "src"}},
	}
	for want, lines := range cases {
		for _, words := range lines {
			if LooksLikeShellLine(words) != want {
				t.Errorf("%v: want %v", words, want)
			}
		}
	}
}

func TestChainTakesTheStrictestCommandAndCdStaysInside(t *testing.T) {
	o := opts()
	if r := ClassifyChain(ParseShellChain("cd src && ls"), o); r.Decision != Allow {
		t.Errorf("cd inside: %v", r)
	}
	outside := "/etc"
	if runtime.GOOS == "windows" {
		outside = `C:\Windows`
	}
	if r := ClassifyChain(ParseShellChain("cd "+outside+" && ls"), o); !r.Risky {
		t.Errorf("cd outside: %v", r)
	}
	if r := ClassifyChain(ParseShellChain("cd && ls"), o); !r.Risky {
		t.Errorf("cd home: %v", r)
	}
	if r := ClassifyChain(ParseShellChain("ls > "+outside+"/x"), o); !r.Risky || r.Prefix != "ls" {
		t.Errorf("redirect outside: %+v", r)
	}
	if r := ClassifyChain(ParseShellChain("ls && git push"), o); r.Decision != Ask || r.Prefix != "git push" {
		t.Errorf("strictest: %+v", r)
	}
}

func TestApprovalsPersistInTheGlobalConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := PersistAllowedCommand("git push"); err != nil {
		t.Fatal(err)
	}
	AllowForSession("make")
	defer ClearSessionApprovals()
	got := AllowedPrefixes()
	if !got["git push"] || !got["make"] || len(got) != 2 {
		t.Errorf("%v", got)
	}
}

func TestCmdExeChainsRefuseWhatCmdReadsDifferently(t *testing.T) {
	if got := ParseChain(`cd C:\Windows && dir`, true); got == nil || got.Commands[0][1] != `C:\Windows` {
		t.Errorf("%+v", got)
	}
	for _, line := range []string{"echo 'a & del x'", "echo %PATH%", "echo a ^& del x", "a ; b", "echo !X!"} {
		if got := ParseChain(line, true); got != nil {
			t.Errorf("%q parsed as %+v", line, got)
		}
	}
	if got := ParseChain(`echo "a b" | findstr a`, true); got == nil || got.Commands[0][1] != "a b" {
		t.Errorf("%+v", got)
	}
}

func TestQuotedOperatorsInAChainAreLiteral(t *testing.T) {
	r := ClassifyChain(ParseChain(`git log --oneline | grep -i "extrap\|PR #41" | head -10`, false), opts())
	if r.Decision != Allow {
		t.Errorf("%+v", r)
	}
}
