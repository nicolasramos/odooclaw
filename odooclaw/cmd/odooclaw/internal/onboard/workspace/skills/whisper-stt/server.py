#!/usr/bin/env python3
import sys
import os
import json
import base64
import tempfile
import subprocess
import io

sys.stderr.write("[whisper-stt] Starting Whisper STT MCP server\n")
sys.stderr.flush()

try:
    import requests
except ImportError:
    sys.stderr.write("[whisper-stt] ERROR: 'requests' library not found.\n")
    sys.exit(1)


def log(msg):
    sys.stderr.write(f"[whisper-stt] {msg}\n")
    sys.stderr.flush()


# ---------------------------------------------------------------------------
# Local backend (NRA-6364): faster-whisper (CTranslate2) on CPU.
#
# The model is expensive to load (~1-3 s) and, on a cold cache, to download
# (~461 MB for "small"). It is therefore instantiated ONCE per process and
# cached here, keyed by the settings that would change what gets loaded.
# Tests reset this dict; production code reads it through _get_local_model().
# ---------------------------------------------------------------------------
_LOCAL_MODEL_CACHE: dict = {"key": None, "model": None}

# Documented defaults (docs/VOICE_FEATURES.md and SKILL.md must match these).
_LOCAL_DEFAULTS = {
    "backend": "faster",          # faster | cli (legacy whisper CLI)
    "model": "small",             # quality/latency trade-off for Spanish
    "compute_type": "int8",       # CPU-friendly quantization
    "cpu_threads": "0",           # 0 = CTranslate2 default (all cores)
    "model_dir": "~/.cache/odooclaw/whisper",
    "language": "es",
}


def _local_model_settings() -> dict:
    """Resolve the STT_LOCAL_* settings, with validated fallbacks."""
    settings = {}
    for key, default in _LOCAL_DEFAULTS.items():
        env_key = "STT_LOCAL_" + key.upper()
        value = os.environ.get(env_key, "").strip()
        if not value:
            value = default
        settings[key] = value

    if settings["backend"] not in {"faster", "cli"}:
        log(f"Invalid STT_LOCAL_BACKEND '{settings['backend']}', "
            f"falling back to '{_LOCAL_DEFAULTS['backend']}'")
        settings["backend"] = _LOCAL_DEFAULTS["backend"]

    try:
        settings["cpu_threads"] = max(0, int(settings["cpu_threads"]))
    except ValueError:
        log(f"Invalid STT_LOCAL_CPU_THREADS '{settings['cpu_threads']}', using 0")
        settings["cpu_threads"] = 0

    # Expand ~ so the cache lands in the runtime user's home, not a literal
    # "~" directory relative to the process cwd.
    settings["model_dir"] = os.path.expanduser(settings["model_dir"])

    # An empty STT_LOCAL_LANGUAGE means auto-detect (passed as None below).
    settings["language"] = settings["language"] or None
    return settings


def _audio_extension(audio_name: str) -> str:
    """Best-effort extension for the temp file we hand to the backend."""
    lowered = (audio_name or "").lower()
    for ext in (".ogg", ".wav", ".m4a", ".webm", ".mp4", ".flac", ".mp3"):
        if lowered.endswith(ext):
            return ext
    return ".mp3"


def _faster_whisper_available() -> bool:
    """Report whether the local backend can run, without loading the model.

    find_spec alone is not enough: a stubbed module in sys.modules (tests)
    has no __spec__ and makes find_spec raise, and a None entry must read as
    "missing". The import probe covers both.
    """
    try:
        import importlib.util

        if importlib.util.find_spec("faster_whisper") is not None:
            return True
    except Exception:
        pass
    try:
        import faster_whisper  # noqa: F401

        return True
    except Exception:
        return False


