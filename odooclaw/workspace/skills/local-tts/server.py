#!/usr/bin/env python3
"""local-tts MCP server: NeuTTS Mini 1 on CPU, uploaded to Odoo as a voice note.

Same Odoo contract as edge-tts-mcp.py (ir.attachment + discuss.voice.metadata),
but the audio is synthesized on this machine: no cloud, no API key.
"""

import base64
import contextlib
import json
import os
import re
import subprocess
import sys
import tempfile
import uuid

# Telemetry must be off before neutts is imported (it reads the env on import).
os.environ.setdefault("NEUTTS_TELEMETRY", "0")
os.environ.setdefault("DO_NOT_TRACK", "1")

DEFAULT_VOICE = os.environ.get("TTS_DEFAULT_VOICE", "lucia").strip() or "lucia"
DEFAULT_LANGUAGE = os.environ.get("TTS_LANGUAGE", "es").strip() or "es"
MAX_CHARS = int(os.environ.get("TTS_MAX_CHARS", "300") or "300")


def log(msg):
    sys.stderr.write(f"[local-tts] {msg}\n")
    sys.stderr.flush()


def split_text(text, limit=MAX_CHARS):
    """Split text into chunks of at most `limit` characters.

    Breaks at sentence ends first, then at commas, then by words. The pieces
    joined back contain every non-space character of the input: nothing is
    dropped, so a long reply is spoken completely.
    """
    text = (text or "").strip()
    if not text:
        return []
    if len(text) <= limit:
        return [text]

    sentences = [s.strip() for s in re.split(r"(?<=[.!?…;:])\s+|\n+", text) if s.strip()]
    chunks, cur = [], ""
    for sentence in sentences:
        if len(sentence) > limit:
            if cur:
                chunks.append(cur)
                cur = ""
            chunks.extend(_split_long(sentence, limit))
            continue
        if not cur:
            cur = sentence
        elif len(cur) + 1 + len(sentence) <= limit:
            cur = f"{cur} {sentence}"
        else:
            chunks.append(cur)
            cur = sentence
    if cur:
        chunks.append(cur)
    return chunks


def _split_long(sentence, limit):
    """Split one over-long sentence at commas, then at spaces."""
    pieces = [p.strip() for p in re.split(r"(?<=,)\s+", sentence) if p.strip()]
    out, cur = [], ""
    for piece in pieces:
        if len(piece) > limit:
            if cur:
                out.append(cur)
                cur = ""
            words, line = piece.split(), ""
            for word in words:
                if len(word) > limit:
                    if line:
                        out.append(line)
                        line = ""
                    out.extend(word[i:i + limit] for i in range(0, len(word), limit))
                    continue
                if not line:
                    line = word
                elif len(line) + 1 + len(word) <= limit:
                    line = f"{line} {word}"
                else:
                    out.append(line)
                    line = word
            if line:
                out.append(line)
            continue
        if not cur:
            cur = piece
        elif len(cur) + 1 + len(piece) <= limit:
            cur = f"{cur} {piece}"
        else:
            out.append(cur)
            cur = piece
    if cur:
        out.append(cur)
    return out


def _wav_to_mp3(wav_bytes):
    """Convert 24 kHz mono WAV bytes to MP3 using ffmpeg (already in the image)."""
    with tempfile.TemporaryDirectory() as tmp:
        wav_path = os.path.join(tmp, "voice.wav")
        mp3_path = os.path.join(tmp, "voice.mp3")
        with open(wav_path, "wb") as fh:
            fh.write(wav_bytes)
        proc = subprocess.run(
            ["ffmpeg", "-y", "-loglevel", "error", "-i", wav_path,
             "-codec:a", "libmp3lame", "-q:a", "4", mp3_path],
            capture_output=True, text=True, timeout=120,
        )
        if proc.returncode != 0 or not os.path.isfile(mp3_path):
            raise RuntimeError(f"ffmpeg failed: {proc.stderr.strip()[:200]}")
        with open(mp3_path, "rb") as fh:
            return fh.read()


