#!/usr/bin/env node

import { resolve } from "node:path";
import { execFileSync } from "node:child_process";
import { runTests } from "@vscode/test-electron";

// The extension runs the hackl binary it ships; build it where the VSIX has it.
execFileSync("go", ["build", "-o", resolve("bin", process.platform === "win32" ? "hackl.exe" : "hackl"), "./cmd/hackl"], { cwd: resolve("../.."), stdio: "inherit" });

process.env.HACKL_TEST_DISABLE_ENGINE = "1";

await runTests({
  extensionDevelopmentPath: resolve("."),
  extensionTestsPath: resolve("tests/vscode-smoke.cjs"),
  launchArgs: ["--disable-workspace-trust"],
});
