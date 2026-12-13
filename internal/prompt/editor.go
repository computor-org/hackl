package prompt

import (
	"fmt"
	"strings"
)

// EditorDocument is a file open in an editor, as the client reports it.
// Lines and characters are 1-based; zero means not reported.
type EditorDocument struct {
	Path            string     `json:"path"`
	LanguageID      string     `json:"languageId"`
	Active          bool       `json:"isActive"`
	CursorLine      int        `json:"cursorLine,omitempty"`
	CursorCharacter int        `json:"cursorCharacter,omitempty"`
	Selection       *Selection `json:"selection,omitempty"`
	SelectionText   string     `json:"selectionText,omitempty"`
}

// Selection is a range in an editor.
type Selection struct {
	StartLine      int `json:"startLine"`
	StartCharacter int `json:"startCharacter"`
	EndLine        int `json:"endLine"`
	EndCharacter   int `json:"endCharacter"`
}

// maxSelectionChars bounds the selected text a prompt quotes; the model
// reads more with read_file.
const maxSelectionChars = 4000

// EditorContext lists the open files with cursor and selection, the text
// of a selection included, and names how much read_file returns.
func EditorContext(docs []EditorDocument, maxFileChars int) string {
	if len(docs) == 0 {
		return ""
	}
	out := []string{fmt.Sprintf("ctx (read_file max %d chars):", maxFileChars)}
	for _, d := range docs {
		out = append(out, formatDocument(d))
	}
	return strings.Join(out, "\n")
}

func formatDocument(d EditorDocument) string {
	state := "open"
	if d.Active {
		state = "active"
	}
	head := fmt.Sprintf("- %s [%s %s]", d.Path, state, d.LanguageID)
	if d.CursorLine > 0 {
		head += fmt.Sprintf(" cur %d:%d", d.CursorLine, d.CursorCharacter)
	}
	if s := d.Selection; s != nil {
		if s.StartLine == s.EndLine {
			head += fmt.Sprintf(" sel %d:%d-%d", s.StartLine, s.StartCharacter, s.EndCharacter)
		} else {
			head += fmt.Sprintf(" sel %d:%d-%d:%d", s.StartLine, s.StartCharacter, s.EndLine, s.EndCharacter)
		}
	}
	if d.SelectionText == "" {
		return head
	}
	text, suffix := d.SelectionText, ""
	if len(text) > maxSelectionChars {
		text, suffix = text[:maxSelectionChars], "\n...(selection truncated)"
	}
	return fmt.Sprintf("%s\nselection:\n```%s\n%s%s\n```", head, d.LanguageID, text, suffix)
}

const (
	reviewRequest = "Review the attached changes and context for bugs, regressions, missing tests, risky assumptions, unclear code and maintainability. " +
		"Anchor each concrete finding to a file and line. Do not edit files."
	annotateRequest = "Review the attached context and produce Hackl annotations."
	notesRequest    = "Address the attached annotation comments."
)

// Review is the review request, with what the user wants looked at.
func Review(focus string) string {
	if focus = strings.TrimSpace(focus); focus != "" {
		return reviewRequest + " " + focus
	}
	return reviewRequest
}

// TurnPrompt is what a turn asks for what the user typed: /review is the
// review request, and nothing typed asks for annotations when they are
// requested, or for an answer to the annotation notes among the targets.
func TurnPrompt(typed string, createAnnotations bool, targets []Target) string {
	t := strings.TrimSpace(typed)
	switch {
	case t == "/review":
		return Review("")
	case t != "":
		return t
	case createAnnotations:
		return annotateRequest
	}
	for _, target := range targets {
		if note, _ := target.Metadata["note"].(string); note != "" {
			return notesRequest
		}
	}
	return ""
}
