---
name: local-tts
description: Local Text-to-Speech (NeuTTS Mini 1 on CPU, no internet, no API key). Converts text to natural audio and uploads it to Odoo as a voice attachment with discuss.voice.metadata. Use when the user wants voice/audio response, asks to "speak this", "read aloud", "voice response", or sends a voice note and expects an answer.
metadata: {"openclaw": {"emoji": "🔊", "requires": {"env": ["ODOO_URL", "ODOO_DB", "ODOO_USERNAME", "ODOO_PASSWORD"]}}, "homepage": "https://github.com/nicolasramos/odooclaw"}
---

# Local TTS Skill

## Overview

Runs NeuTTS Mini 1 (about 80 MB of weights) on this machine's CPU: no GPU, no internet, no API key, no per-character cost. The audio is uploaded to Odoo as an `ir.attachment` with `discuss.voice.metadata`, so it plays as a voice note in Odoo Discuss.

## Quick Reference

| Use Case | Tool |
|----------|------|
| Convert text to voice | `tts-synthesize` |
| List available voices | `tts-list-voices` |

## Tools

### tts-synthesize

Synthesizes audio from text with the local engine and uploads it to Odoo.

**Parameters:**
- `text` (required): Text to convert to speech. Long text is split into sentences automatically.
- `voice` (optional): Voice name. Default: `lucia` (Spanish).
- `language` (optional): Language code, default `es`.
- `model` (optional): Thread model to post the voice note to, usually `discuss.channel`.
- `res_id` (optional): Thread id (the channel id: `discuss.channel_4` -> `4`).

**Returns:** `attachment_id` and `voice_metadata_id`; when `model` and `res_id`
are given the voice note is posted to the thread and `message_id` is returned.

### tts-list-voices

Lists the voices available in the local engine.

## Available Voices

Built in (22 voices, 9 languages):

| Language | Voices |
|----------|--------|
| Spanish | `lucia` (default, female), `carmen` (female), `diego` (male) |
| English | `amelia`, `oscar` |
| French | `camille`, `chloe`, `louis` |
| German | `jonas`, `lena`, `felix` |
| Italian | `giulia`, `marco` |
| Portuguese | `rafael`, `beatriz` |
| Chinese | `wei`, `mei`, `hao` |
| Japanese | `haruka`, `kenji` |
| Korean | `minji`, `junho` |

Use a voice in the language of the text: a voice can read other languages but less reliably.

## Usage Examples

### Example 1: Reply with a voice note

**User says:** "Lee en voz alta el resumen del pedido"

**Action:**
```json
{
  "name": "tts-synthesize",
  "arguments": {
    "text": "Aquí está el resumen del pedido S00001: Cliente: Acme Corp, Total: 1.500 euros, Estado: pendiente de confirmación."
  }
}
```

**Result:** Returns `attachment_id` and `voice_metadata_id` that can be attached to `message_post`.

### Example 2: Check available voices

**User says:** "¿Qué voces tienes?"

**Action:**
```json
{
  "name": "tts-list-voices",
  "arguments": {}
}
```

## Integration with Odoo

After generating the audio:

1. The skill creates an `ir.attachment` with the audio file
2. Creates a `discuss.voice.metadata` record linking to the attachment
3. If `model` and `res_id` were given, it calls `message_post` on that thread
   with `attachment_ids=[attachment_id]` and returns `message_id`

**Posting the voice note:** pass the current chat to the tool, e.g.
`tts-synthesize(text="...", model="discuss.channel", res_id=4)`. When the
OdooClaw bot module is installed the note is posted as the OdooClaw user, so
the bot does not answer its own note.

```python
# What the tool does with model/res_id (and what you can do yourself):
{
  "model": "discuss.channel",
  "method": "message_post",
  "args": [[channel_id]],
  "kwargs": {
    "body": "🎤 Nota de voz",
    "attachment_ids": [attachment_id_from_tts]
  }
}
```

Do NOT pass `voice_ids` to `message_post`: Odoo 18 rejects it ("Those values
are not supported when posting or notifying: voice_ids"). The voice bubble
comes from the `discuss.voice.metadata` already linked to the attachment.

## Environment Variables

| Variable | Required | Description |
|----------|----------|-------------|
| `ODOO_URL` | Yes | Odoo server URL (e.g., http://odoo:8069) |
| `ODOO_DB` | Yes | Odoo database name |
| `ODOO_USERNAME` | Yes | Odoo username |
| `ODOO_PASSWORD` | Yes | Odoo password or API key |
| `TTS_MODELS_DIR` | No | Folder with the model files. Default: `/models/neutts-mini-1` |
| `TTS_DEFAULT_VOICE` | No | Voice used when `voice` is omitted. Default: `lucia` |
| `TTS_LANGUAGE` | No | Default language. Default: `es` |
| `TTS_THREADS` | No | CPU threads (0 = the runtime picks). Default: `0` |
| `TTS_SEED` | No | Fixes the random seed for reproducible audio |
| `TTS_MAX_CHARS` | No | Characters per synthesis chunk. Default: `300` |
| `NEUTTS_TELEMETRY` | No | Leave at `0`: the package reports usage counts by default |

## Best Practices

1. **Keep text concise**: a voice note of a few sentences reads better than a wall of text.
2. **Match language**: use the voice that matches the user's language.
3. **Error handling**: if synthesis fails (missing model files, ffmpeg), fall back to a plain text answer.

## Limitations

- Runs on CPU only; speed depends on the machine (~0.3 s for 9 s of audio on 2 cores).
- The engine refuses to speak more than 30 seconds per call; this server splits text into chunks to avoid that limit.
- The `es` voices are Latin American Spanish (es_419). A cloned voice can be added with the `neutts` package (`add_voice`).
- Model licence: NeuTTS Open License 1.1; commercial use is free below 1,000,000 USD of annual revenue.
