package targets

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func repo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run(t, root, "init", "-q")
	run(t, root, "config", "user.email", "t@example.com")
	run(t, root, "config", "user.name", "t")
	// Color forced on must not reach the prompt.
	run(t, root, "config", "color.ui", "always")
	return root
}

func run(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func write(t *testing.T, root, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRevealFilesFollowRenamesAndSkipDeletions(t *testing.T) {
	out := strings.Join([]string{"M", "src/modified.ts", "A", "src/added.ts", "D", "src/deleted.ts",
		"R100", "src/old.ts", "src/new.ts", "C075", "src/source.ts", "src/copy.ts", ""}, "\x00")
	want := []string{"src/modified.ts", "src/added.ts", "src/new.ts", "src/copy.ts"}
	if got := RevealFiles(out); !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}

func TestStagedChangesCarryTheDiffAndTheFilesToOpen(t *testing.T) {
	root := repo(t)
	if _, err := Staged(root); err == nil || err.Error() != "No staged changes." {
		t.Fatalf("empty index: %v", err)
	}
	write(t, root, "old.txt", strings.Repeat("same line\n", 20))
	write(t, root, "gone.txt", "bye\n")
	run(t, root, "add", ".")
	run(t, root, "commit", "-q", "-m", "first")
	run(t, root, "mv", "old.txt", "new.txt")
	run(t, root, "rm", "-q", "gone.txt")
	tg, err := Staged(root)
	if err != nil {
		t.Fatal(err)
	}
	if tg.Kind != "staged-changes" || !strings.Contains(tg.Diff, "new.txt") || strings.Contains(tg.Diff, "\x1b[") {
		t.Errorf("diff %q", tg.Diff)
	}
	if got := tg.Metadata["revealFiles"]; !reflect.DeepEqual(got, []string{"new.txt"}) {
		t.Errorf("reveal %v", got)
	}
}

func TestTheLastCommitCarriesItsMessageAndDiff(t *testing.T) {
	root := repo(t)
	write(t, root, "a.go", "package a\n")
	run(t, root, "add", ".")
	run(t, root, "commit", "-q", "-m", "Add a")
	tg, err := Commit(root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if tg.Subject != "Add a" || len(tg.SHA) != 40 || !reflect.DeepEqual(tg.Files, []string{"a.go"}) || !strings.Contains(tg.Diff, "+package a") || strings.Contains(tg.Diff, "\x1b[") {
		t.Errorf("%+v", tg)
	}
	if got := tg.Metadata["revealFiles"]; !reflect.DeepEqual(got, []string{"a.go"}) {
		t.Errorf("reveal %v", got)
	}
	if _, err := Commit(root, "no-such-rev"); err == nil {
		t.Error("unknown revision gave a target")
	}
}
