package sessions

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/prompt"
)

// Session is a conversation of the CLI or an editor, saved after every turn
// so --continue, --resume and an editor's session/load pick it up later.
type Session struct {
	ID        string         `json:"id"`
	Cwd       string         `json:"cwd"`
	CreatedAt string         `json:"createdAt"`
	UpdatedAt string         `json:"updatedAt"`
	Mode      string         `json:"mode"`
	Model     string         `json:"model"`
	History   []chat.Message `json:"history"`
}

// Dir holds saved sessions.
func Dir() string {
	state := strings.TrimSpace(os.Getenv("XDG_STATE_HOME"))
	if state == "" {
		home, _ := os.UserHomeDir()
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "hackl", "sessions")
}

// New starts an unsaved session.
func New(cwd, mode, model string) *Session {
	b := make([]byte, 3)
	rand.Read(b)
	now := time.Now()
	return &Session{ID: now.Format("2006-01-02") + "-" + hex.EncodeToString(b), Cwd: cwd, CreatedAt: now.UTC().Format(time.RFC3339Nano),
		UpdatedAt: now.UTC().Format(time.RFC3339Nano), Mode: mode, Model: model, History: []chat.Message{}}
}

// Save writes the session atomically, readable only by the user.
func (s *Session) Save() error {
	dir := Dir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	s.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	file := filepath.Join(dir, s.ID+".json")
	tmp := fmt.Sprintf("%s.%d.tmp", file, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// List returns a folder's sessions, newest first.
func List(cwd string) []*Session {
	entries, _ := os.ReadDir(Dir())
	var out []*Session
	abs, _ := filepath.Abs(cwd)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		s := readSession(filepath.Join(Dir(), e.Name()))
		if s == nil {
			continue
		}
		if sc, _ := filepath.Abs(s.Cwd); cwd == "" || sc == abs {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

var safeID = regexp.MustCompile(`^[\w.-]+$`)

// Load reads a session by id.
func Load(id string) *Session {
	if !safeID.MatchString(id) {
		return nil
	}
	return readSession(filepath.Join(Dir(), id+".json"))
}

func readSession(file string) *Session {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var s Session
	if json.Unmarshal(data, &s) != nil || s.ID == "" || s.History == nil {
		return nil
	}
	return &s
}

// Describe is one line for a session list.
func (s *Session) Describe() string {
	first := ""
	turns := 0
	for _, m := range s.History {
		if m.Role == chat.User && first == "" {
			first = m.Content
		}
		if prompt.IsTurnStart(m) {
			turns++
		}
	}
	first = strings.Join(strings.Fields(first), " ")
	if len(first) > 60 {
		first = first[:60]
	}
	plural := "s"
	if turns == 1 {
		plural = ""
	}
	when := s.UpdatedAt
	if len(when) >= 16 {
		when = strings.Replace(when[:16], "T", " ", 1)
	}
	return fmt.Sprintf("%s  %s  %d turn%s  %s", s.ID, when, turns, plural, first)
}
