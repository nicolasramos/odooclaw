# Voice Features (STT & TTS)

OdooClaw supports **voice messages** in both directions through two new MCP skills:

## Overview

| Feature | Skill | Description |
|---------|-------|-------------|
| **STT** (Speech-to-Text) | `whisper-stt` | Transcribes voice notes from Odoo (TinyASR local engine; whisper CLI/API as fallback) |
| **TTS** (Text-to-Speech) | `local-tts` | Generates voice responses locally on CPU (NeuTTS Mini 1, no internet) |
| **TTS, cloud** (optional) | `edge-tts` | Microsoft Edge voices; the installer leaves it disabled |

---

## Receiving Voice Messages (STT)

### How It Works

1. User sends a voice note in Odoo Discuss
2. The webhook detects `voice_attachments` in the payload
3. OdooClaw downloads the audio from Odoo
4. `whisper-stt` skill transcribes the audio to text
5. LLM processes the transcribed text and generates a response

### Webhook Payload

When a voice message is received, the webhook includes:

```json
{
  "message_id": 100,
  "model": "discuss.channel",
  "res_id": 5,
  "author_id": 3,
  "author_name": "John Doe",
  "body": "\n🎤 [Nota de voz: voice_20240315.mp3 (ID: 123)]\n",
  "is_dm": true,
  "voice_attachments": [
    {
      "id": 123,
      "name": "voice_20240315.mp3",
      "mimetype": "audio/mp4"
    }
  ],
  "attachments": []
}
```

### Transcription Methods

Provider selection is controlled with `STT_PROVIDER`:

- `local`: force local transcription only (TinyASR first, whisper CLI as fallback)
- `openai`: force API transcription only (OpenAI or OpenAI-compatible)
- `auto` (default): local first, fallback to API

#### 1. TinyASR (local sidecar — PRIORITY)

