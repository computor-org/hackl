# Third-Party Notices

Hackl is MIT licensed. See [`LICENSE`](LICENSE).

This file records third-party material distributed with Hackl and the
provenance of the project. It is the canonical notice for the monorepo. The
VS Code extension ships its own copy at
[`packages/vscode/THIRD_PARTY.md`](packages/vscode/THIRD_PARTY.md) so the VSIX
is self-contained.

## Provenance

Hackl is not a fork of `ggml-org/llama.vscode`.

The initial design was informed by public inspection of `ggml-org/llama.vscode`
(MIT), especially its VS Code local-LLM extension surface, `/infill` support,
and OpenAI-compatible endpoint handling. The autocomplete rules (blocks after
an opener, a stable prompt head, typing through a shown suggestion, snippets of
similar files) follow practice also seen in Continue, Tabby, twinny and the
public analysis of GitHub Copilot. No source code has been copied from
`llama.vscode`. If a future commit copies or closely adapts code, record the
copied files, the upstream commit, the copyright notice, and the MIT license
text here and in the copied file's header.

## Bundled runtime dependencies

The `hackl` program is built from Go's standard library alone (BSD-3-Clause,
Copyright (c) 2009 The Go Authors), and its binaries include the Go runtime. It
embeds the web UI in `web/`, which loads these files from `web/vendor`, shipped
unchanged as the packages publish them:

| Package | Version | License | Copyright |
| --- | --- | --- | --- |
| `markdown-it` (browser build, which inlines `linkify-it`, `mdurl`, `uc.micro`, `punycode.js` and `entities`) | 15.0.3 | MIT; `entities` BSD-2-Clause | Copyright (c) 2014 Vitaly Puzrin, Alex Kocharin; `entities` Copyright (c) Felix Böhm |
| `katex` | 0.19.0 | MIT | Copyright (c) 2013-2020 Khan Academy and other contributors |

Their license texts ship in `web/vendor/LICENSES.txt` and are reproduced under
[License texts](#license-texts). The VS Code extension (`packages/vscode/dist/extension.js`)
is an esbuild bundle of its own code with no third-party runtime package, and
its VSIX carries the `hackl` binary for its platform.

## Managed llama.cpp engine (downloaded on request, not bundled)

`hackl serve` or an automatic client session can download a llama.cpp prebuilt release from `ggml-org/llama.cpp`
(MIT) for the host platform, pinned by tag and verified against an in-repo
sha256 table. The binary is cached under the user's home, not bundled into any
hackl artifact, so it is not redistributed by hackl. Model weights (GGUF) are
downloaded from Hugging Face at the user's request and carry their own licenses
(e.g. Apache-2.0 for Qwen and gpt-oss, the Gemma license for Gemma); hackl does
not redistribute them. The launch defaults derive from the maintainer's own
infrastructure conventions.

## Bundled webview assets (VS Code extension only)

The VSIX bundles these assets for the chat webview. They load from the
extension package, not a network CDN. License files ship at
`packages/vscode/media/vendor/licenses/<asset>/`.

### markdown-it

- Version: 15.0.3
- Source: https://github.com/markdown-it/markdown-it
- License: MIT
- Copyright (c) 2014 Vitaly Puzrin, Alex Kocharin
- Changes: none

### KaTeX

- Version: 0.19.0
- Source: https://github.com/KaTeX/KaTeX
- License: MIT
- Copyright (c) 2013-2020 Khan Academy and other contributors
- Changes: none

### VS Code Codicons

- Version: 0.0.45
- Source: https://github.com/microsoft/vscode-codicons
- License: icon and font assets under CC BY 4.0; package code under MIT
- Codicons by Microsoft Corporation
- Changes: none

Regenerated from the locked packages with `npm ci && npm run sync:vendor -w hackl`;
`packages/vscode/tests/vendorSync.test.cjs` checks the committed copies.

## Development tooling

These tools build, test, and package Hackl. They are not bundled into the
`hackl` program or the VSIX.

- Go toolchain, BSD-3-Clause
- `esbuild`, MIT
- `typescript`, Apache-2.0
- `@types/node`, `@types/vscode`, MIT
- `@vscode/vsce`, `@vscode/test-electron`, MIT
- `@playwright/test` 1.60.0, Apache-2.0 (webview UI smoke testing)
- `katex`, `markdown-it`, `@vscode/codicons` (also vendored into the VSIX, above)

## License texts

### MIT License

Applies to Hackl and to the MIT-licensed packages listed above. The copyright
holder of each package is named in the table; the permission and warranty terms
are identical.

```text
Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

### BSD-2-Clause License

Applies to `entities` (Copyright (c) Felix Böhm).

```text
Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are met:

    1. Redistributions of source code must retain the above copyright notice,
       this list of conditions and the following disclaimer.

    2. Redistributions in binary form must reproduce the above copyright
       notice, this list of conditions and the following disclaimer in the
       documentation and/or other materials provided with the distribution.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS"
AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE
IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE LIABLE
FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL
DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER
CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY,
OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

### Apache-2.0

`typescript` and `@playwright/test` are licensed under Apache-2.0, a
development-only dependency not redistributed in the bundles. Full text:
https://www.apache.org/licenses/LICENSE-2.0

### BSD-3-Clause License (Go)

The `hackl` binary contains the Go runtime and standard library.

```text
Copyright 2009 The Go Authors.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

   * Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.
   * Redistributions in binary form must reproduce the above
copyright notice, this list of conditions and the following disclaimer
in the documentation and/or other materials provided with the
distribution.
   * Neither the name of Google LLC nor the names of its
contributors may be used to endorse or promote products derived from
this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```