class OdooClient:
    """Minimal JSON-RPC client to upload the attachment and the voice metadata."""

    def __init__(self):
        self.url = os.environ.get("ODOO_URL", "").rstrip("/")
        self.db = os.environ.get("ODOO_DB", "")
        self.user = os.environ.get("ODOO_USERNAME", "")
        self.password = os.environ.get("ODOO_PASSWORD", "")
        self.session = None
        self.uid = None

    def configured(self):
        return all([self.url, self.db, self.user, self.password])

    def _post(self, payload, timeout=30):
        import requests

        if self.session is None:
            self.session = requests.Session()
            self.session.headers.update({"Content-Type": "application/json"})
        resp = self.session.post(self.url + "/web/dataset/call_kw", json=payload, timeout=timeout)
        resp.raise_for_status()
        data = resp.json()
        if data.get("error"):
            raise RuntimeError(data["error"].get("message", "unknown Odoo error"))
        return data.get("result")

    def authenticate(self):
        import requests

        if not self.configured():
            raise RuntimeError("Missing Odoo credentials (ODOO_URL, ODOO_DB, ODOO_USERNAME, ODOO_PASSWORD)")
        self.session = requests.Session()
        self.session.headers.update({"Content-Type": "application/json"})
        payload = {
            "jsonrpc": "2.0", "method": "call", "id": 1,
            "params": {"db": self.db, "login": self.user, "password": self.password},
        }
        resp = self.session.post(self.url + "/web/session/authenticate", json=payload, timeout=15)
        resp.raise_for_status()
        data = resp.json()
        if data.get("error"):
            raise RuntimeError(f"Auth error: {data['error'].get('message', 'unknown')}")
        self.uid = (data.get("result") or {}).get("uid")
        if not self.uid:
            raise RuntimeError("Authentication failed")
        log(f"Authenticated to Odoo (uid={self.uid})")

    def create(self, model, values):
        if not self.uid:
            self.authenticate()
        payload = {
            "jsonrpc": "2.0", "method": "call", "id": 2,
            "params": {"model": model, "method": "create", "args": [values], "kwargs": {}},
        }
        return self._post(payload)

    def upload_voice(self, mp3_bytes, filename, model=None, res_id=None):
        attachment_id = self.create("ir.attachment", {
            "name": filename,
            "datas": base64.b64encode(mp3_bytes).decode("utf-8"),
            "res_model": model or "discuss.channel",
            "res_id": res_id or 0,
        })
        metadata_id = self.create("discuss.voice.metadata", {"attachment_id": attachment_id})
        return attachment_id, metadata_id

    def call_kw(self, model, method, args, kwargs=None):
        if not self.uid:
            self.authenticate()
        payload = {
            "jsonrpc": "2.0", "method": "call", "id": 3,
            "params": {"model": model, "method": method, "args": args, "kwargs": kwargs or {}},
        }
        return self._post(payload)

    def bot_partner_id(self):
        """Partner id of the OdooClaw bot user, if the bot module is installed.

        Posting with author_id=bot partner makes the note come from OdooClaw
        (not from the admin account the gateway logs in as) and keeps the bot
        module from treating its own voice note as a new user message.
        """
        if getattr(self, "_bot_partner_id", None) is not None:
            return self._bot_partner_id or None
        self._bot_partner_id = 0
        try:
            data = self.call_kw(
                "ir.model.data", "search_read",
                [[["module", "=", "mail_bot_odooclaw"], ["name", "=", "odooclaw_bot"]]],
                {"fields": ["res_id", "model"]},
            )
            if not data:
                return None
            if data[0].get("model") == "res.users":
                users = self.call_kw(
                    "res.users", "read", [[data[0]["res_id"]], ["partner_id"]]
                )
            else:
                users = [{"partner_id": [data[0]["res_id"], ""]}]
            if users and users[0].get("partner_id"):
                self._bot_partner_id = users[0]["partner_id"][0]
        except Exception as exc:  # noqa: BLE001 - optional enhancement
            log(f"Could not resolve the OdooClaw bot partner: {exc}")
        return self._bot_partner_id or None

    def post_voice_message(self, model, res_id, attachment_id, body=None):
        """Post the uploaded voice attachment to the thread as a message.

        Odoo 18 refuses `voice_ids` in message_post ("Those values are not
        supported when posting or notifying: voice_ids"): the voice bubble
        comes from the discuss.voice.metadata linked to the attachment, so
        attachment_ids alone is the correct call.
        """
        kwargs = {
            "body": body or "🎤 Nota de voz",
            "attachment_ids": [attachment_id],
            "message_type": "comment",
            "subtype_xmlid": "mail.mt_comment",
        }
        author_id = self.bot_partner_id()
        if author_id:
            kwargs["author_id"] = author_id
        return self.call_kw(model, "message_post", [[res_id]], kwargs)


