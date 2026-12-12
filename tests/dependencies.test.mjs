import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";

// Hackl ships no third-party runtime package. Build and test tools are fixed
// here, so a new one is a deliberate change to this list. markdown-it, KaTeX
// and the codicons are bundled into the chat UI at build time.
const DEV_TOOLS = new Set([
  "@playwright/test", "@types/node", "@types/vscode", "@vscode/codicons", "@vscode/test-electron",
  "@vscode/vsce", "esbuild", "katex", "markdown-it", "typescript",
]);

const root = path.resolve(import.meta.dirname, "..");
const manifests = ["package.json", ...fs.readdirSync(path.join(root, "packages")).map((name) => `packages/${name}/package.json`)]
  .filter((file) => fs.existsSync(path.join(root, file)));

test("runtime dependencies are Hackl's own packages only", () => {
  for (const file of manifests) {
    const manifest = JSON.parse(fs.readFileSync(path.join(root, file), "utf8"));
    for (const field of ["dependencies", "optionalDependencies", "peerDependencies"]) {
      const foreign = Object.keys(manifest[field] ?? {}).filter((name) => !name.startsWith("@hackl/"));
      assert.deepEqual(foreign, [], `${file} ${field}`);
    }
  }
});

test("development dependencies stay on the fixed tool list", () => {
  for (const file of manifests) {
    const manifest = JSON.parse(fs.readFileSync(path.join(root, file), "utf8"));
    const extra = Object.keys(manifest.devDependencies ?? {}).filter((name) => !name.startsWith("@hackl/") && !DEV_TOOLS.has(name));
    assert.deepEqual(extra, [], `${file} devDependencies`);
  }
});
