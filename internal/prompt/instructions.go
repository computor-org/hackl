// Package prompt builds what the model reads before the user's request: the
// system prompt for a mode, instruction files, skills, the environment and
// the editor context.
package prompt

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/computor-org/hackl/internal/config"
)

// Instruction files the model follows: the user's own, valid in every
// project, then the project's from the repository root down to the workspace
// folder, nearer ones last so they win. Codex and Claude Code read the same
// files.

// InstructionFile is one file's text with a label for the model.
type InstructionFile struct {
	Label string
	Text  string
}

var projectFiles = []string{"AGENTS.md", "CLAUDE.md"}

const (
	userInstructionChars  = 16_000
	totalInstructionChars = 32_000
)

// UserInstructionCandidates lists the user's files; the first that exists
// counts. ~/.codex and ~/.claude hold the file other agents read, so one file
// serves all of them.
func UserInstructionCandidates(home string) []string {
	return []string{
		filepath.Join(config.Dir(), "AGENTS.md"),
		filepath.Join(home, ".codex", "AGENTS.md"),
		filepath.Join(home, ".claude", "CLAUDE.md"),
	}
}

// ReadInstructions collects the instruction files for a workspace.
func ReadInstructions(root, home string) []InstructionFile {
	var files []InstructionFile
	for _, f := range UserInstructionCandidates(home) {
		if isFile(f) {
			files = append(files, InstructionFile{Label: "your instructions (" + tilde(f, home) + ")", Text: cut(read(f), userInstructionChars, f)})
			break
		}
	}
	if root != "" {
		for _, dir := range projectDirs(root) {
			for _, name := range projectFiles {
				f := filepath.Join(dir, name)
				if !isFile(f) {
					continue
				}
				label, err := filepath.Rel(root, f)
				if err != nil || strings.HasPrefix(label, "..") {
					label = f
				}
				files = append(files, InstructionFile{Label: "project instructions (" + filepath.ToSlash(label) + ")", Text: read(f)})
				break
			}
		}
	}
	return withinBudget(files)
}

// projectDirs runs from the enclosing Git repository's root down to the
// workspace folder, or is just the folder outside a repository.
func projectDirs(root string) []string {
	abs, _ := filepath.Abs(root)
	var dirs []string
	for dir := abs; ; dir = filepath.Dir(dir) {
		dirs = append([]string{dir}, dirs...)
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dirs
		}
		if filepath.Dir(dir) == dir {
			return []string{abs}
		}
	}
}

// withinBudget keeps the files nearest the workspace whole and cuts earlier ones.
func withinBudget(files []InstructionFile) []InstructionFile {
	left := totalInstructionChars
	var kept []InstructionFile
	for i := len(files) - 1; i >= 0 && left > 0; i-- {
		f := files[i]
		f.Text = cut(f.Text, left, f.Label)
		left -= len(f.Text)
		kept = append([]InstructionFile{f}, kept...)
	}
	return kept
}

func cut(text string, max int, name string) string {
	t := strings.TrimSpace(text)
	if len(t) > max {
		return t[:max] + "\n[... " + name + " cut at " + itoa(max) + " characters]"
	}
	return t
}

func read(f string) string {
	b, _ := os.ReadFile(f)
	return string(b)
}

func isFile(f string) bool {
	st, err := os.Stat(f)
	return err == nil && st.Mode().IsRegular()
}

func tilde(f, home string) string {
	if home != "" && strings.HasPrefix(f, home+string(filepath.Separator)) {
		return "~" + f[len(home):]
	}
	return f
}
