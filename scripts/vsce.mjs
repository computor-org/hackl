import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { releaseChannel, rootVersion } from "./release-channel.mjs";

const SCRIPT_PATH = fileURLToPath(import.meta.url);
const REPO_ROOT = path.resolve(path.dirname(SCRIPT_PATH), "..");

// One publish per platform VSIX that scripts/package-vsix.mjs made.
export function vsceArgs(packagePath, version, useAzureCredential = false) {
  const args = ["--no-install", "vsce", "publish", "--packagePath", packagePath, "--no-dependencies", "--allow-star-activation"];
  if (releaseChannel(version) === "pre-release") args.push("--pre-release");
  if (useAzureCredential) args.push("--azure-credential");
  return args;
}

export function publishAll(root = REPO_ROOT) {
  const version = rootVersion(root);
  const dir = path.join(root, "release");
  const packages = fs.existsSync(dir) ? fs.readdirSync(dir).filter((name) => name.startsWith(`hackl-${version}-`) && name.endsWith(".vsix")) : [];
  if (!packages.length) throw new Error(`no hackl-${version}-*.vsix in ${dir}; run npm run package:vsix or download the release assets there`);
  const command = process.platform === "win32" ? "npx.cmd" : "npx";
  for (const name of packages) {
    const result = spawnSync(command, vsceArgs(path.join(dir, name), version, !process.env.VSCE_PAT), {
      cwd: path.join(root, "packages", "vscode"),
      env: process.env,
      stdio: "inherit",
    });
    if (result.error) throw result.error;
    if (result.status !== 0) process.exit(result.status ?? 1);
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === SCRIPT_PATH && process.argv[2] === "publish") {
  publishAll();
}
