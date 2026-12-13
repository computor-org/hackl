// Package targets builds basket targets from git: the staged changes and a
// commit, for the CLI's --staged and --commit and for editors over ACP.
package targets

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/computor-org/hackl/internal/prompt"
)

// MaxDiffChars bounds the diff a target carries into the prompt.
const MaxDiffChars = 12000

var counter atomic.Int64

// NewID is a target id unique within this process.
func NewID(prefix string) string {
	return fmt.Sprintf("%s-%s-%s", prefix, strconv.FormatInt(time.Now().UnixMilli(), 36), strconv.FormatInt(counter.Add(1), 36))
}

func git(root string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return string(out), nil
}

// Staged is the index's changes against HEAD.
func Staged(root string) (prompt.Target, error) {
	diff, err := git(root, "diff", "--cached", "--no-color")
	if err != nil {
		return prompt.Target{}, err
	}
	if strings.TrimSpace(diff) == "" {
		return prompt.Target{}, errors.New("No staged changes.")
	}
	names, err := git(root, "diff", "--cached", "--name-only")
	if err != nil {
		return prompt.Target{}, err
	}
	status, err := git(root, "diff", "--cached", "--name-status", "-z", "-M")
	if err != nil {
		return prompt.Target{}, err
	}
	d, cut := cutDiff(diff)
	return prompt.Target{ID: NewID("staged"), Kind: "staged-changes", WorkspaceRoot: root, Files: lines(names), Diff: d, DiffTruncated: cut,
		Metadata: map[string]any{"revealFiles": RevealFiles(status)}}, nil
}

// Commit is a commit's changes with its message, rev such as HEAD.
func Commit(root, rev string) (prompt.Target, error) {
	sha, err := git(root, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return prompt.Target{}, err
	}
	sha = strings.TrimSpace(sha)
	subject, err := git(root, "log", "-1", "--format=%s", sha)
	if err != nil {
		return prompt.Target{}, err
	}
	names, err := git(root, "show", "--name-only", "--format=", sha)
	if err != nil {
		return prompt.Target{}, err
	}
	status, err := git(root, "diff-tree", "--no-commit-id", "--name-status", "-z", "-r", "-M", "--root", sha)
	if err != nil {
		return prompt.Target{}, err
	}
	diff, err := git(root, "show", "--no-color", sha)
	if err != nil {
		return prompt.Target{}, err
	}
	d, cut := cutDiff(diff)
	return prompt.Target{ID: NewID("commit"), Kind: "commit", WorkspaceRoot: root, SHA: sha, Subject: strings.TrimSpace(subject),
		Files: lines(names), Diff: d, DiffTruncated: cut, Metadata: map[string]any{"revealFiles": RevealFiles(status)}}, nil
}

// RevealFiles are the files of `git diff --name-status -z -M` an editor can
// open: renames and copies by their new path, deletions not at all.
func RevealFiles(nameStatus string) []string {
	parts := strings.Split(nameStatus, "\x00")
	files := []string{}
	for i := 0; i < len(parts) && parts[i] != ""; {
		code := parts[i][0]
		i++
		if code == 'R' || code == 'C' {
			i++
		}
		if i < len(parts) && parts[i] != "" && code != 'D' {
			files = append(files, parts[i])
		}
		i++
	}
	return files
}

func lines(s string) []string {
	var out []string
	for _, f := range strings.Split(s, "\n") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func cutDiff(d string) (string, bool) {
	if len(d) <= MaxDiffChars {
		return d, false
	}
	return d[:MaxDiffChars], true
}
