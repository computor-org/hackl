import esbuild from "esbuild";

// Bundle the extension into one dist/extension.js. The agent, autocomplete and
// engine run in the hackl binary; `vscode` is provided by the host.
await esbuild.build({
  entryPoints: ["src/extension.ts"],
  outfile: "dist/extension.js",
  bundle: true,
  platform: "node",
  format: "cjs",
  target: "node20",
  external: ["vscode"],
  logLevel: "info",
});
