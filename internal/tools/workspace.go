package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/edit"
)

// Workspace runs the file tools inside one folder. Every path resolves inside
// it, symlinks included.
type Workspace struct {
	Root string
	// Scratch folders take files besides Root: the temp folders, which the
	// sandbox lets commands write too, so scratch tests stay out of the project.
	Scratch []string
	// FS, when set, reads and writes text through the editor, so the agent
	// sees unsaved changes and the editor reports errors after an edit.
	FS FileSystem

	mu sync.Mutex
	// written holds the files create_file wrote in this session. The model
	// knows their whole text, so it may rewrite them at any length.
	written map[string]bool
}

// FileSystem is an editor's view of text files (ACP's fs/* methods).
type FileSystem interface {
	Read(ctx context.Context, path string) (string, error)
	// Write returns what the editor reports after the change, such as new
	// errors from its language server, or "".
	Write(ctx context.Context, path, content string) (string, error)
}

const (
	maxToolFileBytes  = 1_000_000
	binarySampleBytes = 8192
	maxListingEntries = 200
	maxSearchFiles    = 20000
	outsideWorkspace  = "Path is outside the workspace and the temp folder, or cannot be resolved."
)

// Trees search_files never walks; a directory listing hides the same set.
var ignoredDirs = []string{".git", "node_modules", "dist", "out", "build"}

// NewWorkspace resolves root to its real path.
func NewWorkspace(root string) *Workspace {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return &Workspace{Root: abs, Scratch: tempFolders()}
}

func (w *Workspace) wrote(path string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.written[path]
}

func (w *Workspace) markWritten(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.written == nil {
		w.written = map[string]bool{}
	}
	w.written[path] = true
}

// resolve returns the real path and whether it exists; ok is false when the
// path leaves the workspace.
func (w *Workspace) resolve(p string) (path string, exists, ok bool) {
	candidate := p
	if !filepath.IsAbs(p) {
		candidate = filepath.Join(w.Root, p)
	}
	candidate = filepath.Clean(candidate)
	if !w.within(candidate) {
		return "", false, false
	}
	if real, err := filepath.EvalSymlinks(candidate); err == nil {
		return real, true, w.within(real)
	}
	if _, err := os.Lstat(candidate); err == nil {
		// Present but unresolvable, such as a dangling symlink.
		return "", false, false
	}
	// A new file has no real path of its own. Anchoring on its nearest
	// existing ancestor keeps the workspace check, a symlinked ancestor included.
	anchor := filepath.Dir(candidate)
	for {
		if _, err := os.Stat(anchor); err == nil {
			break
		}
		parent := filepath.Dir(anchor)
		if parent == anchor {
			break
		}
		anchor = parent
	}
	realAnchor, err := filepath.EvalSymlinks(anchor)
	if err != nil || !w.within(realAnchor) {
		return "", false, false
	}
	rel, _ := filepath.Rel(anchor, candidate)
	return filepath.Join(realAnchor, rel), false, true
}

func tempFolders() []string {
	dirs := []string{os.TempDir()}
	if runtime.GOOS != "windows" {
		dirs = append(dirs, "/tmp")
	}
	for _, d := range dirs {
		if real, err := filepath.EvalSymlinks(d); err == nil && real != d {
			dirs = append(dirs, real)
		}
	}
	return dirs
}

func (w *Workspace) within(path string) bool {
	for _, r := range append([]string{w.Root}, w.Scratch...) {
		if config.Within(r, path) {
			return true
		}
	}
	return false
}

// ReadFile reads a line window of a text file, lists a folder, attaches an
// image or extracts a PDF's text.
func (w *Workspace) ReadFile(ctx context.Context, r ReadFileRequest, maxChars int) Result {
	path, exists, ok := w.resolve(r.Path)
	if !ok {
		return Fail(outsideWorkspace)
	}
	if !exists {
		return Fail("File does not exist: %s", r.Path)
	}
	st, err := os.Stat(path)
	if err != nil {
		return Fail("%s", err)
	}
	if st.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return Fail("%s", err)
		}
		return Result{OK: true, Content: DirectoryListing(entries, maxChars)}
	}
	if res, isMedia := readMedia(ctx, path, r.Path, r.Start, r.End, maxChars); isMedia {
		return res
	}
	text, res := w.text(ctx, path)
	if !res.OK {
		return res
	}
	lines := regexp.MustCompile(`\r?\n`).Split(text, -1)
	start := max(1, r.Start)
	// Without an end the window runs as far as the character budget allows:
	// small windows made models read one large file a dozen times.
	end := r.End
	if end == 0 {
		end = len(lines)
	}
	end = min(len(lines), max(start, end))
	return Result{OK: true, Content: LineRange(lines, start, end, maxChars)}
}