class LocalTTS:
    """NeuTTS Mini 1 wrapper. The model opens on first use so the MCP handshake is instant."""

    def __init__(self):
        self.models_dir = os.environ.get("TTS_MODELS_DIR", "/models/neutts-mini-1")
        self.n_threads = int(os.environ.get("TTS_THREADS", "0") or "0")
        self.seed = os.environ.get("TTS_SEED")
        self._tts = None

    def _engine(self):
        if self._tts is None:
            from neutts import NeuTTSMini  # imported here so the MCP starts without the model

            seed = int(self.seed) if self.seed not in (None, "") else None
            # The package prints to stdout; this is an MCP stdio server, so keep
            # its chatter on stderr or the client reads it as a broken message.
            with contextlib.redirect_stdout(sys.stderr):
                self._tts = NeuTTSMini(
                    self.models_dir,
                    language=DEFAULT_LANGUAGE,
                    seed=seed,
                    n_threads=self.n_threads,
                    telemetry=False,
                )
        return self._tts

    def voices(self):
        try:
            from neutts.neutts_mini import _VOICES

            return {name: meta.get("language", "") for name, meta in _VOICES.items()}
        except Exception:
            return {"lucia": "es", "carmen": "es", "diego": "es"}

    def synthesize(self, text, voice=None, language=None):
        import numpy as np
        import soundfile as sf
        import io

        engine = self._engine()
        speaker = (voice or DEFAULT_VOICE).strip() or DEFAULT_VOICE
        chunks = split_text(text)
        if not chunks:
            raise ValueError("'text' is empty")
        gap = np.zeros(int(0.15 * engine.sample_rate), dtype=np.float32)
        parts = []
        with contextlib.redirect_stdout(sys.stderr):
            for i, chunk in enumerate(chunks):
                audio = engine.infer(chunk, speaker=speaker, language=language or None)
                if i:
                    parts.append(gap)
                parts.append(np.asarray(audio, dtype=np.float32))
        wav = np.concatenate(parts)
        buf = io.BytesIO()
        sf.write(buf, wav, engine.sample_rate, format="WAV", subtype="PCM_16")
        return _wav_to_mp3(buf.getvalue())


tts = LocalTTS()
odoo = OdooClient()


def build_tools():
    languages = ", ".join(sorted(set(tts.voices().values())))
    return [
        {
            "name": "tts-synthesize",
            "description": (
                "Generate audio from text with the local text-to-speech engine (NeuTTS Mini 1, runs on "
                "this machine's CPU, no internet) and upload it to Odoo as a voice attachment. Use this "
                "when the user asks for a voice response, audio output, or 'speak this'. The audio is "
                "uploaded as an ir.attachment with discuss.voice.metadata, playable in Odoo Discuss. "
                f"Default voice: {DEFAULT_VOICE} (language {DEFAULT_LANGUAGE})."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "text": {"type": "string", "description": "Text to convert to speech"},
                    "voice": {
                        "type": "string",
                        "description": f"Voice name. Default: {DEFAULT_VOICE}. Use tts-list-voices to see them.",
                    },
                    "language": {
                        "type": "string",
                        "description": f"Language code, default {DEFAULT_LANGUAGE} ({languages}).",
                    },
                    "model": {
                        "type": "string",
                        "description": "Thread model to post the voice note to (usually discuss.channel). Omit to only upload the audio.",
                    },
                    "res_id": {
                        "type": "integer",
                        "description": "Thread id for model (the channel id, e.g. discuss.channel_19 -> 19). When model and res_id are given the voice note is posted to the thread directly.",
                    },
                },
                "required": ["text"],
            },
        },
        {
            "name": "tts-list-voices",
            "description": "List the voices available in the local text-to-speech engine.",
            "inputSchema": {"type": "object", "properties": {}},
        },
    ]


