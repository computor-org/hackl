package agent

import (
	"strings"

	"github.com/computor-org/hackl/internal/chat"
)

// Tool output the model has already acted on is mostly noise later on. In
// SWE-agent and in JetBrains' "The Complexity Trap" (arXiv 2508.21433),
// hiding all but the latest outputs kept the solve rate at about half the
// prompt. Outputs are hidden in batches, so a server's prompt cache is
// rebuilt once per batch instead of after every step.
const (
	keepOutputs  = 6
	maskMinChars = 400
	hiddenNote   = "\n[older output hidden; run the command or read the file again if you need it]"
)

// hideOldOutputs replaces all but the latest keepOutputs tool outputs by
// their first line once twice as many are shown in full.
func hideOldOutputs(msgs []chat.Message) {
	var shown []int
	for i, m := range msgs {
		if isOutput(m) && len(m.Content) >= maskMinChars && !strings.HasSuffix(m.Content, hiddenNote) {
			shown = append(shown, i)
		}
	}
	if len(shown) < 2*keepOutputs {
		return
	}
	for _, i := range shown[:len(shown)-keepOutputs] {
		first, _, _ := strings.Cut(msgs[i].Content, "\n")
		if len(first) > 160 {
			first = first[:160]
		}
		msgs[i].Content = first + hiddenNote
		msgs[i].Images = nil
	}
}

func isOutput(m chat.Message) bool {
	return m.Role == chat.Tool || (m.Role == chat.User && strings.HasPrefix(m.Content, "HACKL_TOOL_RESULT"))
}
