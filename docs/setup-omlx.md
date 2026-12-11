# oMLX setup

[oMLX](https://github.com/jundot/omlx) serves MLX models on Apple Silicon. For
mixture-of-experts models such as Qwen4 35B-A3B it usually decodes faster than
llama.cpp on Metal. It answers chat, agent work and, through `/v1/completions`,
Hackl's inline autocomplete.

```sh
brew install jundot/omlx/omlx
```

## Managed by Hackl

```sh
hackl serve --runtime omlx            # recommended MLX model for this Mac
hackl models --runtime omlx           # MLX catalog and installed models
hackl models install qwen3.5-9b-q4 --runtime omlx
```

To make oMLX the default, also for VS Code, set the runtime in
`~/.config/hackl/config.json`:

```json
{ "engine": { "runtime": "omlx" } }
```

Hackl downloads the MLX build into `~/.cache/hackl/mlx/<alias>/<alias>` and runs
`omlx serve --model-dir ~/.cache/hackl/mlx/<alias> --no-hf-cache`, so the server
lists exactly one model under the catalog alias. `OMLX_BIN` points Hackl at an
`omlx` outside `PATH`, `HACKL_MLX_ROOT` moves the model folder.

For Qwen4 35B-A3B, oMLX moves the n-gram table to the SSD by itself when the
model would not fit in memory otherwise.

## Your own oMLX

A running oMLX on its default port 8000 is found without configuration. If it
requires an API key, set it with **Hackl: Set API Key** and the endpoint with
**Hackl: Configure Primary Endpoint and Model**.