class WhisperSTT:
    def __init__(self):
        self._odoo_url = os.environ.get("ODOO_URL", "").rstrip("/")
        self._odoo_db = os.environ.get("ODOO_DB", "")
        self._odoo_user = os.environ.get("ODOO_USERNAME", "")
        self._odoo_pwd = os.environ.get("ODOO_PASSWORD", "")
        self._session = None
        self._uid = None
        # None = not resolved yet, 0 = resolved and absent, >0 = the user id
        self._delegated_uid = None

    def _get_stt_provider(self) -> str:
        provider = os.environ.get("STT_PROVIDER", "auto").strip().lower()
        if provider not in {"local", "openai", "auto"}:
            log(f"Invalid STT_PROVIDER '{provider}', falling back to 'auto'")
            return "auto"
        return provider

    def _get_stt_api_key(self) -> str:
        return (
            os.environ.get("STT_API_KEY", "").strip()
            or os.environ.get("OPENAI_API_KEY", "").strip()
        )

    def _is_stt_api_key_configured(self) -> bool:
        api_key = self._get_stt_api_key()
        return bool(
            api_key
            and api_key != "${OPENAI_API_KEY}"
            and api_key != "sk-your-api-key"
            and api_key != "${STT_API_KEY}"
        )

    def _get_stt_api_base(self) -> str:
        base = (
            os.environ.get("STT_API_BASE", "").strip()
            or os.environ.get("OPENAI_API_BASE", "").strip()
            or "https://api.openai.com/v1"
        )
        return base.rstrip("/")

    def _get_stt_model(self) -> str:
        return os.environ.get("STT_OPENAI_MODEL", "whisper-1").strip() or "whisper-1"

    def _authenticate(self):
        self._session = requests.Session()
        self._session.headers.update({"Content-Type": "application/json"})

        payload = {
            "jsonrpc": "2.0",
            "method": "call",
            "id": 1,
            "params": {
                "db": self._odoo_db,
                "login": self._odoo_user,
                "password": self._odoo_pwd,
            },
        }

        try:
            resp = self._session.post(
                f"{self._odoo_url}/web/session/authenticate", json=payload, timeout=15
            )
            resp.raise_for_status()
            data = resp.json()

            if data.get("error"):
                return {
                    "isError": True,
                    "content": f"Auth error: {data['error'].get('message', 'unknown')}",
                }

            result = data.get("result", {})
            self._uid = result.get("uid")
            if not self._uid:
                return {"isError": True, "content": "Authentication failed"}

            log(f"Authenticated to Odoo (uid={self._uid})")
            return None

        except Exception as e:
            return {"isError": True, "content": f"Connection error: {str(e)}"}

    # The gateway authenticates to Odoo as its own technical user (ODOO_USERNAME,
    # e.g. odooclaw_service, uid 28), which is NOT a member of the discuss channels
    # where voice notes are posted. Odoo gates ir.attachment reads on the channel
    # membership of the acting user, so reading the note as the gateway user fails
    # with an AccessError while the user's own client session sees it fine.
    #
    # The mail_bot_odooclaw module ships its own bot user (login "odooclaw_bot")
    # which IS a member of those channels and holds group_odooclaw_delegator. Read
    # the attachment through /odooclaw/call_kw_as_user delegated to that user; fall
    # back to a direct read when no such user exists on the deployment.
    #
    # NOTE: the user is resolved by LOGIN, not by xmlid. Reading ir.model.data
    # requires the "Settings" group, which this technical user does not have.
    #
    # NOTE: sender_id is deliberately NOT used here. The gateway only injects it for
    # servers listed in the Go trust list (odooclaw-manager / ocr-invoice), so a
    # sender-based delegation would be silently unavailable for this skill.
    _DELEGATED_BOT_LOGIN = "odooclaw_bot"

    def _resolve_delegated_user_id(self):
        """Resolve the Odoo user id of the module's channel-member bot."""
        if self._delegated_uid is not None:
            return self._delegated_uid or None

        payload = {
            "jsonrpc": "2.0",
            "method": "call",
            "id": 3,
            "params": {
                "model": "res.users",
                "method": "search_read",
                "args": [[["login", "=", self._DELEGATED_BOT_LOGIN]]],
                "kwargs": {"fields": ["id", "login"], "limit": 1},
            },
        }
        try:
            resp = self._session.post(
                f"{self._odoo_url}/web/dataset/call_kw", json=payload, timeout=30
            )
            resp.raise_for_status()
            rows = resp.json().get("result") or []
        except Exception as exc:
            log(f"Delegated-user lookup failed: {exc}")
            rows = []

        if not rows:
            log(
                f"Delegated user '{self._DELEGATED_BOT_LOGIN}' not found; "
                "falling back to a direct attachment read"
            )
            self._delegated_uid = 0
            return None

        self._delegated_uid = int(rows[0]["id"])
        log(f"Delegated attachment reads to uid={self._delegated_uid}")
        return self._delegated_uid

    def _read_attachment(self, attachment_id: int, delegated: bool) -> tuple:
        """Return (rows, error_message)."""
        fields = ["datas", "name", "mimetype"]
        if delegated:
            payload = {
                "user_id": self._resolve_delegated_user_id(),
                "model": "ir.attachment",
                "method": "read",
                "args": [[attachment_id]],
                "kwargs": {"fields": fields},
            }
            endpoint = f"{self._odoo_url}/odooclaw/call_kw_as_user"
        else:
            payload = {
                "jsonrpc": "2.0",
                "method": "call",
                "id": 2,
                "params": {
                    "model": "ir.attachment",
                    "method": "read",
                    "args": [[attachment_id]],
                    "kwargs": {"fields": fields},
                },
            }
            endpoint = f"{self._odoo_url}/web/dataset/call_kw"

        resp = self._session.post(endpoint, json=payload, timeout=30)
        resp.raise_for_status()
        data = resp.json()

        if data.get("status") == "error":
            return [], str(data.get("reason"))
        if data.get("error"):
            err = data["error"]
            detail = (err.get("data") or {}).get("name") or err.get("message")
            return [], str(detail)
        return data.get("result") or [], None

    def _download_attachment(self, attachment_id: int) -> dict:
        if not self._uid:
            auth_err = self._authenticate()
            if auth_err:
                return auth_err

        try:
            rows, err = self._read_attachment(attachment_id, delegated=True)
            if not rows:
                log(f"Delegated read failed ({err}); retrying as the gateway user")
                rows, err = self._read_attachment(attachment_id, delegated=False)
            if not rows:
                return {
                    "isError": True,
                    "content": f"Error reading attachment: {err or 'not found'}",
                }

            record = rows[0]
            if not record.get("datas"):
                return {"isError": True, "content": "Attachment has no data"}

            audio_data = base64.b64decode(record["datas"])
            log(f"Downloaded attachment {attachment_id}: {len(audio_data)} bytes")

            return {
                "data": audio_data,
                "name": record.get("name", "audio"),
                "mimetype": record.get("mimetype", "audio/mp4"),
            }

        except Exception as e:
            return {"isError": True, "content": f"Download error: {str(e)}"}

    # -- Local backend selection (NRA-6364) ----------------------------------

    def _get_local_backend(self) -> str:
        """Which local backend serves STT_PROVIDER=local/auto.

        "faster" (default) uses faster-whisper/CTranslate2. "cli" keeps the
        legacy whisper CLI alive for hosts that already have it installed;
        it is no longer the default route.
        """
        return _local_model_settings()["backend"]

    def _get_local_model(self):
        """Return (model, cache_hit); loads faster-whisper at most once.

        Raises ImportError when the package is missing (the caller turns that
        into an honest "backend not installed" failure, and STT_PROVIDER=auto
        uses it as the signal to fall back to the API).
        """
        settings = _local_model_settings()
        key = (
            settings["model"],
            settings["compute_type"],
            settings["cpu_threads"],
            settings["model_dir"],
        )
        cached = _LOCAL_MODEL_CACHE["model"]
        if _LOCAL_MODEL_CACHE["key"] == key and cached is not None:
            return cached, True

        from faster_whisper import WhisperModel  # lazy: the server starts without it

        log(
            f"Loading faster-whisper model '{settings['model']}' "
            f"(device=cpu, compute_type={settings['compute_type']}, "
            f"threads={settings['cpu_threads']}, dir={settings['model_dir']})"
        )
        model = WhisperModel(
            settings["model"],
            device="cpu",
            compute_type=settings["compute_type"],
            cpu_threads=settings["cpu_threads"],
            download_root=settings["model_dir"],
        )
        _LOCAL_MODEL_CACHE["key"] = key
        _LOCAL_MODEL_CACHE["model"] = model
        log("faster-whisper model loaded")
        return model, False

    def _transcribe_local_faster(self, audio_data: bytes, audio_name: str) -> dict:
        """Transcribe with faster-whisper (CTranslate2) on CPU."""
        settings = _local_model_settings()
        try:
            model, _ = self._get_local_model()
        except ImportError:
            return {
                "isError": True,
                "code": "backend_missing",
                "content": (
                    "faster-whisper backend not installed. Install it with: "
                    "pip install faster-whisper 'av<14' (PyAV 14+ removed "
                    "metadata_errors and breaks audio decoding; or set "
                    "STT_PROVIDER=openai to use an API endpoint)"
                ),
            }
        except Exception as e:
            return {
                "isError": True,
                "content": f"faster-whisper model load failed: {e}",
            }

        ext = _audio_extension(audio_name)
        with tempfile.NamedTemporaryFile(suffix=ext, delete=False) as f:
            f.write(audio_data)
            tmp_audio = f.name

        try:
            log(
                f"Transcribing locally with faster-whisper "
                f"({len(audio_data)} bytes, language={settings['language'] or 'auto'})"
            )
            segments, info = model.transcribe(
                tmp_audio,
                language=settings["language"],
                vad_filter=True,
                beam_size=1,
            )
            text = "".join(segment.text for segment in segments).strip()
            language = (getattr(info, "language", None) or settings["language"]
                        or "auto-detected")
            return {
                "text": text,
                "language": language,
                "method": "faster_whisper_local",
                "model": settings["model"],
                "device": "cpu",
                "compute_type": settings["compute_type"],
                "model_dir": settings["model_dir"],
            }
        except Exception as e:
            return {
                "isError": True,
                "content": f"faster-whisper transcription failed: {e}",
            }
        finally:
            try:
                os.unlink(tmp_audio)
            except OSError:
                pass

    def _run_local_backend(self, audio_data: bytes, audio_name: str) -> dict:
        """Dispatch to the configured local backend."""
        backend = self._get_local_backend()
        if backend == "cli":
            log("Using the legacy whisper CLI backend (STT_LOCAL_BACKEND=cli)")
            return self._transcribe_local(audio_data, audio_name)
        return self._transcribe_local_faster(audio_data, audio_name)

    def _finalize_result(self, result: dict) -> dict:
        """Normalize any backend result into the success/failure contract.

        NRA-6364: a transcription is only a success when it carries text.
        Empty or blank output becomes success:false with a reason, so the
        gateway can tell the user WHY the note failed instead of answering
        with an unrelated default message.
        """
        if result.get("isError"):
            result["success"] = False
            result.setdefault("message", result.get("content") or "unknown error")
            return result

        text = (result.get("text") or "").strip()
        if not text:
            method = result.get("method", "transcription")
            reason = (
                f"{method} returned empty text "
                "(audio may be silent or corrupted)"
            )
            result["success"] = False
            result["isError"] = True
            result["text"] = ""
            result["message"] = reason
            result["content"] = reason
            return result

        result["text"] = text
        result["success"] = True
        return result

    def _transcribe_local(self, audio_data: bytes, audio_name: str) -> dict:
        """Transcribe using local whisper CLI (legacy; STT_LOCAL_BACKEND=cli)"""
        try:
            # Determine audio extension
            ext = ".mp3"
            if audio_name.endswith(".ogg"):
                ext = ".ogg"
            elif audio_name.endswith(".wav"):
                ext = ".wav"
            elif audio_name.endswith(".m4a"):
                ext = ".m4a"
            elif audio_name.endswith(".webm"):
                ext = ".webm"

            # Write to temp file
            with tempfile.NamedTemporaryFile(suffix=ext, delete=False) as f:
                f.write(audio_data)
                tmp_audio = f.name

            try:
                log(f"Running local whisper on {tmp_audio}...")

                # Run whisper CLI
                result = subprocess.run(
                    [
                        "whisper",
                        tmp_audio,
                        "--model",
                        "small",
                        "--language",
                        "es",
                        "--output_format",
                        "txt",
                        "--output_dir",
                        tempfile.gettempdir(),
                    ],
                    capture_output=True,
                    text=True,
                    timeout=120,
                )

                if result.returncode != 0:
                    log(f"Whisper CLI error: {result.stderr}")
                    # Try without language specification
                    result = subprocess.run(
                        [
                            "whisper",
                            tmp_audio,
                            "--model",
                            "small",
                            "--output_format",
                            "txt",
                            "--output_dir",
                            tempfile.gettempdir(),
                        ],
                        capture_output=True,
                        text=True,
                        timeout=120,
                    )

                if result.returncode != 0:
                    return {
                        "isError": True,
                        "content": f"Whisper CLI failed: {result.stderr}",
                    }

                # Read output file
                base_name = os.path.splitext(os.path.basename(tmp_audio))[0]
                txt_file = os.path.join(tempfile.gettempdir(), f"{base_name}.txt")

                if os.path.exists(txt_file):
                    with open(txt_file, "r") as f:
                        text = f.read().strip()
                    try:
                        os.unlink(txt_file)
                    except:
                        pass

                    log(f"Transcription complete: {len(text)} chars")
                    return {
                        "text": text,
                        "language": "auto-detected",
                        "method": "whisper_cli_local",
                    }
                else:
                    return {"isError": True, "content": "Whisper output file not found"}

            finally:
                try:
                    os.unlink(tmp_audio)
                except:
                    pass

        except FileNotFoundError:
            return {
                "isError": True,
                "content": "Whisper CLI not found. Install with: pip install openai-whisper",
            }
        except subprocess.TimeoutExpired:
            return {"isError": True, "content": "Whisper transcription timeout (120s)"}
        except Exception as e:
            return {"isError": True, "content": f"Local Whisper error: {str(e)}"}

    def _transcribe_whisper_api(self, audio_data: bytes) -> dict:
        api_key = self._get_stt_api_key()
        api_base = self._get_stt_api_base()
        model = self._get_stt_model()

        if not self._is_stt_api_key_configured():
            return {
                "isError": True,
                "content": "STT API key not configured (set STT_API_KEY or OPENAI_API_KEY)",
            }

        try:
            files = {
                "file": ("audio.mp3", io.BytesIO(audio_data), "audio/mpeg"),
                "model": (None, model),
                "response_format": (None, "json"),
            }

            headers = {"Authorization": f"Bearer {api_key}"}

            resp = requests.post(
                f"{api_base}/audio/transcriptions",
                files=files,
                headers=headers,
                timeout=60,
            )
            resp.raise_for_status()

            result = resp.json()
            text = result.get("text", "")

            log(f"Whisper API transcription: {len(text)} chars")

            return {
                "text": text.strip(),
                "language": "auto-detected",
                "method": "whisper_api",
                "provider": "openai-compatible",
                "model": model,
                "api_base": api_base,
            }

        except Exception as e:
            return {"isError": True, "content": f"Whisper API error: {str(e)}"}

    def transcribe(self, attachment_id: int) -> dict:
        """Transcribe an Odoo attachment.

        Contract (NRA-6364): the returned dict always carries "success".
        Success => non-empty "text" plus "method". Failure => "message" with
        the reason and "isError": True. Never text:"" with success:true.
        """
        log(f"Starting transcription for attachment {attachment_id}")

        attach_result = self._download_attachment(attachment_id)
        if attach_result.get("isError"):
            return self._finalize_result(attach_result)

        audio_data = attach_result["data"]
        audio_name = attach_result["name"]
        provider = self._get_stt_provider()
        log(f"STT provider mode: {provider}")

        if provider == "openai":
            log("Using Whisper API only...")
            return self._finalize_result(self._transcribe_whisper_api(audio_data))

        result = self._finalize_result(self._run_local_backend(audio_data, audio_name))
        if result.get("success"):
            return result

        local_reason = result.get("message", "local transcription failed")
        log(f"Local STT failed: {local_reason}")

        if provider == "local":
            # A hard local promise: never reach for the cloud under this mode.
            result["message"] = (
                f"Local transcription failed (STT_PROVIDER=local): {local_reason}"
            )
            result["content"] = result["message"]
            return result

        # STT_PROVIDER=auto: local is preferred, the API is the fallback.
        log("Falling back to Whisper API (STT_PROVIDER=auto)...")
        api_result = self._finalize_result(self._transcribe_whisper_api(audio_data))
        if api_result.get("success"):
            # The payload declares which backend won and why local lost (CA3).
            api_result["fallback_from_local"] = local_reason
            return api_result

        api_reason = api_result.get("message", "unknown error")
        return {
            "success": False,
            "isError": True,
            "method": "none",
            "message": (
                f"Local transcription failed ({local_reason}); "
                f"API fallback failed ({api_reason})"
            ),
            "content": (
                f"Local transcription failed ({local_reason}); "
                f"API fallback failed ({api_reason})"
            ),
        }


