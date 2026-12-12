package cli

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/tools"
)

const (
	maxMentionChars = 4000
	maxDiffChars    = 12000
)

// Gathered is the editor-like context a CLI prompt carries.
type Gathered struct {
	Context string
	Targets []prompt.Target
	// Images named with @path, as data URLs.
	Images []string
}

var mention = regexp.MustCompile(`(?:^|\s)@([^\s:]+)(?::(\d+)(?:-(\d+))?)?`)

// Mention is an @path or @path:start-end in a prompt.
type Mention struct {
	Rel        string
	Start, End int
}

// Mentions extracts the files a prompt names.
func Mentions(p string) []Mention {
	var out []Mention
	for _, m := range mention.FindAllStringSubmatch(p, -1) {
		start, _ := strconv.Atoi(m[2])
		end, _ := strconv.Atoi(m[3])
		// "What is in @shot.png?" names shot.png.
		rel := strings.TrimRight(m[1], "?!.,;)'\"")
		out = append(out, Mention{Rel: rel, Start: start, End: end})
	}
	return out
}

var idCounter int

func newID(prefix string) string {
	idCounter++
	return fmt.Sprintf("%s-%s-%s", prefix, strconv.FormatInt(time.Now().UnixMilli(), 36), strconv.FormatInt(int64(idCounter), 36))
}

func git(cwd string, args ...string) (string, bool) {
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err == nil
}

// Gather collects git state, mentioned files and images, and diffs.
func Gather(cwd, p string, staged bool, commit string) Gathered {
	lines := []string{"workspace: " + cwd}
	branch, ok1 := git(cwd, "rev-parse", "--abbrev-ref", "HEAD")
	head, ok2 := git(cwd, "rev-parse", "--short", "HEAD")
	if ok1 && ok2 && branch != "" && head != "" {
		lines = append(lines, "git: "+branch+" @ "+head)
	} else {
		lines = append(lines, "git: not a repository")
	}
	var g Gathered
	for _, m := range Mentions(p) {
		// An image the user names may lie anywhere, such as ~/Downloads: they
		// chose to show it.
		if tools.ImageMimeType(m.Rel) != "" {
			file := config.ExpandHome(m.Rel)
			if !filepath.IsAbs(file) {
				file = filepath.Join(cwd, file)
			}
			if u, err := tools.ImageDataURL(file); err == nil && u != "" {
				g.Images = append(g.Images, u)
			}
			continue
		}
		if t, ok := fileTarget(cwd, m); ok {
			g.Targets = append(g.Targets, t)
		}
	}
	if staged {
		if t, ok := stagedTarget(cwd); ok {
			g.Targets = append(g.Targets, t)
		}
	}
	if commit != "" {
		if t, ok := commitTarget(cwd, commit); ok {
			g.Targets = append(g.Targets, t)
		}
	}
	g.Context = strings.Join(lines, "\n")
	return g
}

func fileURI(abs string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	return u.String()
}

func fileTarget(cwd string, m Mention) (prompt.Target, bool) {
	abs := filepath.Clean(filepath.Join(cwd, m.Rel))
	if filepath.IsAbs(m.Rel) {
		abs = filepath.Clean(m.Rel)
	}
	if !config.Within(cwd, abs) {
		return prompt.Target{}, false
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return prompt.Target{}, false
	}
	all := regexp.MustCompile(`\r?\n`).Split(string(data), -1)
	start := max(1, m.Start)
	end := m.End
	if end == 0 {
		end = len(all)
		if m.Start > 0 {
			end = m.Start
		}
	}
	text := strings.Join(all[min(start-1, len(all)):min(end, len(all))], "\n")
	truncated := len(text) > maxMentionChars
	if truncated {
		text = text[:maxMentionChars]
	}
	rel, _ := filepath.Rel(cwd, abs)
	return prompt.Target{ID: newID("src"), Kind: "source-range", URI: fileURI(abs), LanguageID: languageFor(abs),
		RelativePath: rel, StartLine: start, EndLine: end, Text: text, Truncated: truncated}, true
}

func splitFiles(s string) []string {
	var out []string
	for _, f := range strings.Split(s, "\n") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func cutDiff(d string) (string, bool) {
	if len(d) <= maxDiffChars {
		return d, false
	}
	return d[:maxDiffChars], true
}

func stagedTarget(cwd string) (prompt.Target, bool) {
	names, _ := git(cwd, "diff", "--cached", "--name-only")
	raw, _ := git(cwd, "diff", "--cached")
	files := splitFiles(names)
	if len(files) == 0 && raw == "" {
		return prompt.Target{}, false
	}
	d, cut := cutDiff(raw)
	return prompt.Target{ID: newID("staged"), Kind: "staged-changes", WorkspaceRoot: cwd, Files: files, Diff: d, DiffTruncated: cut}, true
}

func commitTarget(cwd, sha string) (prompt.Target, bool) {
	subject, ok := git(cwd, "show", "-s", "--format=%s", sha)
	if !ok {
		return prompt.Target{}, false
	}
	names, _ := git(cwd, "show", "--name-only", "--format=", sha)
	raw, _ := git(cwd, "show", "--format=", sha)
	d, cut := cutDiff(raw)
	return prompt.Target{ID: newID("commit"), Kind: "commit", WorkspaceRoot: cwd, SHA: sha, Subject: subject, Files: splitFiles(names), Diff: d, DiffTruncated: cut}, true
}

var languages = map[string]string{
	".ts": "typescript", ".tsx": "typescriptreact", ".js": "javascript", ".jsx": "javascriptreact",
	".py": "python", ".go": "go", ".rs": "rust", ".c": "c", ".h": "c", ".cpp": "cpp", ".hpp": "cpp",
	".f90": "fortran", ".f": "fortran", ".java": "java", ".rb": "ruby", ".sh": "shellscript",
	".md": "markdown", ".json": "json", ".toml": "toml", ".yaml": "yaml", ".yml": "yaml",
}

func languageFor(file string) string {
	if l, ok := languages[strings.ToLower(filepath.Ext(file))]; ok {
		return l
	}
	return "plaintext"
}
