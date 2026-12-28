# Voice Features (STT & TTS)

OdooClaw supports **voice messages** in both directions through two new MCP skills:

## Overview

| Feature | Skill | Description |
|---------|-------|-------------|
| **STT** (Speech-to-Text) | `whisper-stt` | Transcribes voice notes from Odoo |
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

- `local`: force local Whisper CLI only
- `openai`: force API transcription only (OpenAI or OpenAI-compatible)
- `auto` (default): local first, fallback to API

#### 1. Faster Whisper (Local - PRIORITY)

This is the **recommended** method as it runs locally without API costs.

- **No API key required** when local is available
- Runs locally on CPU
- Uses "tiny" model by default for speed
- Free, unlimited usage

```yaml
# Add to Dockerfile (already included):
RUN pip install faster-whisper --break-system-packages
# Or use whisper package:
RUN pip install whisper --break-system-packages
```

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
       - STT_API_BASE=${STT_API_BASE:-https://api.openai.com/v1}
       - STT_API_KEY=${STT_API_KEY}
       - STT_OPENAI_MODEL=${STT_OPENAI_MODEL:-whisper-1}
      
      # Voice (TTS - No config needed)
      # Edge TTS is included by default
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
- Install: `pip install faster-whisper`
- Or set `STT_PROVIDER=openai` with API vars

**"STT API key not configured"**
- Set `STT_API_KEY` (or `OPENAI_API_KEY` fallback)
- Verify `STT_PROVIDER` mode

**"Wrong OpenAI-compatible model"**
- Set `STT_OPENAI_MODEL` to the model name required by your provider
- Check `STT_API_BASE` points to your provider `/v1`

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
