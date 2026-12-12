const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { discoverSkills, readSkill, renderSkillCatalog } = require("../dist/skills.js");
const { parseToolRequest } = require("../dist/tools.js");

function tree(files) {
  const base = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-skills-"));
  for (const [name, text] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(base, name)), { recursive: true });
    fs.writeFileSync(path.join(base, name), text);
  }
  return base;
}

const PR = '---\nname: pr\ndescription: "Open pull requests: minimal diffs."\n---\n\n# Pull requests\nRead ../../reference/pr.md first.\n';

test("skills are listed by name and description, and a project skill overrides a user skill", () => {
  const base = tree({
    "user/skills/pr/SKILL.md": PR,
    "user/skills/notes/SKILL.md": "---\nname: notes\ndescription: >\n  Write notes\n  in Markdown.\n---\nbody\n",
    "user/skills/broken/SKILL.md": "no front matter\n",
    "project/.agents/skills/pr/SKILL.md": "---\nname: pr\ndescription: Project PR rules.\n---\n",
  });
  try {
    const skills = discoverSkills([path.join(base, "user/skills"), path.join(base, "project/.agents/skills")]);
    assert.deepEqual(skills.map((s) => [s.name, s.description]), [["notes", "Write notes in Markdown."], ["pr", "Project PR rules."]]);
    assert.match(renderSkillCatalog(skills), /read_skill[\s\S]*- notes: Write notes in Markdown\.\n- pr: Project PR rules\.$/);
  } finally {
    fs.rmSync(base, { recursive: true, force: true });
  }
});

test("read_skill returns SKILL.md and the files it points to, but nothing beyond its tree", () => {
  const base = tree({ "prompts/skills/pr/SKILL.md": PR, "prompts/reference/pr.md": "Body rules.\n", "secret.txt": "no" });
  const env = { XDG_CONFIG_HOME: path.join(base, "cfg") };
  try {
    const skills = discoverSkills([path.join(base, "prompts/skills")]);
    assert.match(readSkill(skills, "pr", undefined, env).content, /# Pull requests/);
    assert.equal(readSkill(skills, "pr", "../../reference/pr.md", env).content, "Body rules.\n");
    assert.equal(readSkill(skills, "pr", "../../../secret.txt", env).ok, false);
    assert.match(readSkill(skills, "nope", undefined, env).content, /No skill named nope\. Known skills: pr\./);
    assert.deepEqual(parseToolRequest('HACKL_TOOL {"name":"read_skill","skill":"pr","file":"../../reference/pr.md"}'),
      { name: "read_skill", skill: "pr", file: "../../reference/pr.md" });
  } finally {
    fs.rmSync(base, { recursive: true, force: true });
  }
});

test("a skills folder inside Hackl's config cannot read the config file", () => {
  const base = tree({ "cfg/hackl/skills/x/SKILL.md": "---\nname: x\ndescription: d\n---\n", "cfg/hackl/config.json": "{\"apiKey\":\"k\"}" });
  try {
    const skills = discoverSkills([path.join(base, "cfg/hackl/skills")]);
    assert.equal(readSkill(skills, "x", "../../config.json", { XDG_CONFIG_HOME: path.join(base, "cfg") }).ok, false);
  } finally {
    fs.rmSync(base, { recursive: true, force: true });
  }
});