// DirectoryListing gives read-only modes the inventory they need to name a
// real file instead of guessing one. Folders end with /.
func DirectoryListing(entries []fs.DirEntry, maxChars int) string {
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || slices.Contains(ignoredDirs, e.Name()) {
			continue
		}
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	slices.Sort(names)
	if len(names) > maxListingEntries {
		names = names[:maxListingEntries]
	}
	var lines []string
	chars := 0
	for _, n := range names {
		chars += len(n) + 1
		if chars > maxChars {
			break
		}
		lines = append(lines, n)
	}
	if len(lines) == 0 {
		return "No entries."
	}
	if hidden := len(names) - len(lines); hidden > 0 {
		lines = append(lines, fmt.Sprintf("[%d more not listed]", hidden))
	}
	return strings.Join(lines, "\n")
}

// readText reads a regular, small, non-binary file.
func readText(path string) (string, Result) {
	st, err := os.Stat(path)
	if err != nil {
		return "", Fail("%s", err)
	}
	if !st.Mode().IsRegular() {
		return "", Fail("Path is not a regular file.")
	}
	if st.Size() > maxToolFileBytes {
		return "", Fail("File is too large for Hackl tools (%d bytes, max %d).", st.Size(), maxToolFileBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", Fail("%s", err)
	}
	if looksBinary(data[:min(len(data), binarySampleBytes)]) {
		return "", Fail("Binary files are not available to Hackl tools.")
	}
	return string(data), Result{OK: true}
}

func looksBinary(sample []byte) bool {
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	if utf8.Valid(sample) {
		return false
	}
	// A multi-byte character cut at the sample's end is not binary.
	for k := 1; k <= 3 && k < len(sample); k++ {
		if utf8.Valid(sample[:len(sample)-k]) && !utf8.FullRune(sample[len(sample)-k:]) {
			return false
		}
	}
	return true
}

// text reads a file through the editor when one is attached.
func (w *Workspace) text(ctx context.Context, path string) (string, Result) {
	text, res := readText(path)
	if !res.OK || w.FS == nil {
		return text, res
	}
	if t, err := w.FS.Read(ctx, path); err == nil {
		return t, Result{OK: true}
	}
	return text, res
}

// write stores content and returns the editor's report.
func (w *Workspace) write(ctx context.Context, path, content string) (string, error) {
	if w.FS != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		return w.FS.Write(ctx, path, content)
	}
	return "", writeKeepingMode(path, content)
}

// ReplaceText applies hunks all or nothing.
func (w *Workspace) ReplaceText(ctx context.Context, r ReplaceTextRequest) Result {
	path, exists, ok := w.resolve(r.Path)
	if !ok {
		return Fail(outsideWorkspace)
	}
	if !exists {
		return Fail("File does not exist: %s", r.Path)
	}
	text, res := w.text(ctx, path)
	if !res.OK {
		return res
	}
	updated, kinds, err := edit.Apply(text, r.Hunks)
	if err != nil {
		return Fail("%s", err)
	}
	report, err := w.write(ctx, path, updated)
	if err != nil {
		return Fail("%s", err)
	}
	return Result{OK: true, Content: edit.Summary(r.Path, kinds) + report}
}

func writeKeepingMode(path, content string) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	return os.WriteFile(path, []byte(content), mode)
}

