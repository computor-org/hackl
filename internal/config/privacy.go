package config

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Workspaces under a private path never go to a remote model; local models
// may still read them. The list comes from the user's own config only, so a
// repository cannot exempt itself.

// ParsePrivatePaths turns the privatePaths setting into absolute paths.
func ParsePrivatePaths(value any) []string {
	items, _ := value.([]any)
	var out []string
	for _, item := range items {
		s, ok := item.(string)
		if !ok || strings.TrimSpace(s) == "" {
			continue
		}
		abs, err := filepath.Abs(ExpandHome(strings.TrimSpace(s)))
		if err == nil {
			out = append(out, abs)
		}
	}
	return out
}

// LoadPrivatePaths reads privatePaths from the global config.
func LoadPrivatePaths() []string {
	var file map[string]any
	ReadJSON(Path(), &file)
	return ParsePrivatePaths(file["privatePaths"])
}

// PrivatePathFor returns the private path that contains root, if any.
func PrivatePathFor(root string, private []string) string {
	if root == "" {
		return ""
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	for _, entry := range private {
		if Within(entry, abs) {
			return entry
		}
	}
	return ""
}

// PrivateWorkspaceRefusal is the message shown instead of a remote request.
func PrivateWorkspaceRefusal(root, private string) string {
	return fmt.Sprintf("This workspace (%s) is under the private path %s, and the selected model is remote. "+
		"Hackl does not send private folders to remote models. Use a local model, or remove the path from privatePaths.", root, private)
}
