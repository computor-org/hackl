package checkpoint

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUndoRestoresChangedFilesAndRemovesCreatedOnes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("old\n"), 0o644)
	s := New(root, "change a")
	s.BeforeChange()
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("new\n"), 0o644)
	s.BeforeChange()
	os.WriteFile(filepath.Join(root, "b.txt"), []byte("created\n"), 0o644)
	msg, err := Undo(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "old\n" {
		t.Errorf("a.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "b.txt")); err == nil {
		t.Error("b.txt still there")
	}
	if !strings.Contains(msg, `"change a"`) {
		t.Error(msg)
	}
	if _, err := Undo(root); err == nil {
		t.Error("second undo found a checkpoint")
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		t.Error("created a .git in the workspace")
	}
}
