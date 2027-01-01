# Models

OdooClaw is **model-agnostic**: every layer (chat, vision) talks to an
OpenAI-compatible endpoint. You can use the canonical published models or plug
in any model you want by changing the config.

## Canonical models (HuggingFace)

| Model | Purpose | GGUF (Linux) | MLX (Apple) |
|---|---|---|---|
| `odooclaw-light-1.2b-ft` | Chat + tool calling (LFM2.5-1.2B fine-tuned) | [repo](https://huggingface.co/nicolasramos/odooclaw-light-1.2b-ft) `Q4_K_M` | [repo -mlx](https://huggingface.co/nicolasramos/odooclaw-light-1.2b-ft-mlx) |
| `odooclaw-medium-2.6b-ft` | Chat + tool calling, higher business/finance accuracy (LFM2.5-2.6B fine-tuned) | [repo](https://huggingface.co/nicolasramos/odooclaw-medium-2.6b-ft) `Q4_K_M` | [repo -mlx](https://huggingface.co/nicolasramos/odooclaw-medium-2.6b-ft-mlx) |
| `odooclaw-vision` | Vision / invoice OCR (GLM-OCR) | [repo](https://huggingface.co/nicolasramos/odooclaw-vision) `Q5_K_M` + `mmproj` | [repo -mlx](https://huggingface.co/nicolasramos/odooclaw-vision-mlx) |

### Recommended base family: LFM3

For new local deployments we recommend the **LFM3 family** from Liquid AI as the
base: `LFM3-1.7B` (chat + native tool calling), `LFM3-Omni-2B` (multimodal: text,
image, audio), `LFM3-VL-2B` (vision) and `LFM3-Audio-2B` (speech). Published in
GGUF, MLX and ONNX under the LFM 1.0 license. The canonical fine-tunes above are
currently trained on LFM2.5 / GLM-OCR bases; you can point `model_list` at any
LFM3 served over an OpenAI-compatible endpoint (oMLX, llama.cpp) the same way.

On oMLX, LFM3 reasons by default and can return empty content on short prompts;
send `chat_template_kwargs: {"enable_thinking": false}` for latency-sensitive chat.

### Publishing convention

- **Never create versioned repos**: always overwrite the canonical file (each
  update is an improvement of the previous one).
- Publish **always in all formats**: GGUF, MLX (`-mlx` repo) and Ollama
  (Modelfile).
- Model cards in English with correct YAML frontmatter.
- Rollbacks live locally (`~/models/frozen/`), not on HuggingFace.

## Which model answers

Two keys decide it:

1. `agents.defaults.model_name` selects an alias.
2. `model_list` defines the aliases and where each one lives.

```json
{
  "agents": {
    "defaults": {
      "model_name": "odooclaw-local"
    }
  },
  "model_list": [
    {
      "model_name": "odooclaw-local",
      "model": "local/odooclaw-light-1.2b",
      "api_key": "local",
      "api_base": "http://127.0.0.1:8082/v1"
    },
    {
      "model_name": "gpt-4o",
      "model": "openai/gpt-4o",
      "api_key": "${OPENAI_API_KEY}",
      "api_base": "https://api.openai.com/v1"
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `model_name` | The alias you reference from `agents.defaults.model_name`, `--model` and `bindings`. |
| `model` | `protocol/model-id`. The protocol selects the wire dialect; the rest is the model id the endpoint expects. |
| `api_base` | OpenAI-compatible base URL. For a local server this is the server; for a cloud provider it is the provider's `/v1`. |
| `api_key` | Provider key, or any placeholder for a local server that does not check it. |
| `proxy` | Optional HTTP proxy for that model. |

Two entries with the **same** `model_name` are not a mistake: the gateway picks
between them in round-robin, which is how you load-balance two keys or two
identical servers.

The legacy top-level `providers` block still loads: if `model_list` is empty,
it is converted into `model_list` at startup. New deployments should write
`model_list` directly.

## How to change models

### Option A: change the config (persistent)

1. Add the new entry to `model_list`, or edit the existing one.
2. Point `agents.defaults.model_name` at the alias you want.
3. Restart the gateway. There is no hot reload.
4. Verify:

```bash
odooclaw status                      # prints the effective default model
odooclaw agent -m "hola"             # a real turn through that model
curl -s <api_base>/models            # what the endpoint actually exposes
```

To change the model for one agent only, give that agent its own `model_name` in
`agents.list`; to change it for one channel or peer, route with `bindings`
(see [multi-agent.md](multi-agent.md)).

### Option B: serve a different model on the same port

Keep the config untouched and replace the model behind the endpoint:

```bash
# Linux: swap the chat model (any GGUF)
llama-server -m /path/to/your-model-Q4_K_M.gguf --port 8082 ...

# macOS: swap the chat model (any MLX snapshot)
omlx serve --model /path/to/your-model-mlx --port 8082
```

The alias in `model_list` still points at `http://127.0.0.1:8082/v1`, so the
gateway does not need a restart, only the model server does.

### Test one model without changing the default

```bash
odooclaw agent -m "hola" --model <alias>
```

## Vision model (invoice and document OCR)

The vision model is **not** a field in the chat `model_list`. It belongs to the
`ocr-invoice` MCP server, which reads documents and answers with structured
extraction. Configure it in that server's environment:

```json
{
  "tools": {
    "mcp": {
      "servers": {
        "ocr-invoice": {
          "enabled": true,
          "command": "python3",
          "args": ["/path/to/workspace/skills/ocr-invoice/server.py"],
          "env": {
            "VISION_API_BASE": "http://127.0.0.1:8093/v1",
            "VISION_MODEL": "odooclaw-vision",
            "OPENAI_API_KEY": "local"
          }
        }
      }
    }
  }
}
```

- `VISION_API_BASE` / `VISION_MODEL` are the generic names. The pipeline also
  accepts `OCR_PIPELINE_VISION_URL` / `OCR_PIPELINE_VISION_MODEL`, which take
  precedence when both are set.
- Defaults when nothing is set: `http://127.0.0.1:8093/v1` and
  `odooclaw-vision` (the model the local installer writes).
- Any vision model served over an OpenAI-compatible API works: another GGUF VLM
  with `mmproj`, an MLX VLM, or a cloud model. The pipeline is agnostic by
  design: see [ocr-vendor-bill-skill.md](ocr-vendor-bill-skill.md).
- Restart the gateway after changing these variables; the MCP server is a child
  process and inherits its environment at start.
- Changing only the vision model does not affect chat, and vice versa.

## Speech-to-text (TinyASR)

Voice-note transcription is **not** a chat model either: it belongs to the
`whisper-stt` MCP server, which since NRA-6983 uses **TinyASR** as its local
engine. The engine is a small Rust sidecar (`odooclaw-tinyasr`, shipped inside
the Docker image, statically linked against
[tinyasr](https://github.com/dkaraush/tinyasr)) — not a HuggingFace checkpoint
you serve over an OpenAI-compatible API.

| Knob | Value |
|---|---|
| Model files | `/models/tinyasr`: `en-es-it-pt.tzf` + `silero_vad.onnx` (+ optional `tinypar.tpar`), ~35 MB total |
| Env var | `TINYASR_MODELS_DIR` in the `whisper-stt` server env (installers write `/models/tinyasr`) |
| Language | Fixed per recognition (`--lang`, default `es`); the multilingual pack covers en/es/it/pt and the engine never guesses |
| Source | https://huggingface.co/TelegramMessenger/TinyASR (weights Apache-2.0, trained on YODAS 3 — see the repo `NOTICE`) |
| Fallback | whisper CLI (local) then whisper API; `whisper-list-methods` shows the state of each |
| Verify | `odooclaw-tinyasr --check --models-dir /models/tinyasr` |
| Skip | `install_doodba.sh --no-stt`, `setup-local.sh --skip-stt`, `install-local-ai.sh --skip-stt` |

## Fine-tuning your own

- **Tool-calling model** (light): fine-tune with [Soup](https://trysoup.dev)
  (MLX LoRA backend). Gate before deploy: `bench_conversacion_real.py ≥ 17/20`.
- **Vision model**: any VLM works via the OpenAI-compatible vision endpoint
  (GLM-OCR, PaddleOCR-VL, Qwen-VL, cloud models...). The pipeline is agnostic
  by design: see [../workspace/skills/ocr-invoice/README.md](../workspace/skills/ocr-invoice/README.md).

## Acceleration (NRA-541)

On Linux (llama.cpp), n-gram speculative decoding is benchmarked at **+49%** on
long generation with `n-max=16` (21.9 vs 14.7 tok/s, N100):

```bash
--spec-type ngram-mod --spec-ngram-mod-n-min 4 \
--spec-ngram-mod-n-max 16 --spec-ngram-mod-n-match 24
```

- MTP: not applicable (LFM architecture is `lfm2`, no qwen3-style draft).
- Engram: Cactus ecosystem only, not available in llama.cpp.
- Apple: MLX has its own optimizations; no llama.cpp on Apple Silicon.

## Troubleshooting

- **`model "X" not found in model_list or providers`**: `model_name` in
  `agents.defaults` does not match any alias in `model_list`.
- **`Invalid model name` from the server**: the alias resolves, but the `model`
  id after the slash is not what the endpoint exposes. Check
  `curl <api_base>/models`.
- **Answers ignore tools or invent them**: the model does not support native
  tool calling. Use a tool-calling fine-tune, or set
  `prompt_tools_in_text` explicitly for models that need tools in the prompt.
- **Vision returns empty**: verify `--mmproj` is set for the GGUF vision model,
  the vision server is listening on 8093, and `VISION_MODEL` matches the id the
  endpoint exposes.
- **Slow on Linux**: confirm the n-gram flags are present (see above).
- **Apple**: use the `-mlx` repos, not GGUF, and never llama.cpp on Apple
  Silicon.
