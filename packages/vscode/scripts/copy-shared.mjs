#!/usr/bin/env node
// The chat renders answers with the web UI's markdown module, so both UIs
// share one source; media/shared is a build copy and not committed.
import { copyFileSync, mkdirSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const web = path.resolve(here, "..", "..", "..", "web");
const dest = path.resolve(here, "..", "media", "shared");
mkdirSync(dest, { recursive: true });
for (const file of ["markdown.js", "markdown.css"]) {
  copyFileSync(path.join(web, file), path.join(dest, file));
}