stt_manager = WhisperSTT()


def _warmup_local_model():
    """Load the local model at startup when STT_LOCAL_WARMUP=1 (NRA-6364).

    Turns the first-use cost (model load, or download on a cold cache) into
    startup cost. Failures are logged, never fatal: the first transcription
    retries the load.
    """
    if os.environ.get("STT_LOCAL_WARMUP", "").strip().lower() not in {"1", "true", "yes"}:
        return
    provider = stt_manager._get_stt_provider()
    if provider == "openai":
        return  # the API never touches the local model; do not waste RAM
    if stt_manager._get_local_backend() != "faster":
        return  # the CLI backend has nothing to preload
    try:
        stt_manager._get_local_model()
        log("Local faster-whisper model warmed up (STT_LOCAL_WARMUP=1)")
    except Exception as e:
        log(f"Local model warmup failed (will retry on first use): {e}")


def build_tools():
    return [
        {
            "name": "whisper-transcribe",
            "description": (
                "Transcribe voice messages from Odoo attachments to text. "
                "Uses STT_PROVIDER mode: local | openai | auto (default). "
                "Local means faster-whisper (CTranslate2) on CPU; "
                "auto falls back to an OpenAI-compatible endpoint when local "
                "is unavailable. Failures answer with success:false and the reason. "
                "Use this when user sends a voice note or audio attachment that needs transcription."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "attachment_id": {
                        "type": "integer",
                        "description": "The Odoo ir.attachment record ID to transcribe",
                    }
                },
                "required": ["attachment_id"],
            },
        },
        {
            "name": "whisper-list-methods",
            "description": "List available transcription methods and their status.",
            "inputSchema": {"type": "object", "properties": {}},
        },
    ]


