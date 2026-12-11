# Strata setup

[Strata](https://github.com/Niko1221/Strata) runs large mixture-of-experts
models such as Qwen3.8-Flash-Next and Qwen4 35B-A3B on consumer GPUs (RTX 20 to
50 series, recent AMD Radeon, Apple Silicon). It keeps experts and n-gram tables
partly in RAM or on the SSD.

Hackl finds a Strata server on its default port 8095. Strata serves only chat
routes (`/v1/chat/completions`, `/v1/messages`, `/v1/responses`), so chat,
edits, agent work and review work, but inline autocomplete needs a second,
small FIM server:

```sh
llama-server -hf ggml-org/Qwen2.5-Coder-1.5B-Q8_0-GGUF --port 8084
```

```jsonc
{
  "hackl.endpoint": "http://127.0.0.1:8095/v1",
  "hackl.autocomplete.endpoint": "http://127.0.0.1:8084/v1"
}
```

Without the second server, the autocomplete status item turns to a warning that
names this setting.
