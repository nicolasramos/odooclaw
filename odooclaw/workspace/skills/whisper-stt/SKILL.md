---
name: whisper-stt
description: Speech-to-Text transcription using Whisper. Transcribes voice messages from Odoo attachments to text. Local backend is faster-whisper (CTranslate2, CPU, no API key) with an OpenAI-compatible API fallback. Use when user sends a voice note or audio attachment.

metadata: {"openclaw": {"emoji": "🎤", "requires": {"env": ["ODOO_URL", "ODOO_DB", "ODOO_USERNAME", "ODOO_PASSWORD"]}}, "homepage": "https://github.com/nicolasramos/odooclaw"}
---

# Whisper STT Skill

## Overview

This skill transcribes voice messages from Odoo attachments to text. Two
backends, selected by `STT_PROVIDER`:

1. **faster-whisper** (local, default) — CTranslate2 on CPU with `int8`
   quantization. No API key, no cloud. Model `small` by default.
2. **Whisper API** (OpenAI-compatible) — used when `STT_PROVIDER=openai`, or
   as a fallback when `STT_PROVIDER=auto` and the local backend is missing or
   fails.

The legacy `whisper` CLI backend still exists for hosts that already have it
installed (`STT_LOCAL_BACKEND=cli`); it needs `openai-whisper` (torch) plus
system `ffmpeg` and is NOT the default route.

**Honest failure (NRA-6364):** a transcription only reports `success: true`
when it carries text. Empty or broken audio answers `success: false` with the
reason — the gateway turns that into an explicit notice to the user instead of
an unrelated default message.

## Quick Reference

| Use Case | Tool |
|----------|------|
| Transcribe voice note | `whisper-transcribe` |
| Check available methods | `whisper-list-methods` |

## Tools

### whisper-transcribe

Transcribes an audio attachment from Odoo.

**Parameters:**
- `attachment_id` (required): The Odoo ir.attachment ID to transcribe

**Returns (success):**
```json
{
  "success": true,
  "text": "Hola, me gustaría saber el estado del pedido S00001",
  "language": "es",
  "method": "faster_whisper_local",
  "message": "Transcription complete. Use this text as the user's message."
}
```

`method` is one of `faster_whisper_local`, `whisper_cli_local` or
`whisper_api` — it always declares which backend actually produced the text.
Under `STT_PROVIDER=auto` a cloud answer may carry
`"fallback_from_local": "<why local lost>"`.

**Returns (failure):**
```json
{
  "success": false,
  "message": "faster-whisper backend not installed. Install it with: pip install faster-whisper 'av<14' ...",
  "method": ""
}
```

with the MCP `isError` flag set. Never `text: ""` with `success: true`.

### whisper-list-methods

Reports the real state of every backend: whether faster-whisper is installed,
which local backend is active, the configured model, compute type, thread cap
and cache directory.

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `ODOO_URL` | — | Odoo server URL (required) |
| `ODOO_DB` | — | Odoo database name (required) |
| `ODOO_USERNAME` | — | Odoo username (required) |
| `ODOO_PASSWORD` | — | Odoo password or API key (required) |
| `STT_PROVIDER` | `auto` | `local` \| `openai` \| `auto` (local first, API fallback) |
| `STT_API_KEY` | — | API key; falls back to `OPENAI_API_KEY` |
| `STT_API_BASE` | `OPENAI_API_BASE` or `https://api.openai.com/v1` | OpenAI-compatible base URL |
| `STT_OPENAI_MODEL` | `whisper-1` | Model name the API endpoint exposes |
| `STT_LOCAL_BACKEND` | `faster` | `faster` (faster-whisper) \| `cli` (legacy whisper CLI) |
| `STT_LOCAL_MODEL` | `small` | faster-whisper model name (`tiny`/`base`/`small`/`medium`…) |
| `STT_LOCAL_COMPUTE_TYPE` | `int8` | CTranslate2 compute type (`int8`, `float16`, `float32`…) |
| `STT_LOCAL_CPU_THREADS` | `0` | Thread cap for transcription (0 = CTranslate2 default). Set 4 on hosts shared with Odoo/PostgreSQL |
| `STT_LOCAL_LANGUAGE` | `es` | Transcription language; empty = auto-detect |
| `STT_LOCAL_MODEL_DIR` | `~/.cache/odooclaw/whisper` | Model cache directory (copy it for offline hosts) |
| `STT_LOCAL_WARMUP` | unset | `1` = load the model at server start instead of first use |

