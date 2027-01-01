---
name: whisper-stt
description: Speech-to-Text transcription. Transcribes voice messages from Odoo attachments to text. Local TinyASR engine first (no API key), whisper CLI as local fallback, OpenAI Whisper API as final fallback. Use when user sends a voice note or audio attachment.

metadata: {"openclaw": {"emoji": "🎤", "requires": {"env": ["ODOO_URL", "ODOO_DB", "ODOO_USERNAME", "ODOO_PASSWORD", "OPENAI_API_KEY"]}}, "homepage": "https://github.com/nicolasramos/odooclaw"}
---

# Whisper STT Skill

## Overview

This skill transcribes voice messages from Odoo attachments to text. It tries
three methods in order:

1. **TinyASR** (local sidecar, priority) - `odooclaw-tinyasr` binary, statically
   linked against the tinyasr engine; no API key, runs on CPU
2. **Whisper CLI** (local fallback) - the `whisper` command (openai-whisper);
   used when TinyASR is unavailable or returns an empty transcript (the reason
   is logged to the server's stderr)
3. **Whisper API** (OpenAI) - more accurate, requires `OPENAI_API_KEY`; used
   when `STT_PROVIDER=openai`, or as the final fallback in `auto` mode

The order is driven by `STT_PROVIDER`: `local` (TinyASR then whisper CLI),
`openai` (API only) and `auto` (default: local first, then API).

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

**Returns:** Transcribed text, detected language, and method used

### whisper-list-methods

Lists available transcription methods and their status. The `tinyasr` entry
reports `available`, the resolved `binary` path, `models_dir` and any `missing`
model files, so you can tell exactly why the local engine is or is not used.

## Usage Examples

### Example 1: Transcribe a Voice Message

When user sends a voice note, the webhook includes `voice_attachments` with the attachment ID.

**Action:**
```json
{
  "name": "whisper-transcribe",
  "arguments": {
    "attachment_id": 1234
  }
}
```

**Result:**
```json
{
  "success": true,
  "text": "Hola, me gustaría saber el estado del pedido S00001",
  "language": "es",
  "method": "tinyasr"
}
```

The `method` field tells which engine produced the text: `tinyasr`,
`whisper_cli_local` or `whisper_api`.

### Example 2: Full Workflow

1. User sends voice note → webhook includes `voice_attachments: [{id: 1234, name: "voice.mp3"}]`
2. Use `whisper-transcribe` to get text
3. Use `odoo-mcp` tools to query the data user is asking about
4. Reply with text or use `tts-synthesize` for voice response

## Integration with Odoo

### Webhook Payload Changes

When a voice message is received, the webhook now includes:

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

### Detecting Voice Messages

Check for `voice_attachments` array in the webhook payload. Each voice attachment has:
- `id`: The attachment ID to pass to whisper-transcribe
- `name`: Original filename
- `mimetype`: Audio MIME type

## Environment Variables

| Variable | Required | Description |
|----------|----------|-------------|
| `ODOO_URL` | Yes | Odoo server URL |
| `ODOO_DB` | Yes | Odoo database name |
| `ODOO_USERNAME` | Yes | Odoo username |
| `ODOO_PASSWORD` | Yes | Odoo password or API key |
| `OPENAI_API_KEY` | No | For Whisper API fallback |
| `STT_PROVIDER` | No | `local`, `openai` or `auto` (default) |
| `TINYASR_MODELS_DIR` | No | TinyASR models directory (default resolution: `/models/tinyasr`, then `/opt/odooclaw/tinyasr`, then `~/.odooclaw/models/tinyasr`) |
| `TINYASR_LANG` | No | Recognition language (default `es`; the engine never guesses) |
| `TINYASR_BIN` | No | Path to the `odooclaw-tinyasr` binary (default: PATH, then `/usr/local/bin/odooclaw-tinyasr`) |

## Configuration

### Local Only (No API Key)

```yaml
# docker-compose.yml
environment:
  - OPENAI_API_KEY=  # Not needed
```

The skill will use TinyASR (local) for all transcriptions, with the whisper
CLI as local fallback.

### Using Whisper API (More Accurate)

```yaml
environment:
  - STT_PROVIDER=openai
  - OPENAI_API_KEY=sk-...
```

The skill will use Whisper API for better accuracy.

### Both (Recommended, the default)

```yaml
environment:
  - STT_PROVIDER=auto
  - OPENAI_API_KEY=sk-...
```

1. TinyASR is tried first (free, local, no API key)
2. If it is unavailable or returns no text, the whisper CLI takes over
3. If local transcription still fails, Whisper API is used as fallback

## Supported Audio Formats

- MP3
- MP4
- WAV
- OGG
- WebM
- M4A

## Limitations

- **TinyASR**: one language per recognition (`TINYASR_LANG`, default `es`);
  the multilingual pack covers en/es/it/pt and the engine never guesses.
- **Whisper CLI fallback**: uses the openai-whisper package defaults.
- **Audio length**: No hard limit, but very long audio may timeout.
- **API cost**: Whisper API costs ~$0.006/minute (as of 2024).

## Best Practices

1. **Check for voice first**: Always check `voice_attachments` in webhook payload
2. **Confirm transcription**: Show user the transcribed text before processing
3. **Handle errors gracefully**: If transcription fails, ask user to send text instead
4. **Language**: TinyASR transcribes in a fixed language (`TINYASR_LANG`); the
   whisper CLI and Whisper API auto-detect it
