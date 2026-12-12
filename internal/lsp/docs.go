// Package lsp serves inline autocomplete over the Language Server Protocol,
// so any editor with an LSP client gets Hackl's completions.
package lsp

import (
	"strings"
	"sync"
)

type document struct {
	uri, language string
	version       int
	lines         []string
}

type store struct {
	mu   sync.Mutex
	docs map[string]*document
	// recent holds URIs, most recently used first.
	recent []string
}

func newStore() *store { return &store{docs: map[string]*document{}} }

func splitLines(text string) []string {
	return strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
}

func (s *store) open(uri, language string, version int, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.docs[uri] = &document{uri: uri, language: language, version: version, lines: splitLines(text)}
	s.touchLocked(uri)
}

func (s *store) touchLocked(uri string) {
	out := []string{uri}
	for _, u := range s.recent {
		if u != uri && len(out) < 20 {
			out = append(out, u)
		}
	}
	s.recent = out
}

func (s *store) close(uri string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.docs, uri)
}

// byteOffset converts an LSP character (UTF-16 code units) to a byte offset.
func byteOffset(line string, character int) int {
	units := 0
	for i, r := range line {
		if units >= character {
			return i
		}
		if r >= 0x10000 {
			units += 2
		} else {
			units++
		}
	}
	return len(line)
}

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type rng struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

type change struct {
	Range *rng   `json:"range"`
	Text  string `json:"text"`
}

func (s *store) change(uri string, version int, changes []change) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.docs[uri]
	if d == nil {
		return
	}
	d.version = version
	for _, c := range changes {
		if c.Range == nil {
			d.lines = splitLines(c.Text)
			continue
		}
		text := strings.Join(d.lines, "\n")
		start := offset(d.lines, c.Range.Start)
		end := offset(d.lines, c.Range.End)
		if start > len(text) || end > len(text) || start > end {
			continue
		}
		d.lines = splitLines(text[:start] + c.Text + text[end:])
	}
	s.touchLocked(uri)
}

func offset(lines []string, p position) int {
	off := 0
	for i := 0; i < p.Line && i < len(lines); i++ {
		off += len(lines[i]) + 1
	}
	if p.Line < len(lines) {
		off += byteOffset(lines[p.Line], p.Character)
	}
	return off
}

func (s *store) get(uri string) (document, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.docs[uri]
	if !ok {
		return document{}, false
	}
	return document{uri: d.uri, language: d.language, version: d.version, lines: append([]string(nil), d.lines...)}, true
}

// neighbors are other open documents of a language, most recent first.
func (s *store) neighbors(uri, language string) []document {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []document
	for _, u := range s.recent {
		if d := s.docs[u]; d != nil && u != uri && d.language == language {
			out = append(out, document{uri: d.uri, language: d.language, lines: d.lines})
		}
	}
	return out
}
