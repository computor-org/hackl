// Package checkpoint undoes agent turns. Before a turn first changes the
// workspace, its files are recorded as a tree in a separate Git directory
// under Hackl's state. The user's own repository, index and history are
// never touched, and folders without Git work the same way. Files the
// workspace's .gitignore excludes are not recorded and not restored.
package checkpoint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/computor-org/hackl/internal/config"
)

const (
	maxCheckpoints = 50
	// A huge folder without .gitignore (a home directory) would take minutes
	// to record; such a turn gets no checkpoint instead of a stall.
	gitTimeout = 15 * time.Second
)

type entry struct {
	Tree      string `json:"tree"`
	CreatedAt string `json:"createdAt"`
	Prompt    string `json:"prompt"`
}

func storeDir(root string) string {
	abs, _ := filepath.Abs(root)
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(config.StateDir(), "checkpoints", hex.EncodeToString(sum[:])[:16])
}

func git(root, dir string, args ...string) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.autocrlf=false", "-c", "core.safecrlf=false"}, args...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_DIR="+filepath.Join(dir, "git"), "GIT_WORK_TREE="+root, "GIT_INDEX_FILE="+filepath.Join(dir, "index"))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode(), strings.TrimSpace(out.String())
		}
		return -1, err.Error()
	}
	return 0, strings.TrimSpace(out.String())
}

func readLog(dir string) []entry {
	var log []entry
	config.ReadJSON(filepath.Join(dir, "log.json"), &log)
	return log
}

func writeLog(dir string, log []entry) {
	if len(log) > maxCheckpoints {
		log = log[len(log)-maxCheckpoints:]
	}
	data, _ := json.Marshal(log)
	os.WriteFile(filepath.Join(dir, "log.json"), data, 0o644)
}

func snapshot(root, dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "git")); err != nil {
		os.MkdirAll(dir, 0o755)
		// GIT_DIR from the environment names the new repository.
		if code, _ := git(root, dir, "init", "-q"); code != 0 {
			return ""
		}
	}
	if code, _ := git(root, dir, "add", "-A", "--", "."); code != 0 {
		return ""
	}
	code, tree := git(root, dir, "write-tree")
	if code != 0 {
		return ""
	}
	return tree
}

// Store records a turn's workspace once, before its first change.
type Store struct {
	root, prompt string
	once         sync.Once
}

// New returns a store for one turn. The filesystem root and the home folder
// get no checkpoints.
func New(root, prompt string) *Store { return &Store{root: root, prompt: prompt} }

// BeforeChange records the workspace; later calls in the turn do nothing.
func (s *Store) BeforeChange() {
	if s == nil || s.root == "" {
		return
	}
	abs, _ := filepath.Abs(s.root)
	home, _ := os.UserHomeDir()
	if abs == filepath.VolumeName(abs)+string(filepath.Separator) || abs == home {
		return
	}
	s.once.Do(func() {
		dir := storeDir(abs)
		tree := snapshot(abs, dir)
		if tree == "" {
			return
		}
		p := s.prompt
		if len(p) > 120 {
			p = p[:120]
		}
		writeLog(dir, append(readLog(dir), entry{Tree: tree, CreatedAt: time.Now().UTC().Format(time.RFC3339), Prompt: p}))
	})
}

// Undo puts the workspace back to where it was before the last recorded
// turn: changed files get their old content, files the turn created are
// removed.
func Undo(root string) (string, error) {
	root, _ = filepath.Abs(root)
	dir := storeDir(root)
	log := readLog(dir)
	if len(log) == 0 {
		return "", fmt.Errorf("Nothing to undo: no agent turn has changed this workspace yet.")
	}
	last := log[len(log)-1]
	if code, _ := git(root, dir, "add", "-A", "--", "."); code != 0 {
		return "", fmt.Errorf("Could not read the workspace state.")
	}
	_, added := git(root, dir, "diff", "--cached", "--name-only", "--diff-filter=A", "-z", last.Tree)
	_, changed := git(root, dir, "diff", "--cached", "--name-only", "-z", last.Tree)
	for _, f := range split0(added) {
		os.Remove(filepath.Join(root, f))
	}
	if code, _ := git(root, dir, "read-tree", last.Tree); code != 0 {
		return "", fmt.Errorf("The checkpoint is missing.")
	}
	if code, out := git(root, dir, "checkout-index", "-a", "-f"); code != 0 {
		return "", fmt.Errorf("Restoring files failed: %s", out)
	}
	writeLog(dir, log[:len(log)-1])
	files := split0(changed)
	if len(files) == 0 {
		return fmt.Sprintf("The turn %q left no file changes to undo.", last.Prompt), nil
	}
	shown := strings.Join(files[:min(5, len(files))], ", ")
	if len(files) > 5 {
		shown += ", ..."
	}
	plural := "s"
	if len(files) == 1 {
		plural = ""
	}
	return fmt.Sprintf("Undid the turn %q: restored %d file%s (%s).", last.Prompt, len(files), plural, shown), nil
}

func split0(s string) []string {
	var out []string
	for _, f := range strings.Split(s, "\x00") {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}
