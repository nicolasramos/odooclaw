# Voice Features (STT & TTS)

OdooClaw supports **voice messages** in both directions through two new MCP skills:

## Overview

| Feature | Skill | Description |
|---------|-------|-------------|
| **STT** (Speech-to-Text) | `whisper-stt` | Transcribes voice notes from Odoo |
| **TTS** (Text-to-Speech) | `edge-tts` | Generates voice responses |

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

- `local`: force the local backend only — never touches the network
- `openai`: force API transcription only (OpenAI or OpenAI-compatible)
- `auto` (default): local first, fallback to API

**Honest failure (NRA-6364):** a transcription only answers `success: true`
with non-empty text. Empty or broken audio answers `success: false` with the
reason, and the gateway replies to the user with an explicit "voice note could
not be transcribed" notice — never with an unrelated default message.

#### 1. faster-whisper (Local - PRIORITY)

This is the **recommended** method as it runs locally without API costs. The
implementation is [faster-whisper](https://github.com/SYSTRAN/faster-whisper)
(CTranslate2) on CPU with `int8` quantization — the method the code actually
reports is `faster_whisper_local`.

- **No API key required** when local is available
- Runs locally on CPU (no GPU, no torch)
- Uses the **`small`** model by default (the accuracy/latency trade-off that
  works for Spanish); `tiny`/`base` are available for weak hosts via
  `STT_LOCAL_MODEL`
- Free, unlimited usage
- The model is loaded **once per process** and cached in
  `STT_LOCAL_MODEL_DIR` (default `~/.cache/odooclaw/whisper`); ~461 MB
  download on a cold cache, roughly ~1 GB RAM while transcribing

```yaml
# The gateway Docker image installs it (docker/Dockerfile):
RUN pip install --no-cache-dir faster-whisper "av<14"
```

> **Why `av<14`:** faster-whisper declares `av>=11` with no upper bound, but
> PyAV 14+ removed the `metadata_errors` kwarg that its audio decoder passes to
> `av.open`. With av 19 installed, every transcription fails at decode time
> with `open() got an unexpected keyword argument 'metadata_errors'`. Pin
> `av<14` (verified: av 13.1.0 → real Spanish transcription passes; av 19.1.0
> → decode error).

Local-backend knobs (all optional, defaults shown):

| Variable | Default | Description |
|----------|---------|-------------|
| `STT_LOCAL_BACKEND` | `faster` | `faster` = faster-whisper; `cli` = legacy `whisper` CLI (needs `openai-whisper`/torch + system `ffmpeg`, not the default route) |
| `STT_LOCAL_MODEL` | `small` | Model name (`tiny`, `base`, `small`, `medium`…) |
| `STT_LOCAL_COMPUTE_TYPE` | `int8` | CTranslate2 compute type |
| `STT_LOCAL_CPU_THREADS` | `0` | Thread cap (0 = all cores); set `4` on hosts shared with Odoo/PostgreSQL |
| `STT_LOCAL_LANGUAGE` | `es` | Language; empty = auto-detect |
| `STT_LOCAL_MODEL_DIR` | `~/.cache/odooclaw/whisper` | Model cache; pre-copy it for offline hosts |
| `STT_LOCAL_WARMUP` | unset | `1` = load the model at server start |

`whisper-list-methods` reports the real state of each backend (installed or
not, active backend, model, cache directory).

#### 2. Whisper API (OpenAI / OpenAI-compatible)

Used when `STT_PROVIDER=openai`, or as fallback when `STT_PROVIDER=auto`.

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

> **Reality check (NRA-6364):** `edge-tts` is **not** a local TTS engine — it
> streams Microsoft's online text-to-speech service, so it needs outbound
> network access and the skill must actually be installed and enabled in the
> deployment (`"edge-tts": {"enabled": true}` in `config.json`; some client
> deployments run it disabled). The Docker image installs it; a native/venv
> installation needs `pip install edge-tts`. A fully local TTS (Piper) is a
> separate, open decision — verify voice output with a real message on the
> target deployment before promising it to a client.

### How It Works

1. User asks for voice output ("read this aloud", "voice response")
2. LLM uses `edge-tts` skill to generate audio
3. Audio is uploaded to Odoo as `ir.attachment`
4. Voice metadata (`discuss.voice.metadata`) is created
5. Bot responds with a playable voice note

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

The LLM automatically uses `edge-tts-synthesize` when:
- User asks for "voice response"
- User asks to "read this aloud"
- User requests audio output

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
      - STT_API_BASE=${STT_API_BASE:-}
      - STT_API_KEY=${STT_API_KEY}
      - STT_OPENAI_MODEL=${STT_OPENAI_MODEL:-whisper-1}
      # Local STT backend (faster-whisper) — optional, defaults in the table above
      - STT_LOCAL_MODEL=${STT_LOCAL_MODEL:-small}
      - STT_LOCAL_CPU_THREADS=${STT_LOCAL_CPU_THREADS:-4}
      - STT_LOCAL_WARMUP=${STT_LOCAL_WARMUP:-1}

      # Voice (TTS) — edge-tts is a CLOUD service (Microsoft), not local:
      # it needs the skill installed in the gateway environment and outbound
      # network access. Deployments that do not want it set
      # "edge-tts": {"enabled": false} in config.json.
```

> **Note on `STT_API_BASE`:** leave it empty to inherit `OPENAI_API_BASE`
> (the LLM proxy in use). Writing a literal `${OPENAI_API_BASE}` into an env
> file does NOT work: env files and `config.json` values are passed through
> verbatim — nothing expands `${...}` — and the skill would request a URL
> literally named `${OPENAI_API_BASE}`.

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
            "STT_OPENAI_MODEL": "${STT_OPENAI_MODEL}"
          }
        },
        "edge-tts": {
          "enabled": true,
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
2. Calls `edge-tts-synthesize` with text and optional voice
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

**"Faster Whisper not available"**
- Install: `pip install faster-whisper "av<14"` (PyAV 14+ breaks audio
  decoding — see the note above the knobs table)
- Or set `STT_PROVIDER=openai` with API vars

**"open() got an unexpected keyword argument 'metadata_errors'"**
- PyAV ≥ 14 is installed; faster-whisper's decoder needs `av<14`.
  Fix: `pip install "av<14"` in the gateway's Python environment.

**"STT API key not configured"**
- Set `STT_API_KEY` (or `OPENAI_API_KEY` fallback)
- Verify `STT_PROVIDER` mode

**"Wrong OpenAI-compatible model"**
- Set `STT_OPENAI_MODEL` to the model name required by your provider
- Check `STT_API_BASE` points to your provider `/v1`

**The chat answers "🎤 No he podido escuchar tu nota de voz (…)"**
- That notice is the honest failure path (NRA-6364): the STT chain failed and
  the user gets one short Spanish category ("el servicio de transcripción no
  responde", "la transcripción no está disponible en este servidor", "el audio
  está vacío o no se puede escuchar"). The raw technical reason goes to the
  gateway log (and, when the model answers, it explains the failure in its own
  words). Run `whisper-list-methods` to see which backend is active and
  available.
- Local backend failing: `pip install faster-whisper "av<14"` in the gateway's
  Python environment, or fix the `STT_LOCAL_*` variables (model dir
  writable?).
- Cloud fallback failing: check `STT_API_KEY` / `STT_API_BASE`. Remember env
  files and `config.json` are passed through verbatim — a literal
  `${OPENAI_API_BASE}` value is never expanded, so leave `STT_API_BASE` empty
  to inherit `OPENAI_API_BASE`.

### TTS Issues

**"edge-tts not found"**
- Rebuild Docker container with updated Dockerfile
- Verify `edge-tts` is in pip install

**Voice not playing in Odoo**
- Ensure `voice_ids` is included in message_post
- Check Odoo Discuss supports voice messages (Odoo 18+)

---

## Files Reference

| File | Location |
|------|----------|
| STT MCP command | `whisper-stt-mcp.py` (PATH) |
| STT Skill Doc | `workspace/skills/whisper-stt/SKILL.md` |
| TTS MCP command | `edge-tts-mcp.py` (PATH) |
| TTS Skill Doc | `workspace/skills/edge-tts/SKILL.md` |
| Odoo Module | `odoo/custom/src/private/mail_bot_odooclaw/` |
| Dockerfile | `docker/Dockerfile` |
| Config | `config/config.json` |