// CreateFile writes a new file, parents included, or rewrites a small one
// or one it wrote itself. A refusal costs the model a second copy of the
// content, so an existing file needs no extra flag.
func (w *Workspace) CreateFile(ctx context.Context, r CreateFileRequest) Result {
	path, exists, ok := w.resolve(r.Path)
	if !ok {
		return Fail(outsideWorkspace)
	}
	if len(r.Content) > maxToolFileBytes {
		return Fail("File is too large for Hackl tools (%d bytes, max %d).", len(r.Content), maxToolFileBytes)
	}
	if exists {
		old, res := w.text(ctx, path)
		if !res.OK {
			return res
		}
		if refusal := edit.OverwriteRefusal(r.Path, old, r.Content, w.wrote(path)); refusal != "" {
			return Fail("%s", refusal)
		}
		report, err := w.write(ctx, path, r.Content)
		if err != nil {
			return Fail("%s", err)
		}
		w.markWritten(path)
		return Result{OK: true, Content: fmt.Sprintf("Rewrote %s.", r.Path) + report}
	}
	if w.FS != nil {
		report, err := w.write(ctx, path, r.Content)
		if err != nil {
			return Fail("%s", err)
		}
		w.markWritten(path)
		return Result{OK: true, Content: fmt.Sprintf("Created %s.", r.Path) + report}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Fail("%s", err)
	}
	// O_EXCL so a file that appeared after the check is never overwritten.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			// It appeared after the check: take the path for an existing file.
			return w.CreateFile(ctx, r)
		}
		return Fail("%s", err)
	}
	_, err = io.WriteString(f, r.Content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Fail("%s", err)
	}
	w.markWritten(path)
	return Result{OK: true, Content: fmt.Sprintf("Created %s.", r.Path)}
}

var errEnough = errors.New("enough")

// SearchFiles matches file names and lines. A query that looks like a regular
// expression is one; otherwise it matches case-insensitively as text. An
// empty query with a glob lists files.
func (w *Workspace) SearchFiles(ctx context.Context, r SearchFilesRequest) Result {
	limit := r.MaxResults
	if limit == 0 {
		limit = 20
	}
	match := searchMatcher(r.Query)
	glob := globMatcher(r.Glob)
	listOnly := strings.TrimSpace(r.Query) == ""
	var results []string
	seen := 0
	err := filepath.WalkDir(w.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if path != w.Root && slices.Contains(ignoredDirs, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(w.Root, path)
		rel = filepath.ToSlash(rel)
		if !glob(rel) {
			return nil
		}
		if seen++; seen > maxSearchFiles {
			return errEnough
		}
		if match(rel) {
			results = append(results, rel+": file name match")
			if len(results) >= limit {
				return errEnough
			}
		}
		if listOnly {
			return nil
		}
		text, res := readText(path)
		if !res.OK {
			return nil
		}
		for i, line := range strings.Split(text, "\n") {
			if !match(line) {
				continue
			}
			line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			if len(line) > 160 {
				line = line[:160]
			}
			results = append(results, fmt.Sprintf("%s:%d: %s", rel, i+1, strings.ToValidUTF8(line, "")))
			if len(results) >= limit {
				return errEnough
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return Fail("%s", err)
	}
	if len(results) == 0 {
		return Result{OK: true, Content: "No matches."}
	}
	return Result{OK: true, Content: strings.Join(results, "\n")}
}

var regexLike = regexp.MustCompile(`[\\\[\]{}()|+?^$]`)

func searchMatcher(query string) func(string) bool {
	q := strings.TrimSpace(query)
	if q == "" {
		return func(string) bool { return true }
	}
	lower := strings.ToLower(q)
	var re *regexp.Regexp
	if regexLike.MatchString(q) {
		re, _ = regexp.Compile(q)
	}
	return func(text string) bool {
		if re != nil && re.MatchString(text) {
			return true
		}
		return strings.Contains(strings.ToLower(text), lower)
	}
}

// globMatcher supports *, ** and {a,b}. A pattern without a slash matches the
// file name at any depth, as ripgrep's -g does.
func globMatcher(glob string) func(string) bool {
	glob = strings.TrimSpace(glob)
	if glob == "" || glob == "**/*" || glob == "*" || glob == "." {
		return func(string) bool { return true }
	}
	if !strings.Contains(glob, "/") {
		glob = "**/" + glob
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case c == '*' && i+1 < len(glob) && glob[i+1] == '*':
			i++
			if i+1 < len(glob) && glob[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{':
			end := strings.IndexByte(glob[i:], '}')
			if end < 0 {
				b.WriteString(`\{`)
				continue
			}
			parts := strings.Split(glob[i+1:i+end], ",")
			for k, p := range parts {
				parts[k] = regexp.QuoteMeta(p)
			}
			b.WriteString("(?:" + strings.Join(parts, "|") + ")")
			i += end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return func(string) bool { return false }
	}
	return re.MatchString
}
