"""NRA-6364 — local STT backend (faster-whisper) and honest failure.

The client's VPS could not transcribe locally: the only local branch shelled
out to the ``whisper`` CLI with ``--model small`` (needs torch + ffmpeg,
neither present), while the docs promised ``faster_whisper`` with ``tiny``.
These tests pin the new contract:

- ``STT_PROVIDER=local`` transcribes with faster-whisper (CTranslate2, CPU)
  and NEVER touches the network (acceptance criterion 1).
- The model is loaded once per process and cached (acceptance criterion 2).
- ``STT_PROVIDER=auto`` prefers local; with the package missing it falls back
  to the API and the payload declares which backend won (criterion 3).
- Empty or broken audio is ``success:false`` with a reason — never
  ``text:""`` with ``success:true`` (criterion 4).
- The OpenAI-compatible request payload is byte-for-byte what it was before
  (criterion 9, no cloud regression).

Everything runs without a live Odoo and without downloading any model: the
attachment read is stubbed and ``faster_whisper`` is replaced by a double
injected into ``sys.modules`` (the CI job must not pay the ~461 MB model
download). The real-model run lives in ``test_integration_local.py``, gated
behind ``STT_LOCAL_INTEGRATION=1``.
"""

import base64
import io
import json
import os
import sys
import types

import pytest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

import server  # noqa: E402

# Fake audio: bytes are opaque to the double, only their length matters.
AUDIO = b"ID3\x03\x00\x00\x00" + b"\x11" * 510  # 518 fake bytes
AUDIO_B64 = base64.b64encode(AUDIO).decode()

KNOWN_TEXT = "El pedido llega el viernes a la oficina."


class FakeSegment:
    def __init__(self, text):
        self.text = text


class FakeInfo:
    def __init__(self, language="es"):
        self.language = language


class FakeWhisperModel:
    """Double of faster_whisper.WhisperModel.

    Records how many times it was instantiated (criterion 2: one load per
    process) and what it was configured with, so the settings wiring can be
    asserted without loading anything.
    """

    instances = []
    init_calls = 0

    def __init__(self, model_name, download_root=None, device=None,
                 compute_type=None, cpu_threads=None, **kwargs):
        FakeWhisperModel.init_calls += 1
        self.model_name = model_name
        self.download_root = download_root
        self.device = device
        self.compute_type = compute_type
        self.cpu_threads = cpu_threads
        self.kwargs = kwargs
        # Per-test scripting
        self.transcribe_text = KNOWN_TEXT
        self.transcribe_error = None
        self.transcribe_calls = []
        FakeWhisperModel.instances.append(self)

    def transcribe(self, path, language=None, vad_filter=None, beam_size=None, **kwargs):
        self.transcribe_calls.append({
            "path": path,
            "language": language,
            "vad_filter": vad_filter,
            "beam_size": beam_size,
        })
        if self.transcribe_error is not None:
            raise self.transcribe_error
        if self.transcribe_text is None:
            return [], FakeInfo(language or "es")
        return [FakeSegment(self.transcribe_text)], FakeInfo(language or "es")


class FakePostResponse:
    def __init__(self, payload):
        self._payload = payload

    def raise_for_status(self):
        pass

    def json(self):
        return self._payload


@pytest.fixture(autouse=True)
def clean_state():
    """Reset the module-level model cache and the double's counters."""
    FakeWhisperModel.instances = []
    FakeWhisperModel.init_calls = 0
    server._LOCAL_MODEL_CACHE.clear()
    server._LOCAL_MODEL_CACHE["key"] = None
    server._LOCAL_MODEL_CACHE["model"] = None
    saved = sys.modules.get("faster_whisper", NotImplemented)
    yield
    if saved is NotImplemented:
        sys.modules.pop("faster_whisper", None)
    else:
        sys.modules["faster_whisper"] = saved
    server._LOCAL_MODEL_CACHE.clear()
    server._LOCAL_MODEL_CACHE["key"] = None
    server._LOCAL_MODEL_CACHE["model"] = None


@pytest.fixture
def fake_backend(monkeypatch):
    """Install the faster_whisper double; return the fake module."""
    module = types.ModuleType("faster_whisper")
    module.WhisperModel = FakeWhisperModel
    monkeypatch.setitem(sys.modules, "faster_whisper", module)
    return module


