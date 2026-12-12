import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { configDir } from "./engine/paths";
import type { ToolResult } from "./tools";

// Agent skills: folders with a SKILL.md whose front matter names the skill and
// says when to use it. Only names and descriptions go into the system prompt;
// the model loads a skill's text with read_skill when a task matches.

export interface Skill {
  name: string;
  description: string;
  file: string;
}

const MAX_DESCRIPTION = 240;
const MAX_SKILL_CHARS = 24_000;

export function skillDirs(root: string | undefined, env: NodeJS.ProcessEnv = process.env, home = os.homedir()): string[] {
  return [
    path.join(configDir(env), "skills"),
    path.join(home, ".agents", "skills"),
    ...(root ? [path.join(root, ".agents", "skills")] : []),
  ];
}

// Later folders override earlier ones by name, so a project skill wins.
export function discoverSkills(dirs: string[]): Skill[] {
  const byName = new Map<string, Skill>();
  for (const dir of dirs) {
    let entries: string[];
    try { entries = fs.readdirSync(dir); } catch { continue; }
    for (const entry of entries.sort()) {
      const file = path.join(dir, entry, "SKILL.md");
      const skill = readSkillHeader(file);
      if (skill) byName.set(skill.name, skill);
    }
  }
  return [...byName.values()];
}

function readSkillHeader(file: string): Skill | undefined {
  let text: string;
  try { text = fs.readFileSync(file, "utf8"); } catch { return undefined; }
  const front = /^---\r?\n([\s\S]*?)\r?\n---/.exec(text)?.[1];
  if (!front) return undefined;
  const fields = frontMatter(front);
  const name = fields.name?.trim();
  if (!name || !/^[\w.-]+$/.test(name)) return undefined;
  const description = (fields.description ?? "").replace(/\s+/g, " ").trim();
  return { name, description: description.length > MAX_DESCRIPTION ? `${description.slice(0, MAX_DESCRIPTION - 3)}...` : description, file };
}

// The flat "key: value" subset of YAML that SKILL.md front matter uses,
// with quoted values and indented continuation lines.
function frontMatter(text: string): Record<string, string> {
  const fields: Record<string, string> = {};
  let key: string | undefined;
  for (const line of text.split(/\r?\n/)) {
    const match = /^([A-Za-z_][\w-]*):\s*(.*)$/.exec(line);
    if (match) {
      key = match[1];
      fields[key] = unquote(match[2].replace(/^[>|][-+]?\s*$/, ""));
    } else if (key && /^\s+\S/.test(line)) {
      fields[key] = `${fields[key]} ${line.trim()}`.trim();
    }
  }
  return fields;
}

function unquote(value: string): string {
  const trimmed = value.trim();
  if (trimmed.length >= 2 && (trimmed[0] === "\"" || trimmed[0] === "'") && trimmed.at(-1) === trimmed[0]) {
    return trimmed.slice(1, -1).replace(/\\"/g, "\"");
  }
  return trimmed;
}

export function renderSkillCatalog(skills: Skill[]): string {
  if (!skills.length) return "";
  return [
    "Skills: instructions for specific tasks. Before such a task, load the matching one:",
    'HACKL_TOOL {"name":"read_skill","skill":"NAME"}',
    "A skill may point to further files; read them with \"file\" set to the path it gives.",
    ...skills.map((skill) => `- ${skill.name}: ${skill.description}`),
  ].join("\n");
}

// SKILL.md, or a file the skill refers to. Paths may climb into the folder
// that holds the skills tree, where shared references usually live, but no
// further.
export function readSkill(skills: Skill[], name: string, file?: string, env: NodeJS.ProcessEnv = process.env): ToolResult {
  const skill = skills.find((candidate) => candidate.name === name);
  if (!skill) return { ok: false, content: `No skill named ${name}. Known skills: ${skills.map((s) => s.name).join(", ") || "none"}.` };
  const skillDir = realpath(path.dirname(skill.file));
  const target = realpath(file ? path.resolve(skillDir, file) : skill.file);
  const skillsRoot = path.dirname(skillDir);
  const fence = path.dirname(skillsRoot);
  const config = realpath(configDir(env));
  // Hackl's own config (API key) sits next to a skills folder kept there.
  const inConfig = target.startsWith(config + path.sep) && !target.startsWith(skillsRoot + path.sep);
  if (!target.startsWith(fence + path.sep) || inConfig) return { ok: false, content: `${file} lies outside the skill's folder.` };
  try {
    const text = fs.readFileSync(target, "utf8");
    return { ok: true, content: text.length > MAX_SKILL_CHARS ? `${text.slice(0, MAX_SKILL_CHARS)}\n[cut at ${MAX_SKILL_CHARS} characters]` : text };
  } catch {
    return { ok: false, content: `Cannot read ${file ?? "SKILL.md"} of skill ${name}.` };
  }
}

function realpath(file: string): string {
  try { return fs.realpathSync(file); } catch { return path.resolve(file); }
}
