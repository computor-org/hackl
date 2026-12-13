package prompt

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/sandbox"
)

func TestTargetsAndAnnotationInstructionsGoIntoTheUserMessage(t *testing.T) {
	msgs := Messages(Input{Prompt: "explain", Context: "ctx", Mode: Ask, Targets: []Target{
		{ID: "src-1", Kind: "source-range", RelativePath: "a.ts", StartLine: 1, EndLine: 5, LanguageID: "typescript", URI: "file:///r/a.ts", Text: "x"},
		{ID: "staged-1", Kind: "staged-changes", WorkspaceRoot: "/r", Files: []string{"a.ts", "b.ts"}, Diff: "diff"},
	}, CreateAnnotations: true})
	body := msgs[len(msgs)-1].Content
	for _, want := range []string{"basket:", "id=src-1 src a.ts:1-5", "staged-diff files=2", "truncated=no", "workspace=/r", "a.ts uri=file:///r/a.ts",
		"annotations requested", "exactly one fenced block tagged ```hackl-annotations containing JSON only", "emit []"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if !strings.Contains(msgs[0].Content, "Local code helper") {
		t.Error(msgs[0].Content)
	}
}

func TestNativeAndTextPromptsDiffer(t *testing.T) {
	if strings.Contains(SystemPrompt(Agent, true), "HACKL_TOOL") || !strings.Contains(SystemPrompt(Agent, false), "HACKL_TOOL") {
		t.Error("tool protocol mix-up")
	}
	for _, m := range []Mode{Agent, Yolo} {
		if !strings.Contains(SystemPrompt(m, true), "the cheapest check that every case the task names works") {
			t.Errorf("%s lacks the verification rule", m)
		}
	}
}

func TestHistoryKeepsToolCallsOnlyForRecentTurns(t *testing.T) {
	var h []chat.Message
	for i := 0; i < 5; i++ {
		h = append(h,
			chat.Message{Role: chat.User, Content: "q"},
			chat.Message{Role: chat.Assistant, ToolCalls: []chat.ToolCall{{ID: "c", Name: "read_file"}}},
			chat.Message{Role: chat.Tool, ToolCallID: "c", Content: "r"},
			chat.Message{Role: chat.Assistant, Content: "a"})
	}
	got := TrimHistory(h)
	// Four turns kept: two whole, two as prompt and answer.
	if len(got) != 2+2+4+4 {
		t.Fatalf("%d messages", len(got))
	}
	if got[1].Role != chat.Assistant || len(got[1].ToolCalls) != 0 || got[len(got)-2].Role != chat.Tool {
		t.Errorf("%+v", got)
	}
	shown := DisplayHistory(h)
	if len(shown) != 10 {
		t.Errorf("%d shown", len(shown))
	}
}

func TestInstructionsFromUserAndRepositoryNearestLast(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	os.WriteFile(filepath.Join(home, ".codex", "AGENTS.md"), []byte("user rule"), 0o644)
	repo := t.TempDir()
	os.Mkdir(filepath.Join(repo, ".git"), 0o755)
	os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("repo rule"), 0o644)
	sub := filepath.Join(repo, "pkg")
	os.Mkdir(sub, 0o755)
	os.WriteFile(filepath.Join(sub, "CLAUDE.md"), []byte("pkg rule"), 0o644)
	files := ReadInstructions(sub, home)
	var texts []string
	for _, f := range files {
		texts = append(texts, f.Text)
	}
	if strings.Join(texts, ",") != "user rule,repo rule,pkg rule" || !strings.Contains(filepath.ToSlash(files[0].Label), "~/.codex/AGENTS.md") {
		t.Errorf("%+v", files)
	}
}

func TestSkillsAreDiscoveredAndReadInsideTheirFolder(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := t.TempDir()
	dir := filepath.Join(root, ".agents", "skills", "fortran")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: fortran\ndescription: >\n  Build and test\n  Fortran code.\n---\nUse fpm."), 0o644)
	os.WriteFile(filepath.Join(dir, "notes.md"), []byte("more"), 0o644)
	os.WriteFile(filepath.Join(root, "secret.txt"), []byte("no"), 0o644)
	skills := DiscoverSkills(SkillDirs(root, t.TempDir()))
	if len(skills) != 1 || skills[0].Description != "Build and test Fortran code." {
		t.Fatalf("%+v", skills)
	}
	if text, err := ReadSkill(skills, "fortran", ""); err != nil || !strings.HasSuffix(text, "Use fpm.") {
		t.Error(text, err)
	}
	if text, err := ReadSkill(skills, "fortran", "notes.md"); err != nil || text != "more" {
		t.Error(text, err)
	}
	if _, err := ReadSkill(skills, "fortran", "../../../../secret.txt"); err == nil {
		t.Error("read outside the skill tree")
	}
	if c := SkillCatalog(skills, false); !regexp.MustCompile(`read_skill.*\n.*\n- fortran: Build and test Fortran code.`).MatchString(c) {
		t.Error(c)
	}
}

// Instruction files go to the system message, once and before the language
// rule; the question stands alone in the user message.
func TestInstructionsLeadTheSystemMessageAndTheLanguageRuleEndsIt(t *testing.T) {
	msgs := Messages(Input{Prompt: "Which colors?", Context: "workspace root: /w", Mode: Ask, Native: true, Instructions: "your instructions: Deutsche Texte richten sich an Leser."})
	system, user := msgs[0].Content, msgs[len(msgs)-1].Content
	if !strings.Contains(system, "Deutsche Texte") || !strings.HasSuffix(system, language) {
		t.Errorf("system: %q", system)
	}
	if strings.Contains(user, "Deutsche Texte") || !strings.HasSuffix(user, "Which colors?") {
		t.Errorf("user: %q", user)
	}
}

func TestTheEnvironmentSaysWhichCommandsAsk(t *testing.T) {
	sandboxed := Environment(Agent, "/w", sandbox.Config{Mode: sandbox.Wrapper, Wrapper: []string{"env"}}, time.Now())
	open := Environment(Agent, "/w", sandbox.Config{Mode: sandbox.Off}, time.Now())
	if !strings.Contains(sandboxed, "commands run without asking") || !strings.Contains(open, "others wait for the user's approval") {
		t.Error(sandboxed, open)
	}
	if strings.Contains(Environment(Yolo, "/w", sandbox.Config{Mode: sandbox.Off}, time.Now()), "approval") {
		t.Error("Yolo has no approvals")
	}
}
