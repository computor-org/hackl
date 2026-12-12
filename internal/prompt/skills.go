package prompt

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/computor-org/hackl/internal/config"
)

// Agent skills: folders with a SKILL.md whose front matter names the skill and
// says when to use it. Only names and descriptions go into the system prompt;
// the model loads a skill's text with read_skill when a task matches.

// Skill is one discovered skill.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	File        string `json:"file"`
}

const (
	maxSkillDescription = 240
	maxSkillChars       = 24_000
)

func itoa(i int) string { return strconv.Itoa(i) }

// SkillDirs lists the folders searched, later ones overriding earlier ones.
func SkillDirs(root, home string) []string {
	dirs := []string{filepath.Join(config.Dir(), "skills"), filepath.Join(home, ".agents", "skills")}
	if root != "" {
		dirs = append(dirs, filepath.Join(root, ".agents", "skills"))
	}
	return dirs
}

var (
	frontMatterRe = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---`)
	fieldRe       = regexp.MustCompile(`^([A-Za-z_][\w-]*):\s*(.*)$`)
	blockScalar   = regexp.MustCompile(`^[>|][-+]?\s*$`)
	skillName     = regexp.MustCompile(`^[\w.-]+$`)
	continuation  = regexp.MustCompile(`^\s+\S`)
	spaces        = regexp.MustCompile(`\s+`)
)

// DiscoverSkills reads the skills in dirs; a later folder wins by name, so a
// project skill overrides a user skill.
func DiscoverSkills(dirs []string) []Skill {
	byName := map[string]Skill{}
	var order []string
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, n := range names {
			s, ok := readSkillHeader(filepath.Join(dir, n, "SKILL.md"))
			if !ok {
				continue
			}
			if _, seen := byName[s.Name]; !seen {
				order = append(order, s.Name)
			}
			byName[s.Name] = s
		}
	}
	out := make([]Skill, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out
}

func readSkillHeader(file string) (Skill, bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return Skill{}, false
	}
	m := frontMatterRe.FindStringSubmatch(string(data))
	if m == nil {
		return Skill{}, false
	}
	fields := frontMatter(m[1])
	name := strings.TrimSpace(fields["name"])
	if name == "" || !skillName.MatchString(name) {
		return Skill{}, false
	}
	desc := strings.TrimSpace(spaces.ReplaceAllString(fields["description"], " "))
	if len(desc) > maxSkillDescription {
		desc = desc[:maxSkillDescription-3] + "..."
	}
	return Skill{Name: name, Description: desc, File: file}, true
}

// frontMatter reads the flat "key: value" subset of YAML that SKILL.md uses,
// with quoted values and indented continuation lines.
func frontMatter(text string) map[string]string {
	fields := map[string]string{}
	key := ""
	for _, line := range regexp.MustCompile(`\r?\n`).Split(text, -1) {
		if m := fieldRe.FindStringSubmatch(line); m != nil {
			key = m[1]
			fields[key] = unquote(blockScalar.ReplaceAllString(m[2], ""))
		} else if key != "" && continuation.MatchString(line) {
			fields[key] = strings.TrimSpace(fields[key] + " " + strings.TrimSpace(line))
		}
	}
	return fields
}

func unquote(v string) string {
	t := strings.TrimSpace(v)
	if len(t) >= 2 && (t[0] == '"' || t[0] == '\'') && t[len(t)-1] == t[0] {
		return strings.ReplaceAll(t[1:len(t)-1], `\"`, `"`)
	}
	return t
}

// SkillCatalog lists the skills for the system prompt.
func SkillCatalog(skills []Skill, native bool) string {
	if len(skills) == 0 {
		return ""
	}
	call := `HACKL_TOOL {"name":"read_skill","skill":"NAME"}`
	if native {
		call = `read_skill with skill set to NAME`
	}
	lines := []string{
		"Skills: instructions for specific tasks. Before such a task, load the matching one:",
		call,
		`A skill may point to further files; read them with "file" set to the path it gives.`,
	}
	for _, s := range skills {
		lines = append(lines, "- "+s.Name+": "+s.Description)
	}
	return strings.Join(lines, "\n")
}

// ReadSkill returns SKILL.md or a file the skill refers to. Paths may climb
// into the folder that holds the skills tree, where shared references
// usually live, but no further.
func ReadSkill(skills []Skill, name, file string) (string, error) {
	var skill *Skill
	var names []string
	for i := range skills {
		names = append(names, skills[i].Name)
		if skills[i].Name == name {
			skill = &skills[i]
		}
	}
	if skill == nil {
		known := strings.Join(names, ", ")
		if known == "" {
			known = "none"
		}
		return "", fmt.Errorf("No skill named %s. Known skills: %s.", name, known)
	}
	skillDir := realpath(filepath.Dir(skill.File))
	target := realpath(skill.File)
	if file != "" {
		target = realpath(filepath.Join(skillDir, file))
		if filepath.IsAbs(file) {
			target = realpath(file)
		}
	}
	skillsRoot := filepath.Dir(skillDir)
	fence := filepath.Dir(skillsRoot)
	cfg := realpath(config.Dir())
	sep := string(filepath.Separator)
	// Hackl's own config (API key) sits next to a skills folder kept there.
	inConfig := strings.HasPrefix(target, cfg+sep) && !strings.HasPrefix(target, skillsRoot+sep)
	if !strings.HasPrefix(target, fence+sep) || inConfig {
		return "", fmt.Errorf("%s lies outside the skill's folder.", file)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		shown := file
		if shown == "" {
			shown = "SKILL.md"
		}
		return "", fmt.Errorf("Cannot read %s of skill %s.", shown, name)
	}
	text := string(data)
	if len(text) > maxSkillChars {
		text = text[:maxSkillChars] + "\n[cut at " + itoa(maxSkillChars) + " characters]"
	}
	return text, nil
}

func realpath(f string) string {
	abs, _ := filepath.Abs(f)
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}