def handle_request(request):
    method = request.get("method")
    req_id = request.get("id")

    if method == "initialize":
        result = {
            "protocolVersion": "2024-11-05",
            "capabilities": {"tools": {}},
            "serverInfo": {"name": "local-tts-mcp", "version": "1.0.0"},
        }
        return {"jsonrpc": "2.0", "id": req_id, "result": result}

    if method == "notifications/initialized":
        return None

    if method == "tools/list":
        return {"jsonrpc": "2.0", "id": req_id, "result": {"tools": build_tools()}}

    if method == "tools/call":
        params = request.get("params", {})
        tool_name = params.get("name")
        args = params.get("arguments", {}) or {}

        if tool_name == "tts-synthesize":
            text = args.get("text")
            voice = args.get("voice")
            language = args.get("language")
            thread_model = args.get("model")
            thread_res_id = args.get("res_id")
            if not text:
                res = {"isError": True, "content": "'text' is required"}
            else:
                try:
                    log(f"Synthesizing {len(text)} chars with voice {voice or DEFAULT_VOICE}")
                    mp3 = tts.synthesize(text, voice=voice, language=language)
                    filename = f"voice_{uuid.uuid4().hex[:8]}.mp3"
                    res_id_int = None
                    if thread_res_id not in (None, ""):
                        try:
                            res_id_int = int(thread_res_id)
                        except (TypeError, ValueError):
                            raise RuntimeError(f"res_id must be an integer, got {thread_res_id!r}")
                    attachment_id, metadata_id = odoo.upload_voice(
                        mp3, filename, model=thread_model if res_id_int else None, res_id=res_id_int
                    )
                    payload = {
                        "success": True,
                        "attachment_id": attachment_id,
                        "voice_metadata_id": metadata_id,
                        "filename": filename,
                        "message": "Audio generated locally and uploaded.",
                    }
                    if res_id_int:
                        payload["message_id"] = odoo.post_voice_message(
                            thread_model or "discuss.channel", res_id_int, attachment_id
                        )
                        payload["posted_to"] = f"{thread_model or 'discuss.channel'},{res_id_int}"
                        payload["message"] = "Audio generated locally and posted to the thread as a voice note."
                    else:
                        payload["message"] += (
                            " No channel given: repeat the call with model and res_id "
                            "(the current chat id) to post it, or attach attachment_id with message_post."
                        )
                        payload["next_message_post"] = {
                            "body": "🎤 Nota de voz",
                            "attachment_ids": [attachment_id],
                        }
                    res = {"content": json.dumps(payload, ensure_ascii=False)}
                except Exception as exc:  # noqa: BLE001 - reported back to the model
                    res = {"isError": True, "content": f"TTS failed: {exc}"}
        elif tool_name == "tts-list-voices":
            res = {"content": json.dumps({"voices": tts.voices(), "default": DEFAULT_VOICE}, ensure_ascii=False)}
        else:
            return {
                "jsonrpc": "2.0", "id": req_id,
                "error": {"code": -32601, "message": f"Unknown tool: {tool_name}"},
            }

        return {
            "jsonrpc": "2.0", "id": req_id,
            "result": {"content": [{"type": "text", "text": res.get("content", "")}],
                       "isError": res.get("isError", False)},
        }

    return {
        "jsonrpc": "2.0", "id": req_id,
        "error": {"code": -32601, "message": f"Unknown method: {method}"},
    }


def main():
    log(f"Local TTS MCP server started (voice={DEFAULT_VOICE}, language={DEFAULT_LANGUAGE})")
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            request = json.loads(line)
            response = handle_request(request)
            if response is not None:
                sys.stdout.write(json.dumps(response) + "\n")
                sys.stdout.flush()
        except json.JSONDecodeError as exc:
            log(f"Invalid JSON received: {exc}")
        except Exception as exc:  # noqa: BLE001
            log(f"Unhandled error: {exc}")


if __name__ == "__main__":
    main()
