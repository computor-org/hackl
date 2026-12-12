// Builds the hackl binary for every platform the Marketplace serves and packs
// one VSIX per platform with that binary in bin/, plus the standalone binaries
// for the GitHub release. Usage: node scripts/package-vsix.mjs [target ...]
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { releaseChannel, rootVersion } from "./release-channel.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const EXTENSION = path.join(ROOT, "packages", "vscode");

// VS Code target, then Go's GOOS and GOARCH.
export const TARGETS = [
  ["linux-x64", "linux", "amd64"],
  ["linux-arm64", "linux", "arm64"],
  ["darwin-x64", "darwin", "amd64"],
  ["darwin-arm64", "darwin", "arm64"],
  ["win32-x64", "windows", "amd64"],
  ["win32-arm64", "windows", "arm64"],
];

export function buildBinary(goos, goarch, out, version) {
  execFileSync("go", ["build", "-trimpath", "-ldflags", `-s -w -X github.com/computor-org/hackl/internal/app.Version=${version}`, "-o", out, "./cmd/hackl"], {
    cwd: ROOT,
    env: { ...process.env, GOOS: goos, GOARCH: goarch, CGO_ENABLED: "0" },
    stdio: "inherit",
  });
}

function main() {
  const version = rootVersion(ROOT);
  const wanted = process.argv.slice(2);
  const targets = wanted.length ? TARGETS.filter(([target]) => wanted.includes(target)) : TARGETS;
  const npx = process.platform === "win32" ? "npx.cmd" : "npx";
  execFileSync(npx, ["--no-install", "tsc", "-p", "."], { cwd: EXTENSION, stdio: "inherit" });
  execFileSync("node", ["esbuild.mjs"], { cwd: EXTENSION, stdio: "inherit" });
  const out = path.join(ROOT, "release");
  fs.mkdirSync(out, { recursive: true });
  for (const [target, goos, goarch] of targets) {
    const exe = goos === "windows" ? ".exe" : "";
    fs.rmSync(path.join(EXTENSION, "bin"), { recursive: true, force: true });
    const binary = path.join(EXTENSION, "bin", `hackl${exe}`);
    buildBinary(goos, goarch, binary, version);
    fs.copyFileSync(binary, path.join(out, `hackl-${version}-${goos}-${goarch}${exe}`));
    const vsix = path.join(out, `hackl-${version}-${target}.vsix`);
    const args = ["--no-install", "vsce", "package", "--target", target, "--out", vsix, "--no-dependencies", "--allow-star-activation"];
    if (releaseChannel(version) === "pre-release") args.push("--pre-release");
    execFileSync(npx, args, { cwd: EXTENSION, stdio: "inherit" });
  }
  fs.rmSync(path.join(EXTENSION, "bin"), { recursive: true, force: true });
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main();
