// Package policy decides which commands the agent may run without asking.
package policy

import (
	"regexp"
	"runtime"
	"strings"
)

// Shell lines made of plain commands, such as `cd build && make -j4` or
// `grep -n foo src/*.f90 | head -20`. Models write these by habit, and refusing
// them costs a tool call per step. A line is accepted only when it splits into
// word-only commands joined by && || ; | and redirections to files. Each
// command is then judged on its own, as Codex does with `bash -lc` scripts.
// Command substitution, process substitution, here-documents, variables and
// background jobs make the line opaque: it runs only inside the sandbox.

// ShellChain is a parsed plain command line.
type ShellChain struct {
	Commands [][]string
	// Files the line writes or reads through redirection, for the path check.
	Redirects []string
}

var opaque = []string{"$(", "`", "<(", ">(", "<<"}

var (
	shellCmdChars = regexp.MustCompile("[;|<>&`$]")
	shellOpArg    = regexp.MustCompile(`^(?:&&|\|\||;|\||\d?>>?|<|\d?>&\d|&)$`)
	operatorRe    = regexp.MustCompile(`^(\d?>>|\d?>&\d|\d?>|<|&&|\|\||;|\||&)`)
	streamJoin    = regexp.MustCompile(`^\d?>&\d$`)
)

// LooksLikeShellLine reports a cmd string with shell syntax or an operator
// standing alone in args. A "$" or "|" inside an argument such as a grep
// pattern is literal text: those commands run without a shell.
func LooksLikeShellLine(words []string) bool {
	if len(words) == 0 {
		return false
	}
	if shellCmdChars.MatchString(words[0]) {
		return true
	}
	for _, arg := range words[1:] {
		if shellOpArg.MatchString(arg) {
			return true
		}
	}
	return false
}

// cmdOpaque: on Windows chains run through cmd.exe, which expands %VAR% and
// !VAR!, escapes with ^, and takes single quotes and backslashes literally.
// A line that relies on any of these would read differently to the policy
// than to cmd.exe.
var cmdOpaque = []string{"%", "^", "!", "'", ";"}

// ParseShellChain returns nil when line is not a plain chain for a POSIX
// shell, or for cmd.exe on Windows.
func ParseShellChain(line string) *ShellChain {
	return ParseChain(line, runtime.GOOS == "windows")
}

// ParseChain parses for cmd.exe when cmdExe is set, else for a POSIX shell.
func ParseChain(line string, cmdExe bool) *ShellChain {
	for _, token := range opaque {
		if strings.Contains(line, token) {
			return nil
		}
	}
	if cmdExe {
		for _, token := range cmdOpaque {
			if strings.Contains(line, token) {
				return nil
			}
		}
	}
	if strings.ContainsAny(line, "\r\n") {
		return nil
	}
	tokens, ok := tokenize(line, cmdExe)
	if !ok {
		return nil
	}
	chain := &ShellChain{Commands: [][]string{}, Redirects: []string{}}
	var current []string
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.operator && (t.text == "&&" || t.text == "||" || t.text == ";" || t.text == "|") {
			if len(current) == 0 {
				return nil
			}
			chain.Commands = append(chain.Commands, current)
			current = nil
			continue
		}
		if t.operator {
			// 2>&1 and the like join streams; any other redirection names a file.
			if streamJoin.MatchString(t.text) {
				continue
			}
			if i+1 >= len(tokens) || tokens[i+1].operator {
				return nil
			}
			chain.Redirects = append(chain.Redirects, tokens[i+1].text)
			i++
			continue
		}
		current = append(current, t.text)
	}
	if len(current) == 0 {
		return nil
	}
	chain.Commands = append(chain.Commands, current)
	return chain
}

type token struct {
	text     string
	operator bool
}

func tokenize(line string, cmdExe bool) ([]token, bool) {
	var tokens []token
	var word strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			tokens = append(tokens, token{text: word.String()})
		}
		word.Reset()
		inWord = false
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			word.WriteString(line[i+1 : i+1+end])
			inWord = true
			i += end + 1
		case c == '"':
			j := i + 1
			var quoted strings.Builder
			for ; j < len(line) && line[j] != '"'; j++ {
				if cmdExe {
					quoted.WriteByte(line[j])
					continue
				}
				if line[j] == '\\' && j+1 < len(line) && (line[j+1] == '"' || line[j+1] == '\\') {
					j++
				} else if line[j] == '\\' && j+1 < len(line) {
					quoted.WriteByte('\\')
					j++
				}
				if line[j] == '$' {
					return nil, false
				}
				quoted.WriteByte(line[j])
			}
			if j >= len(line) {
				return nil, false
			}
			word.WriteString(quoted.String())
			inWord = true
			i = j
		case c == '\\' && i+1 < len(line) && !cmdExe:
			i++
			word.WriteByte(line[i])
			inWord = true
		case c == ' ' || c == '\t' || c == '\v' || c == '\f':
			flush()
		case c == '$':
			// Variables expand to unknown text, which the policy cannot judge.
			return nil, false
		default:
			op := operatorRe.FindString(line[i:])
			if op == "&" {
				return nil, false
			}
			if op != "" {
				flush()
				tokens = append(tokens, token{text: op, operator: true})
				i += len(op) - 1
			} else {
				word.WriteByte(c)
				inWord = true
			}
		}
	}
	flush()
	return tokens, true
}