def handle_request(request: dict) -> dict | None:
    method = request.get("method")
    req_id = request.get("id")
    result = None

    if method == "initialize":
        result = {
            "protocolVersion": "2024-11-05",
            "capabilities": {"tools": {}},
            "serverInfo": {"name": "whisper-stt-mcp", "version": "1.1.0"},
        }

    elif method == "tools/list":
        result = {"tools": build_tools()}

    elif method == "tools/call":
        params = request.get("params", {})
        tool_name = params.get("name")
        tool_args = params.get("arguments", {})

        if tool_name == "whisper-transcribe":
            attachment_id = tool_args.get("attachment_id")

            if not attachment_id:
                res = {"isError": True, "content": "'attachment_id' is required"}
            else:
                log(f"Transcribing attachment {attachment_id}")
                res = stt_manager.transcribe(attachment_id)

                if res.get("success"):
                    payload = {
                        "success": True,
                        "text": res.get("text"),
                        "language": res.get("language"),
                        "method": res.get("method"),
                        "message": "Transcription complete. Use this text as the user's message.",
                    }
                    if res.get("fallback_from_local"):
                        # STT_PROVIDER=auto fell back to the API: record which
                        # backend won and why local lost (NRA-6364, CA3).
                        payload["fallback_from_local"] = res["fallback_from_local"]
                    res["content"] = json.dumps(payload)
                else:
                    # Honest failure (NRA-6364): the reason travels in the
                    # payload so the gateway can tell the user why the voice
                    # note could not be transcribed.
                    reason = res.get("message") or res.get("content") or "Unknown error"
                    res["isError"] = True
                    res["content"] = json.dumps(
                        {
                            "success": False,
                            "message": reason,
                            "method": res.get("method", ""),
                        }
                    )

        elif tool_name == "whisper-list-methods":
            # Check if the legacy whisper CLI is available
            try:
                result = subprocess.run(["which", "whisper"], capture_output=True)
                whisper_cli_available = result.returncode == 0
            except Exception:
                whisper_cli_available = False

            faster_whisper_available = _faster_whisper_available()
            provider_mode = stt_manager._get_stt_provider()
            api_available = stt_manager._is_stt_api_key_configured()
            settings = _local_model_settings()
            local_backend = settings["backend"]

            res = {
                "content": json.dumps(
                    {
                        "provider_mode": provider_mode,
                        "local_backend": local_backend,
                        "methods": {
                            "faster_whisper_local": {
                                "available": faster_whisper_available,
                                "active": local_backend == "faster",
                                "description": "Local faster-whisper (CTranslate2, CPU)",
                                "model": settings["model"],
                                "compute_type": settings["compute_type"],
                                "cpu_threads": settings["cpu_threads"],
                                "model_dir": settings["model_dir"],
                                "language": settings["language"] or "auto",
                            },
                            "whisper_cli_local": {
                                "available": whisper_cli_available,
                                "active": local_backend == "cli",
                                "description": "Legacy whisper CLI (STT_LOCAL_BACKEND=cli); "
                                               "needs openai-whisper + ffmpeg",
                            },
                            "whisper_api": {
                                "available": api_available,
                                "description": "OpenAI-compatible Whisper API (requires key)",
                                "api_base": stt_manager._get_stt_api_base(),
                                "model": stt_manager._get_stt_model(),
                            },
                        },
                        "default": provider_mode,
                    }
                )
            }

        else:
            return {
                "jsonrpc": "2.0",
                "id": req_id,
                "error": {"code": -32601, "message": f"Unknown tool: {tool_name}"},
            }

        result = {
            "content": [{"type": "text", "text": res.get("content", "")}],
            "isError": res.get("isError", False),
        }

    elif method == "notifications/initialized":
        return None

    else:
        return {
            "jsonrpc": "2.0",
            "id": req_id,
            "error": {"code": -32601, "message": f"Unknown method: {method}"},
        }

    return {"jsonrpc": "2.0", "id": req_id, "result": result}


def main():
    log("Whisper STT MCP server v1.1 started (CLI mode)")
    _warmup_local_model()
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
        except json.JSONDecodeError as e:
            log(f"Invalid JSON received: {e}")
        except Exception as e:
            log(f"Unhandled error: {e}")


if __name__ == "__main__":
    main()
