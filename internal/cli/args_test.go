package cli

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/computor-org/hackl/internal/agent"
)

func TestParseFlagsPromptAndSubcommands(t *testing.T) {
	a, err := Parse([]string{"--mode=edit", "--model", "q", "--mcp", "a", "--mcp=b", "-y", "fix", "the", "bug"})
	if err != nil || a.Mode != "edit" || a.Model != "q" || !reflect.DeepEqual(a.MCPFilter, []string{"a", "b"}) || !a.Yes || a.Prompt != "fix the bug" {
		t.Fatalf("%+v %v", a, err)
	}
	if a, _ := Parse([]string{"--resume", "2026-12-11-a1b2c3"}); a.Resume != "2026-12-11-a1b2c3" {
		t.Error(a.Resume)
	}
	if a, _ := Parse([]string{"--resume", "what", "next"}); a.Resume != "-" || a.Prompt != "what next" {
		t.Error(a)
	}
	if a, _ := Parse([]string{"serve", "qwen", "--port", "9000", "--open"}); a.Command != "serve" || a.EngineArg != "qwen" || a.Port != 9000 || !a.Open {
		t.Error(a)
	}
	if a, _ := Parse([]string{"models", "install", "x"}); a.ModelsInstall != "x" {
		t.Error(a)
	}
	if a, _ := Parse([]string{"acp"}); a.Command != "acp" {
		t.Error(a)
	}
}

func TestParseRejectsBadInput(t *testing.T) {
	for argv, want := range map[string]string{
		"--mode nope":        "invalid --mode",
		"--port 99999 serve": "--port requires",
		"--bogus":            "unknown option",
		"--model":            "--model requires a value",
		"--open hi":          "require `hackl serve`",
		"models drop x":      "usage: hackl models",
	} {
		if _, err := Parse(strings.Fields(argv)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", argv, err)
		}
	}
}

func TestMentionsDropTrailingPunctuation(t *testing.T) {
	got := Mentions("What is in @shot.png? And @src/a.go:3-9, please.")
	if len(got) != 2 || got[0].Rel != "shot.png" || got[1].Rel != "src/a.go" || got[1].Start != 3 || got[1].End != 9 {
		t.Errorf("%+v", got)
	}
}

// `hackl doctor` reports; before, the word became an agent prompt.
func TestDoctorIsACommand(t *testing.T) {
	if a, err := Parse([]string{"doctor"}); err != nil || a.Command != "doctor" || a.Prompt != "" {
		t.Fatalf("%+v %v", a, err)
	}
}

// A review answer streams into the terminal without its annotation block,
// whose entries follow as file:line lines.
func TestReviewAnnotationsPrintAsFileLines(t *testing.T) {
	var out strings.Builder
	r := &Renderer{Out: &out, Err: io.Discard}
	cwd, _ := os.Getwd()
	uri := "file://" + filepath.ToSlash(cwd) + "/geo.py"
	if !strings.HasPrefix(filepath.ToSlash(cwd), "/") {
		uri = "file:///" + filepath.ToSlash(cwd) + "/geo.py"
	}
	for _, piece := range []string{"The volume uses r**2.\n\n``", "`hackl-annota", "tions\n[{\"uri\":\"" + uri + "\",\"startLine\":7,\"endLine\":7,\"severity\":\"blocking\",\"message\":\"Use r**3.\"}]\n```\n"} {
		r.Handle(agent.Event{Type: agent.EvDelta, Channel: "answer", Text: piece})
	}
	r.Handle(agent.Event{Type: agent.EvDone})
	if got := out.String(); got != "The volume uses r**2.\n\ngeo.py:7 blocking: Use r**3.\n" {
		t.Fatalf("%q", got)
	}
}

func TestFilePathReadsWindowsAndUnixURIs(t *testing.T) {
	if p := filePath("file:///home/u/geo.py"); p != filepath.FromSlash("/home/u/geo.py") {
		t.Error(p)
	}
	if p := filePath("file:///D:/a/geo.py"); p != filepath.FromSlash("D:/a/geo.py") {
		t.Error(p)
	}
}
