package term

import (
	"strings"
)

// language is enough of a grammar to color comments, strings, numbers and
// keywords; a lexer per line keeps highlighting cheap while streaming.
type language struct {
	keywords, builtins map[string]bool
	lineComments       []string
	blockOpen          string
	blockClose         string
	quotes             string
	fold               bool // keywords ignore case, as in Fortran
	diff               bool
}

// hlState carries an open block comment to the next line.
type hlState struct{ inBlock bool }

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

var (
	cKeywords = "auto break case char const continue default do double else enum extern float for goto if inline int long register return short signed sizeof static struct switch typedef union unsigned void volatile while bool true false NULL nullptr"
	cppExtra  = " class namespace template typename public private protected virtual override new delete this using try catch throw operator constexpr auto noexcept final friend mutable explicit"
	jsWords   = "break case catch class const continue debugger default delete do else export extends finally for function if import in instanceof let new return super switch this throw try typeof var void while with yield async await of static get set null undefined true false interface type enum implements readonly as from"
)

var languages = map[string]*language{
	"go": {keywords: words("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false iota"),
		builtins: words("append cap close copy delete len make new panic print println recover string int int64 int32 uint uint64 byte rune float64 float32 bool error any"), lineComments: []string{"//"}, blockOpen: "/*", blockClose: "*/", quotes: "\"'`"},
	"python": {keywords: words("and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield None True False match case"),
		builtins: words("print len range int str float list dict set tuple open isinstance enumerate zip map filter sum min max abs sorted self"), lineComments: []string{"#"}, quotes: "\"'"},
	"c":   {keywords: words(cKeywords), lineComments: []string{"//"}, blockOpen: "/*", blockClose: "*/", quotes: "\"'"},
	"cpp": {keywords: words(cKeywords + cppExtra), builtins: words("std string vector map size_t"), lineComments: []string{"//"}, blockOpen: "/*", blockClose: "*/", quotes: "\"'"},
	"fortran": {keywords: words("program end module use implicit none integer real complex logical character type class contains subroutine function call return if then else elseif endif do enddo while select case default allocate deallocate allocatable intent in out inout parameter dimension pointer target public private interface procedure pure elemental recursive result stop print write read open close format associate block exit cycle where forall save data common include only abstract extends generic import kind len optional value bind present associated allocated size shape"),
		lineComments: []string{"!"}, quotes: "\"'", fold: true},
	"javascript": {keywords: words(jsWords), builtins: words("console Math JSON Object Array String Number Promise Map Set window document"), lineComments: []string{"//"}, blockOpen: "/*", blockClose: "*/", quotes: "\"'`"},
	"rust": {keywords: words("as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait true type unsafe use where while"),
		builtins: words("Option Some None Result Ok Err Vec String Box i32 i64 u32 u64 usize f32 f64 bool str println format"), lineComments: []string{"//"}, blockOpen: "/*", blockClose: "*/", quotes: "\""},
	"shell": {keywords: words("if then else elif fi for while until do done case esac function in return local export source exit set unset"),
		builtins: words("echo cd ls grep sed awk cat printf test read make git"), lineComments: []string{"#"}, quotes: "\"'"},
	"json":  {keywords: words("true false null"), quotes: "\""},
	"yaml":  {keywords: words("true false null yes no on off"), lineComments: []string{"#"}, quotes: "\"'"},
	"java":  {keywords: words("abstract boolean break byte case catch char class const continue default do double else enum extends final finally float for if implements import instanceof int interface long native new package private protected public return short static super switch synchronized this throw throws try void volatile while true false null var record"), lineComments: []string{"//"}, blockOpen: "/*", blockClose: "*/", quotes: "\"'"},
	"julia": {keywords: words("function end if else elseif for while return module using import struct mutable begin let local global const true false nothing do try catch finally abstract type macro quote"), lineComments: []string{"#"}, quotes: "\""},
	"cmake": {keywords: words("if else elseif endif foreach endforeach function endfunction macro endmacro set add_executable add_library target_link_libraries project cmake_minimum_required find_package include option message install"), lineComments: []string{"#"}, quotes: "\"", fold: true},
	"diff":  {diff: true},
}

var aliases = map[string]string{
	"golang": "go", "py": "python", "python3": "python", "h": "c", "c++": "cpp", "cc": "cpp", "hpp": "cpp", "cxx": "cpp",
	"f": "fortran", "f90": "fortran", "f95": "fortran", "f03": "fortran", "f08": "fortran", "for": "fortran",
	"js": "javascript", "jsx": "javascript", "ts": "javascript", "tsx": "javascript", "typescript": "javascript", "mjs": "javascript",
	"rs": "rust", "sh": "shell", "bash": "shell", "zsh": "shell", "console": "shell", "shellsession": "shell",
	"yml": "yaml", "toml": "yaml", "ini": "yaml", "jl": "julia", "patch": "diff", "kotlin": "java",
}

func languageFor(tag string) *language {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if a, ok := aliases[tag]; ok {
		tag = a
	}
	return languages[tag]
}

// highlight colors one line of code.
func (l *language) highlight(line string, st *hlState) string {
	if l == nil {
		return line
	}
	if l.diff {
		switch {
		case strings.HasPrefix(line, "+"):
			return paintRaw(addedStyle, line)
		case strings.HasPrefix(line, "-"):
			return paintRaw(removedStyle, line)
		case strings.HasPrefix(line, "@@"):
			return paintRaw(numberStyle, line)
		}
		return line
	}
	var b strings.Builder
	for i := 0; i < len(line); {
		if st.inBlock {
			end := strings.Index(line[i:], l.blockClose)
			if end < 0 {
				b.WriteString(paintRaw(commentStyle, line[i:]))
				return b.String()
			}
			b.WriteString(paintRaw(commentStyle, line[i:i+end+len(l.blockClose)]))
			i += end + len(l.blockClose)
			st.inBlock = false
			continue
		}
		n, s := l.token(line, i, st)
		b.WriteString(s)
		i += n
	}
	return b.String()
}

// token colors the token at i and returns its length.
func (l *language) token(line string, i int, st *hlState) (int, string) {
	rest := line[i:]
	for _, c := range l.lineComments {
		if strings.HasPrefix(rest, c) {
			return len(rest), paintRaw(commentStyle, rest)
		}
	}
	if l.blockOpen != "" && strings.HasPrefix(rest, l.blockOpen) {
		st.inBlock = true
		return len(l.blockOpen), paintRaw(commentStyle, l.blockOpen)
	}
	c := line[i]
	switch {
	case strings.IndexByte(l.quotes, c) >= 0:
		j := i + 1
		for j < len(line) && line[j] != c {
			if line[j] == '\\' {
				j++
			}
			j++
		}
		j = min(j+1, len(line))
		return j - i, paintRaw(stringStyle, line[i:j])
	case c >= '0' && c <= '9' && (i == 0 || !isIdent(line[i-1])):
		j := i
		for j < len(line) && (isIdent(line[j]) || line[j] == '.') {
			j++
		}
		return j - i, paintRaw(numberStyle, line[i:j])
	case isIdent(c):
		j := i
		for j < len(line) && isIdent(line[j]) {
			j++
		}
		w := line[i:j]
		key := w
		if l.fold {
			key = strings.ToLower(w)
		}
		switch {
		case l.keywords[key]:
			return j - i, paintRaw(keywordStyle, w)
		case l.builtins[key]:
			return j - i, paintRaw(codeStyle, w)
		}
		return j - i, w
	}
	return 1, line[i : i+1]
}

func isIdent(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func paintRaw(s style, text string) string { return s.on + text + s.off }