@pytest.fixture
def missing_backend(monkeypatch):
    """Make ``import faster_whisper`` fail, as on a host without the package."""
    monkeypatch.setitem(sys.modules, "faster_whisper", None)


@pytest.fixture
def api_recorder(monkeypatch):
    """Capture every requests.post call; serve a canned transcription."""
    calls = []

    def fake_post(url, **kwargs):
        calls.append({"url": url, **kwargs})
        return FakePostResponse({"text": "Transcripción desde la nube."})

    monkeypatch.setattr(server.requests, "post", fake_post)
    return calls


@pytest.fixture
def apiForbidden(monkeypatch):
    """Fail the test loudly if any network call is attempted."""

    def forbidden_post(*args, **kwargs):
        raise AssertionError("the local path must not call the API: "
                             f"post({args!r}, {kwargs!r})")

    monkeypatch.setattr(server.requests, "post", forbidden_post)


def make_skill(monkeypatch, **env):
    """A WhisperSTT instance with the attachment read stubbed out.

    STT_PROVIDER is NOT touched here: tests set it explicitly (and the test
    environment never defines it, so the server default "auto" applies when
    a test leaves it alone).
    """
    for key, value in env.items():
        monkeypatch.setenv(key, value)
    skill = server.WhisperSTT()
    skill._download_attachment = lambda attachment_id: {
        "data": AUDIO,
        "name": "Voice-2026-12-08-49770.mp3",
        "mimetype": "audio/mpeg",
    }
    return skill


# ---------------------------------------------------------------------------
# Criterion 1 — local transcription without the cloud
# ---------------------------------------------------------------------------