## Resource consumption (measured order of magnitude)

- **Download (first use only):** the `small` model is ~461 MB from
  HuggingFace into `STT_LOCAL_MODEL_DIR`. `base` ~145 MB, `tiny` ~75 MB.
- **RAM:** roughly ~1 GB while transcribing with `small` + `int8` on CPU
  (weights + activations); the model stays resident once loaded (one load per
  process, then cached).
- **CPU:** a 10-second Spanish clip takes a few seconds on 4 threads of a
  modern x86_64 CPU. Cap threads with `STT_LOCAL_CPU_THREADS` when the host
  also runs Odoo/PostgreSQL.
- **Latency:** the first transcription in a process pays the model load
  (1–3 s warm, more on a cold cache); subsequent ones reuse the cached model.
  Set `STT_LOCAL_WARMUP=1` to move that cost to server start.

## Configuration

### Local only (no API key)

```yaml
environment:
  - STT_PROVIDER=local
```

Install the backend in the gateway's Python environment (the Docker image
already does):

```bash
pip install faster-whisper "av<14"
```

> PyAV 14+ removed the `metadata_errors` kwarg faster-whisper's decoder uses;
> with av ≥ 14 installed, every transcription fails at decode time. The pin
> `av<14` is required until faster-whisper fixes its dependency bound.

### API only

```yaml
environment:
  - STT_PROVIDER=openai
  - STT_API_BASE=https://api.openai.com/v1
  - STT_API_KEY=sk-...
  - STT_OPENAI_MODEL=whisper-1
```

### Both (recommended): `STT_PROVIDER=auto`

1. faster-whisper is tried first (free, local)
2. If it fails or the package is missing, the API is used and the payload
   records `method: whisper_api` plus `fallback_from_local`

### Weak hosts

```yaml
environment:
  - STT_LOCAL_MODEL=tiny        # or base
  - STT_LOCAL_CPU_THREADS=2
```

### Offline hosts

Pre-copy `STT_LOCAL_MODEL_DIR` (default `~/.cache/odooclaw/whisper`) from a
machine that already downloaded the model; faster-whisper never touches the
network when the cache is populated.

## Supported Audio Formats

Anything the container's ffmpeg/PyAV stack decodes: MP3, MP4/M4A, WAV, OGG,
WebM, FLAC.

## Limitations

- **Model default:** `small` (not `tiny`) — the accuracy/latency trade-off
  that works for Spanish. `tiny` is faster but visibly worse on accents.
- **Audio length:** no hard limit, but transcription time grows with audio
  length; very long notes may hit the gateway's tool timeout.
- **API cost:** Whisper API costs ~$0.006/minute (as of 2024).

## Best Practices

1. **Check for voice first**: the gateway routes voice notes deterministically
   (marker `🎤 [Nota de voz: ...]`); you rarely need to call this tool yourself
2. **Confirm transcription**: the gateway shows the user the text it worked from
3. **Handle errors honestly**: on `success: false` tell the user the note could
   not be transcribed (with the reason) and ask them to resend or type — never
   answer as if the audio had been heard
4. **Language**: `STT_LOCAL_LANGUAGE=es` by default; empty means auto-detect

## Tests

- Unit (default CI job, no model download): `tests/test_local_backend.py`
- Integration (real model, run by hand on lab/VPS):
  `STT_LOCAL_INTEGRATION=1 python3 -m pytest tests/test_integration_local.py -q`
  — needs `pip install faster-whisper "av<14"` and downloads the model on a cold cache.