package fim

import (
	"regexp"
	"strings"
	"sync"
)

// Cache keeps recent suggestions, so typing along a shown suggestion, or
// deleting back to where one was shown, answers at once without a request.
type Cache struct {
	mu      sync.Mutex
	entries []cacheEntry
}

type cacheEntry struct {
	// context is the window without the cursor line, which must not change.
	context, linePrefix, completion string
}

const maxCacheEntries = 32

// Remember stores a suggestion.
func (c *Cache) Remember(context, linePrefix, completion string) {
	if completion == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := []cacheEntry{{context, linePrefix, completion}}
	for _, e := range c.entries {
		if !(e.context == context && e.linePrefix == linePrefix) && len(kept) < maxCacheEntries {
			kept = append(kept, e)
		}
	}
	c.entries = kept
}

// Lookup returns the rest of a cached suggestion the user started to type.
func (c *Cache) Lookup(context, linePrefix string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		if e.context != context || !strings.HasPrefix(linePrefix, e.linePrefix) {
			continue
		}
		typed := linePrefix[len(e.linePrefix):]
		if strings.HasPrefix(e.completion, typed) && len(typed) < len(e.completion) {
			return e.completion[len(typed):], true
		}
	}
	return "", false
}

// Clear forgets everything.
func (c *Cache) Clear() {
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

// CacheContext is the window outside the cursor line, unchanged by typing on it.
func CacheContext(prefix, suffix string) string {
	before := prefix[:strings.LastIndex(prefix, "\n")+1]
	after := ""
	if i := strings.Index(suffix, "\n"); i >= 0 {
		after = suffix[i:]
	}
	return before + "\x00" + after
}

// Snippet is a window of another file.
type Snippet struct {
	Filename string  `json:"filename"`
	Text     string  `json:"text"`
	Score    float64 `json:"-"`
}

const (
	snippetLines = 40
	snippetStep  = 10
	minScore     = 0.05
)

var identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]{2,}`)

func identifiers(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range identifier.FindAllString(text, -1) {
		out[w] = true
	}
	return out
}

// BestSnippet is the window of another file that shares the most
// identifiers with the code around the cursor (Jaccard similarity), as
// Copilot's neighbor snippets do.
func BestSnippet(filename, text, reference string) (Snippet, bool) {
	wanted := identifiers(reference)
	if len(wanted) == 0 {
		return Snippet{}, false
	}
	lines := strings.Split(text, "\n")
	var best Snippet
	found := false
	for start := 0; start < max(1, len(lines)-snippetLines+snippetStep); start += snippetStep {
		window := strings.Join(lines[start:min(len(lines), start+snippetLines)], "\n")
		have := identifiers(window)
		shared := 0
		for w := range wanted {
			if have[w] {
				shared++
			}
		}
		union := len(wanted) + len(have) - shared
		score := 0.0
		if union > 0 {
			score = float64(shared) / float64(union)
		}
		if score >= minScore && (!found || score > best.Score) {
			best, found = Snippet{filename, window, score}, true
		}
	}
	return best, found
}