def test_local_provider_transcribes_with_faster_whisper(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    monkeypatch.setenv("STT_API_BASE", "http://127.0.0.1:9/v1")  # unreachable on purpose
    skill = make_skill(monkeypatch)

    result = skill.transcribe(49770)

    assert result["success"] is True
    assert result["method"] == "faster_whisper_local"
    assert result["text"] == KNOWN_TEXT
    assert result["language"] == "es"
    assert result["device"] == "cpu"
    assert result["compute_type"] == "int8"
    assert result["model"] == "small"
    assert "model_dir" in result


def test_local_backend_defaults(monkeypatch, fake_backend):
    """Documented defaults: small / int8 / 0 threads / es / cache dir."""
    monkeypatch.setenv("STT_PROVIDER", "local")
    skill = make_skill(monkeypatch)

    settings = server._local_model_settings()
    assert settings["model"] == "small"
    assert settings["compute_type"] == "int8"
    assert settings["cpu_threads"] == 0
    assert settings["language"] == "es"
    assert settings["model_dir"].endswith(".cache/odooclaw/whisper")
    assert not settings["model_dir"].startswith("~")

    skill.transcribe(1)
    model = FakeWhisperModel.instances[0]
    assert model.model_name == "small"
    assert model.device == "cpu"
    assert model.compute_type == "int8"
    assert model.download_root == settings["model_dir"]


def test_local_backend_env_overrides(monkeypatch, fake_backend):
    monkeypatch.setenv("STT_PROVIDER", "local")
    monkeypatch.setenv("STT_LOCAL_MODEL", "base")
    monkeypatch.setenv("STT_LOCAL_COMPUTE_TYPE", "int8_float16")
    monkeypatch.setenv("STT_LOCAL_CPU_THREADS", "4")
    monkeypatch.setenv("STT_LOCAL_LANGUAGE", "gl")
    monkeypatch.setenv("STT_LOCAL_MODEL_DIR", "~/custom/whisper")
    skill = make_skill(monkeypatch)

    result = skill.transcribe(1)

    assert result["success"] is True
    model = FakeWhisperModel.instances[0]
    assert model.model_name == "base"
    assert model.compute_type == "int8_float16"
    assert model.cpu_threads == 4
    assert model.download_root == os.path.expanduser("~/custom/whisper")
    # The configured language is passed to transcribe()
    assert model.transcribe_calls[0]["language"] == "gl"


# ---------------------------------------------------------------------------
# Criterion 2 — the model is loaded once per process
# ---------------------------------------------------------------------------

def test_model_loaded_once_across_two_transcriptions(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    skill = make_skill(monkeypatch)

    first = skill.transcribe(1)
    second = skill.transcribe(2)

    assert first["success"] and second["success"]
    assert FakeWhisperModel.init_calls == 1, (
        f"the model was loaded {FakeWhisperModel.init_calls} times; "
        "it must be cached per process"
    )
    assert server._LOCAL_MODEL_CACHE["model"] is FakeWhisperModel.instances[0]


def test_warmup_loads_the_model_and_is_idempotent(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    monkeypatch.setenv("STT_LOCAL_WARMUP", "1")
    make_skill(monkeypatch)

    server._warmup_local_model()
    assert FakeWhisperModel.init_calls == 1

    server._warmup_local_model()
    assert FakeWhisperModel.init_calls == 1, "warmup must reuse the cached model"


def test_warmup_skipped_for_openai_provider(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "openai")
    monkeypatch.setenv("STT_LOCAL_WARMUP", "1")
    make_skill(monkeypatch)

    server._warmup_local_model()
    assert FakeWhisperModel.init_calls == 0, (
        "warming a local model the provider never uses wastes RAM"
    )


# ---------------------------------------------------------------------------
# Criterion 3 — auto prefers local and declares the winner
# ---------------------------------------------------------------------------

def test_auto_prefers_local_and_declares_it(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "auto")
    skill = make_skill(monkeypatch)

    result = skill.transcribe(1)

    assert result["success"] is True
    assert result["method"] == "faster_whisper_local"
    assert result.get("fallback_from_local") is None or "fallback_from_local" not in result


def test_auto_falls_back_to_api_when_backend_missing(monkeypatch, missing_backend, api_recorder):
    monkeypatch.setenv("STT_PROVIDER", "auto")
    monkeypatch.setenv("STT_API_KEY", "sk-test")
    monkeypatch.setenv("STT_API_BASE", "https://proxy.example/v1")
    skill = make_skill(monkeypatch)

    result = skill.transcribe(1)

    assert result["success"] is True
    assert result["method"] == "whisper_api", "the payload must declare the API won"
    assert "faster-whisper" in result.get("fallback_from_local", ""), (
        "the payload must record why local lost"
    )
    assert len(api_recorder) == 1
    assert api_recorder[0]["url"] == "https://proxy.example/v1/audio/transcriptions"


def test_auto_success_payload_carries_fallback_note(monkeypatch, missing_backend):
    """handle_request surfaces the fallback note in the MCP payload (CA3)."""
    monkeypatch.setenv("STT_PROVIDER", "auto")
    monkeypatch.setenv("STT_API_KEY", "sk-test")
    monkeypatch.setitem(sys.modules, "faster_whisper", None)

    captured = {}

    def fake_post(url, **kwargs):
        captured["url"] = url
        return FakePostResponse({"text": "Texto de la nube."})

    monkeypatch.setattr(server.requests, "post", fake_post)
    monkeypatch.setattr(server.stt_manager, "_download_attachment",
                        lambda aid: {"data": AUDIO, "name": "v.mp3", "mimetype": "audio/mpeg"})

    response = server.handle_request({
        "jsonrpc": "2.0", "id": 1, "method": "tools/call",
        "params": {"name": "whisper-transcribe", "arguments": {"attachment_id": 1}},
    })
    payload = json.loads(response["result"]["content"][0]["text"])

    assert response["result"]["isError"] is False
    assert payload["success"] is True
    assert payload["method"] == "whisper_api"
    assert "faster-whisper" in payload.get("fallback_from_local", "")


# ---------------------------------------------------------------------------
# Criterion 4 — no fake transcriptions
# ---------------------------------------------------------------------------

def test_empty_transcript_is_a_failure_with_reason(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    skill = make_skill(monkeypatch)

    # Script the double to return no segments (silent audio).
    real_get_model = skill._get_local_model

    def get_silent_model():
        model, _ = real_get_model()
        model.transcribe_text = None
        return model, False

    monkeypatch.setattr(skill, "_get_local_model", get_silent_model)

    result = skill.transcribe(1)

    assert result["success"] is False
    assert "empty" in result["message"].lower()
    assert result.get("isError") is True


def test_model_error_is_reported_with_its_reason(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    skill = make_skill(monkeypatch)

    real_get_model = skill._get_local_model

    def get_broken_model():
        model, _ = real_get_model()
        model.transcribe_error = RuntimeError("invalid audio data")
        return model, False

    monkeypatch.setattr(skill, "_get_local_model", get_broken_model)

    result = skill.transcribe(1)

    assert result["success"] is False
    assert "invalid audio data" in result["message"]


def test_missing_backend_under_local_is_an_error_not_a_silent_success(
        monkeypatch, missing_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    skill = make_skill(monkeypatch)

    result = skill.transcribe(1)

    assert result["success"] is False
    assert "faster-whisper" in result["message"]
    assert result.get("code") == "backend_missing"


def test_local_provider_failure_never_falls_back_to_api(monkeypatch, fake_backend, api_recorder):
    """STT_PROVIDER=local is a hard promise: no cloud under any circumstance."""
    monkeypatch.setenv("STT_PROVIDER", "local")
    monkeypatch.setenv("STT_API_KEY", "sk-test")
    skill = make_skill(monkeypatch)

    real_get_model = skill._get_local_model

    def get_broken_model():
        model, _ = real_get_model()
        model.transcribe_error = RuntimeError("model exploded")
        return model, False

    monkeypatch.setattr(skill, "_get_local_model", get_broken_model)

    result = skill.transcribe(1)

    assert result["success"] is False
    assert "model exploded" in result["message"]
    assert api_recorder == [], "provider=local must not call the API"


def test_api_empty_text_is_a_failure_not_success(monkeypatch):
    monkeypatch.setenv("STT_PROVIDER", "openai")
    monkeypatch.setenv("STT_API_KEY", "sk-test")

    def empty_post(url, **kwargs):
        return FakePostResponse({"text": "   "})

    monkeypatch.setattr(server.requests, "post", empty_post)
    skill = make_skill(monkeypatch)

    result = skill.transcribe(1)

    assert result["success"] is False
    assert result.get("isError") is True
    assert "empty" in result["message"].lower()


def test_auto_both_backends_failed_reports_both_reasons(monkeypatch, missing_backend):
    monkeypatch.setenv("STT_PROVIDER", "auto")
    monkeypatch.setenv("STT_API_KEY", "sk-test")
    monkeypatch.setitem(sys.modules, "faster_whisper", None)

    def failing_post(url, **kwargs):
        raise OSError("proxy unreachable")

    monkeypatch.setattr(server.requests, "post", failing_post)
    skill = make_skill(monkeypatch)

    result = skill.transcribe(1)

    assert result["success"] is False
    assert "faster-whisper" in result["message"]
    assert "proxy unreachable" in result["message"]


# ---------------------------------------------------------------------------
# Criterion 9 — the cloud request payload is unchanged
# ---------------------------------------------------------------------------

def test_openai_request_payload_is_the_same_as_before(monkeypatch, api_recorder):
    monkeypatch.setenv("STT_PROVIDER", "openai")
    monkeypatch.setenv("STT_API_KEY", "sk-test")
    monkeypatch.setenv("STT_API_BASE", "https://litellm.example.sslip.io/v1/")
    monkeypatch.setenv("STT_OPENAI_MODEL", "audio-transcription")
    skill = make_skill(monkeypatch)

    result = skill.transcribe(49770)

    assert len(api_recorder) == 1
    call = api_recorder[0]
    # Trailing slash on the base is stripped, endpoint identical to today.
    assert call["url"] == "https://litellm.example.sslip.io/v1/audio/transcriptions"
    assert call["headers"] == {"Authorization": "Bearer sk-test"}
    assert call["timeout"] == 60

    files = call["files"]
    assert files["model"] == (None, "audio-transcription")
    assert files["response_format"] == (None, "json")
    name, stream, mimetype = files["file"]
    assert name == "audio.mp3"
    assert mimetype == "audio/mpeg"
    assert stream.read() == AUDIO

    assert result["success"] is True
    assert result["method"] == "whisper_api"
    assert result["provider"] == "openai-compatible"
    assert result["model"] == "audio-transcription"
    assert result["api_base"] == "https://litellm.example.sslip.io/v1"


def test_invalid_provider_falls_back_to_auto(monkeypatch, fake_backend, apiForbidden):
    """Pre-existing semantics guarded: a garbage STT_PROVIDER means auto."""
    monkeypatch.setenv("STT_PROVIDER", "banana")
    skill = make_skill(monkeypatch)

    assert skill._get_stt_provider() == "auto"


# ---------------------------------------------------------------------------
# Backend selection: the legacy whisper CLI stays reachable, never default
# ---------------------------------------------------------------------------

def test_backend_cli_routes_to_the_legacy_whisper_cli(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    monkeypatch.setenv("STT_LOCAL_BACKEND", "cli")
    skill = make_skill(monkeypatch)

    called = {}

    def fake_cli(audio_data, audio_name):
        called["args"] = (audio_data, audio_name)
        return {"text": "CLI text", "language": "auto-detected", "method": "whisper_cli_local"}

    monkeypatch.setattr(skill, "_transcribe_local", fake_cli)

    result = skill.transcribe(1)

    assert result["success"] is True
    assert result["method"] == "whisper_cli_local"
    assert called["args"] == (AUDIO, "Voice-2026-12-08-49770.mp3")
    assert FakeWhisperModel.init_calls == 0, "the CLI backend must not load faster-whisper"


def test_default_backend_is_faster_whisper(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    skill = make_skill(monkeypatch)
    assert skill._get_local_backend() == "faster"

    monkeypatch.setenv("STT_LOCAL_BACKEND", "typo")
    assert skill._get_local_backend() == "faster", "an invalid backend must not break the default"


# ---------------------------------------------------------------------------
# MCP payload shapes (what the gateway's Go side parses)
# ---------------------------------------------------------------------------

def _call_tool(monkeypatch, tool, arguments, env=None):
    for key, value in (env or {}).items():
        monkeypatch.setenv(key, value)
    monkeypatch.setattr(server.stt_manager, "_download_attachment",
                        lambda aid: {"data": AUDIO, "name": "v.mp3", "mimetype": "audio/mpeg"})
    response = server.handle_request({
        "jsonrpc": "2.0", "id": 7, "method": "tools/call",
        "params": {"name": tool, "arguments": arguments},
    })
    return response


def test_transcribe_success_payload_shape(monkeypatch, fake_backend, apiForbidden):
    response = _call_tool(monkeypatch, "whisper-transcribe", {"attachment_id": 5},
                          env={"STT_PROVIDER": "local"})
    result = response["result"]
    assert result["isError"] is False
    payload = json.loads(result["content"][0]["text"])
    assert payload["success"] is True
    assert payload["text"] == KNOWN_TEXT
    assert payload["language"] == "es"
    assert payload["method"] == "faster_whisper_local"
    assert "message" in payload


def test_transcribe_failure_payload_shape(monkeypatch, missing_backend, api_recorder):
    monkeypatch.setenv("STT_API_KEY", "")
    monkeypatch.delenv("STT_API_KEY", raising=False)
    response = _call_tool(monkeypatch, "whisper-transcribe", {"attachment_id": 5},
                          env={"STT_PROVIDER": "local"})
    result = response["result"]
    assert result["isError"] is True, "a failed transcription must surface as a tool error"
    payload = json.loads(result["content"][0]["text"])
    assert payload["success"] is False
    assert payload["message"], "the failure must carry a reason"
    assert "faster-whisper" in payload["message"]


def test_list_methods_reports_the_real_local_backend(monkeypatch, fake_backend):
    monkeypatch.setenv("STT_PROVIDER", "auto")
    monkeypatch.setenv("STT_LOCAL_MODEL", "base")
    monkeypatch.setenv("STT_LOCAL_MODEL_DIR", "/srv/whisper-models")
    response = _call_tool(monkeypatch, "whisper-list-methods", {})
    payload = json.loads(response["result"]["content"][0]["text"])

    methods = payload["methods"]
    assert methods["faster_whisper_local"]["available"] is True
    assert methods["faster_whisper_local"]["active"] is True
    assert methods["faster_whisper_local"]["model"] == "base"
    assert methods["faster_whisper_local"]["model_dir"] == "/srv/whisper-models"
    assert methods["faster_whisper_local"]["compute_type"] == "int8"
    assert payload["local_backend"] == "faster"
    assert payload["provider_mode"] == "auto"
    assert "whisper_cli_local" in methods
    assert "whisper_api" in methods


def test_list_methods_reports_missing_backend(monkeypatch, missing_backend):
    response = _call_tool(monkeypatch, "whisper-list-methods", {})
    payload = json.loads(response["result"]["content"][0]["text"])
    assert payload["methods"]["faster_whisper_local"]["available"] is False


def test_attachment_download_error_is_honest(monkeypatch, fake_backend, apiForbidden):
    monkeypatch.setenv("STT_PROVIDER", "local")
    skill = make_skill(monkeypatch)
    skill._download_attachment = lambda aid: {
        "isError": True, "content": "Error reading attachment: AccessError"}

    result = skill.transcribe(1)

    assert result["success"] is False
    assert "AccessError" in result["message"]