The default local engine since NRA-6983: a small Rust sidecar binary
(`odooclaw-tinyasr`, shipped inside the Docker image) statically linked against
[tinyasr](https://github.com/dkaraush/tinyasr). It transcribes on CPU with no
Python dependency and no API key.

- **No API key required**; runs locally on CPU, free and unlimited
- Spanish-first multilingual pack (`en-es-it-pt`); the language is fixed per
  recognition (`--lang`, default `es`) — the engine never guesses
- Model files (~35 MB) live in `/models/tinyasr` inside the container
  (`TINYASR_MODELS_DIR` in the `whisper-stt` env; the installers download and
  sha256-verify them)
- Audio is converted with ffmpeg to 16 kHz mono and fed in 3-second chunks;
  output is plain text or JSON with word timestamps (`--format json`)
- `whisper-list-methods` reports a `tinyasr` entry (binary path, models dir,
  missing files) so you can see why the engine is or is not available
- Attribution: the engine [tinyasr](https://github.com/dkaraush/tinyasr) is
  Apache-2.0; the weights (TelegramMessenger/TinyASR, Apache-2.0) were trained
  on **YODAS v3 (CC BY 3.0)**, a corpus of Creative Commons-licensed YouTube
  audio; the voice activity detector is Silero VAD (MIT). Full text in the
  repository `NOTICE`

```bash
# Verify the engine and the models inside the gateway container. The stack
# file (prod.yaml, or devel.yaml on a dev stack) defines the `odoo` service
# that odooclaw.yaml depends on — odooclaw.yaml alone fails to load;
# --no-deps keeps odoo/redis from starting for a one-shot check:
docker compose -f prod.yaml -f odooclaw.yaml run --rm --no-deps odooclaw \
  odooclaw-tinyasr --check --models-dir /models/tinyasr
```

The installers can skip the download (`install_doodba.sh --no-stt`,
`setup-local.sh --skip-stt`, `install-local-ai.sh --skip-stt`); voice notes
then keep using the whisper CLI fallback.

#### 2. Whisper CLI (local fallback)

Used when TinyASR is unavailable (binary or models missing) or returns an
empty transcript; the concrete reason is logged to the server's stderr.

- **No API key required**
- Runs locally on CPU via the `whisper` command (openai-whisper package)
- The Docker image installs it by default; build with
  `--build-arg INSTALL_WHISPER_FALLBACK=0` to leave it out (TinyASR only)

#### 3. Whisper API (OpenAI / OpenAI-compatible)

Used when `STT_PROVIDER=openai`, or as fallback when `STT_PROVIDER=auto` and
both local engines fail.

- **Requires `STT_API_KEY` or `OPENAI_API_KEY`**
- More accurate transcription
- Costs ~$0.006/minute

```yaml
environment:
  - STT_PROVIDER=openai
  - STT_API_BASE=https://api.openai.com/v1
  - STT_API_KEY=sk-...
  - STT_OPENAI_MODEL=whisper-1
```

---

## Sending Voice Responses (TTS)

### Local TTS (default): NeuTTS Mini 1 on CPU

The installers (`install_doodba.sh`, `install_native.sh` follow-up) download the
NeuTTS Mini 1 weights (~122 MB) into `odooclaw/models/neutts-mini-1`, mount
them at `/models` in the gateway container and enable the `local-tts` MCP
server with voice `lucia` (Spanish). Nothing leaves the server: no API key, no
internet, no per-character cost.

| Knob | Value |
|------|-------|
| MCP server | `local-tts` (`local-tts-mcp.py`) |
| Tools | `tts-synthesize`, `tts-list-voices` |
| Default voice | `lucia` (`TTS_DEFAULT_VOICE`); 22 built-in voices, 9 languages |
| Model files | `/models/neutts-mini-1`: backbone + decoder GGUF (the voice encoder is only needed to clone a voice) |
| Audio | WAV 24 kHz from the model, MP3 with ffmpeg, uploaded as `ir.attachment` + `discuss.voice.metadata` |
| Long text | Split into <=300-character chunks automatically (the engine caps a call at 30 s of audio) |
| Telemetry | Off: `NEUTTS_TELEMETRY=0`, `DO_NOT_TRACK=1`, `telemetry=False` |
| Licence | NeuTTS Open License 1.1: commercial use free below 1,000,000 USD annual revenue |
| Skip it | `install_doodba.sh --no-tts` keeps the cloud `edge-tts` enabled instead |
| Weights mirror | https://huggingface.co/nicolasramos/odooclaw-tts-mini-1 (files verified against upstream SHA256SUMS) |

How it works:

1. User asks for voice output ("read this aloud", "voice response", "mándame un audio")
2. LLM uses the `local-tts` skill (`tts-synthesize`)
3. Audio is uploaded to Odoo as `ir.attachment`
4. Voice metadata (`discuss.voice.metadata`) is created
5. Bot responds with a playable voice note

### Cloud TTS (optional): edge-tts

`edge-tts` is still shipped and can be re-enabled in `config.json` by setting
its `enabled` flag back to `true`. It needs internet access to Microsoft's
service.

### Available Voices

| Voice ID | Language | Description |
|----------|----------|-------------|
| `es-ES-ElenaNeural` | Spanish (Spain) | Female |
| `es-MX-DaliaNeural` | Spanish (Mexico) | Female |
| `es-AR-TomasNeural` | Spanish (Argentina) | Male |
| `en-US-JennyNeural` | English (US) | Female |
| `en-US-GuyNeural` | English (US) | Male |
| `en-GB-SoniaNeural` | English (UK) | Female |
| `en-GB-RyanNeural` | English (UK) | Male |
| `fr-FR-DeniseNeural` | French | Female |
| `fr-FR-HenriNeural` | French | Male |
| `de-DE-KatjaNeural` | German | Female |
| `de-DE-ConradNeural` | German | Male |
| `it-IT-ElsaNeural` | Italian | Female |
| `it-IT-DiegoNeural` | Italian | Male |
| `pt-BR-FranciscaNeural` | Portuguese (Brazil) | Female |
| `pt-BR-AntonioNeural` | Portuguese (Brazil) | Male |
| `zh-CN-XiaoxiaoNeural` | Chinese (Mandarin) | Female |
| `zh-CN-YunyangNeural` | Chinese (Mandarin) | Male |
| `ja-JP-NanamiNeural` | Japanese | Female |
| `ja-JP-KeitaNeural` | Japanese | Male |

**Default voice:** `es-ES-ElenaNeural`

### Using TTS

The LLM automatically calls the voice tool of the enabled TTS server when the
user asks for "voice response", "read this aloud", or any request for audio
output. With the default install the tool is `tts-synthesize` (`local-tts`);
with `edge-tts` enabled it is `edge-tts-synthesize`.

### Voice note delivery

The local TTS tool creates the `ir.attachment` with its `discuss.voice.metadata`
and, when `model` and `res_id` are passed (`discuss.channel`, channel id),
posts the message itself. `voice_ids` must NOT be sent to `message_post`: Odoo
18 rejects it; the player comes from the metadata linked to the attachment.

### Odoo side wiring (bot <-> gateway)

The bot module and the gateway share two secrets. Both must match on each side
or the conversation silently dies with 401/403:

| Odoo system parameter (`ir.config_parameter`) | Gateway setting |
|-----------------------------------------------|-----------------|
| `odooclaw.webhook_url` (`http://odooclaw:18790/webhook/odoo`) | fixed path, no change |
| `odooclaw.webhook_token` | `channels.odoo.webhook_token` / `ODOOCLAW_CHANNELS_ODOO_WEBHOOK_TOKEN` |
| `odooclaw.reply_token` | `ODOOCLAW_REPLY_TOKEN` in the gateway env |

`install_doodba.sh` (1.3.2 and later) provisions both secrets itself: it
generates `ODOOCLAW_WEBHOOK_TOKEN` and `ODOOCLAW_REPLY_TOKEN` into
`.docker/odoo.env` (and the webhook token into `config.json`), so the `odoo`
and `odooclaw` services receive the same values and there is nothing to type in
Odoo. Re-runs keep the existing values; a token already present in `config.json`
or in the env file is respected.

`mail_bot_odooclaw` reads `odooclaw.webhook_token` / `odooclaw.reply_token`
from `ir.config_parameter` first and falls back to `ODOOCLAW_WEBHOOK_TOKEN` /
`ODOOCLAW_REPLY_TOKEN` from the environment when the parameter is empty (an
explicit system parameter still wins). That fallback is what makes a fresh
install work out of the box, including delegated RPC (`/odooclaw/call_kw_as_user`)
used by whisper-stt, ocr-invoice and odoo-mcp, which answers 401 when
`reply_token` is nowhere to be found.

The gateway's HTTP server must listen on `0.0.0.0` (`gateway.host`, or
`ODOOCLAW_GATEWAY_HOST=0.0.0.0`): with the default `127.0.0.1` the Odoo
container gets "connection refused" on `/webhook/odoo`. `install_doodba.sh`
1.3.1 and later writes `0.0.0.0` and repairs old configs on re-run.

---

## Changing the TTS engine

The gateway starts every MCP server marked `"enabled": true` under
`tools.mcp.servers` in `odooclaw/config/config.json` and exposes its tools to
the model. There is no separate TTS setting: the engine in use is whichever
TTS server is enabled, so a site can pick any of them.

**Switch a site to the cloud voices (`edge-tts`):**

1. In `odooclaw/config/config.json` set
   `tools.mcp.servers.local-tts.enabled` to `false` and
   `tools.mcp.servers.edge-tts.enabled` to `true`.
2. Restart the gateway: `docker compose -f prod.yaml -f odooclaw.yaml up -d odooclaw`.
3. Ask for a voice note again: the model now sees `edge-tts-synthesize`.

**Switch back to the local engine:** the same two flags in reverse
(`local-tts` true, `edge-tts` false).

**Use a different TTS engine:** add its MCP server under `tools.mcp.servers`
(`command`, `args`, `env`) with `"enabled": true` and disable `local-tts` and
`edge-tts`. Any server that uploads an `ir.attachment` plus a
`discuss.voice.metadata` and returns their ids works; the contract is
described in `workspace/skills/local-tts/SKILL.md`.

**Changing the voice** of the local engine is `TTS_DEFAULT_VOICE` inside the
`local-tts` env block (any of the 22 built-in voices, see
`workspace/skills/local-tts/SKILL.md`).

Notes:

- The installer does not undo a manual choice: once `local-tts` exists in
  `config.json`, `install_doodba.sh` only fills missing env keys and never
  flips an `enabled` flag. To opt out at install time use `--no-tts`.
- Removing the `local-tts` entry from `config.json` before re-running the
  installer makes it re-apply the default (local TTS on).

---

## Configuration

### Environment Variables

```yaml
services:
  odooclaw:
    env_file:
      - .docker/odooclaw.env
    environment:
      # Odoo Connection
      - ODOO_URL=http://odoo:8069
      - ODOO_DB=${POSTGRES_DB:-devel}
      
      # LLM Configuration
      - ODOOCLAW_AGENTS_DEFAULTS_PROVIDER=openai
      - ODOOCLAW_AGENTS_DEFAULTS_MODEL=gpt-4o
      - ODOOCLAW_PROVIDERS_OPENAI_API_KEY=${OPENAI_API_KEY}
      
       # Voice (STT)
       - STT_PROVIDER=${STT_PROVIDER:-auto}
       - STT_API_BASE=${STT_API_BASE:-https://api.openai.com/v1}
       - STT_API_KEY=${STT_API_KEY}
       - STT_OPENAI_MODEL=${STT_OPENAI_MODEL:-whisper-1}
      
      # Voice (TTS): configured in config.json, not here
      # local-tts env: TTS_DEFAULT_VOICE, TTS_LANGUAGE, TTS_MODELS_DIR,
      # TTS_THREADS, TTS_SEED, TTS_MAX_CHARS, NEUTTS_TELEMETRY=0
      # Voice (STT local engine): TINYASR_MODELS_DIR is set in the
      # whisper-stt env of config.json (default /models/tinyasr)
```

### MCP Servers

Both voice skills are configured in `config.json`:

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "whisper-stt": {
          "enabled": true,
          "command": "whisper-stt-mcp.py",
          "args": [],
          "env": {
            "PYTHONUNBUFFERED": "1",
            "OPENAI_API_KEY": "${OPENAI_API_KEY}",
            "STT_PROVIDER": "${STT_PROVIDER}",
            "STT_API_BASE": "${STT_API_BASE}",
            "STT_API_KEY": "${STT_API_KEY}",
            "STT_OPENAI_MODEL": "${STT_OPENAI_MODEL}",
            "TINYASR_MODELS_DIR": "/models/tinyasr"
          }
        },
        "local-tts": {
          "enabled": true,
          "command": "local-tts-mcp.py",
          "args": [],
          "env": {
            "PYTHONUNBUFFERED": "1",
            "TTS_MODELS_DIR": "/models/neutts-mini-1",
            "TTS_DEFAULT_VOICE": "lucia",
            "TTS_LANGUAGE": "es",
            "NEUTTS_TELEMETRY": "0",
            "DO_NOT_TRACK": "1"
          }
        },
        "edge-tts": {
          "enabled": false,
          "command": "edge-tts-mcp.py",
          "args": [],
          "env": {
            "PYTHONUNBUFFERED": "1"
          }
        }
      }
    }
  }
}
```

---

## LLM Integration

### Processing Incoming Voice

The AI agent automatically:

1. Checks for `voice_attachments` in webhook payload
2. Calls `whisper-transcribe` with the attachment ID
3. Uses the transcribed text as user input
4. Processes normally and generates response

### Sending Voice Response

The AI agent automatically:

1. Detects user wants voice output
2. Calls the enabled TTS tool: `tts-synthesize` (local) or `edge-tts-synthesize` (cloud)
3. Gets back `attachment_id` and `voice_metadata_id`
4. Uses `odoo-mcp` tools to post the message with attachments:

```python
{
  "model": "discuss.channel",
  "method": "message_post",
  "args": [[channel_id]],
  "kwargs": {
    "body": "🎤 Nota de voz",
    "attachment_ids": [attachment_id],
    "voice_ids": [voice_metadata_id]
  }
}
```

---

## Troubleshooting

### STT Issues

**"TinyASR not available"**
- Run `whisper-list-methods`: the `tinyasr` entry shows the binary path,
  `models_dir` and any missing model files
- Verify inside the gateway container:
  `docker compose -f prod.yaml -f odooclaw.yaml run --rm --no-deps odooclaw odooclaw-tinyasr --check --models-dir /models/tinyasr`
- Whisper CLI fallback: install the `whisper` package (openai-whisper), or set
  `STT_PROVIDER=openai` with API vars

**"STT API key not configured"**
- Set `STT_API_KEY` (or `OPENAI_API_KEY` fallback)
- Verify `STT_PROVIDER` mode

**"Wrong OpenAI-compatible model"**
- Set `STT_OPENAI_MODEL` to the model name required by your provider
- Check `STT_API_BASE` points to your provider `/v1`

### TTS Issues

**`local-tts`: "TTS failed: missing GGUF file(s)"**
- The weights volume is empty: check `odooclaw/models/neutts-mini-1/` has
  `neutts-backbone-q8_0.gguf` and `neutts-decoder-q8_0.gguf` (~76 MB).
- Re-run `install_doodba.sh` (the download is retried) or download the files
  from https://huggingface.co/nicolasramos/odooclaw-tts-mini-1.

**`local-tts`: "TTS failed: ffmpeg failed"**
- The gateway image ships ffmpeg; rebuild it: `docker compose ... build odooclaw`.

**`local-tts`: unknown voice**
- Call `tts-list-voices`; the es voices are `lucia` (default), `carmen`,
  `diego`. English: `amelia`, `oscar`.

**"edge-tts not found"**
- Rebuild Docker container with updated Dockerfile
- Verify `edge-tts` is in pip install
- `edge-tts` is disabled by default; enable it in `config.json` (see
  "Changing the TTS engine")

**Voice not playing in Odoo**
- Ensure `voice_ids` is included in message_post
- Check Odoo Discuss supports voice messages (Odoo 18+)

---

## Files Reference

| File | Location |
|------|----------|
| STT MCP command | `whisper-stt-mcp.py` (PATH) |
| STT Skill Doc | `workspace/skills/whisper-stt/SKILL.md` |
| TTS MCP command (local) | `local-tts-mcp.py` (PATH) |
| TTS Skill Doc (local) | `workspace/skills/local-tts/SKILL.md` |
| TTS model files | `odooclaw/models/neutts-mini-1/` on the host, `/models/neutts-mini-1` in the container |
| TTS MCP command (cloud) | `edge-tts-mcp.py` (PATH) |
| TTS Skill Doc (cloud) | `workspace/skills/edge-tts/SKILL.md` |
| Odoo Module | `odoo/custom/src/private/mail_bot_odooclaw/` |
| Dockerfile | `docker/Dockerfile` |
| Config | `config/config.json` |
