"""Tests for the TinyASR local backend (NRA-6983).

Covers, per the spec test plan:
  - parsing the JSON output of the `odooclaw-tinyasr` sidecar (valid, empty,
    corrupted, non-zero exit code);
  - backend detection (binary + required models present/missing, optional
    tinypar, `${...}` placeholder values ignored);
  - the fallback chain tinyasr -> whisper CLI -> whisper API under every
    STT_PROVIDER mode;
  - `whisper-list-methods` reflecting the real availability of all methods.
"""

import importlib.util
import json
import pathlib
from unittest.mock import patch

import pytest


def load_server():
    path = pathlib.Path(__file__).resolve().parent.parent / "server.py"
    spec = importlib.util.spec_from_file_location("whisper_stt_server", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def make_fake_binary(tmp_path):
    """A file that is executable, standing in for the odooclaw-tinyasr binary."""
    binary = tmp_path / "odooclaw-tinyasr"
    binary.write_text("#!/bin/sh\nexit 0\n")
    binary.chmod(0o755)
    return str(binary)


def make_models_dir(tmp_path, with_para=True):
    """A models directory holding the required TinyASR files (non-empty)."""
    models = tmp_path / "tinyasr-models"
    models.mkdir()
    (models / "en-es-it-pt.tzf").write_bytes(b"fake-model-bytes")
    (models / "silero_vad.onnx").write_bytes(b"fake-vad-bytes")
    if with_para:
        (models / "tinypar.tpar").write_bytes(b"fake-para-bytes")
    return str(models)


TINYASR_JSON = json.dumps(
    {
        "text": "Hola, necesito un presupuesto.",
        "language": "es",
        "words": [
            {"text": "Hola,", "start": 0.0, "end": 0.24},
            {"text": "necesito", "start": 0.24, "end": 0.51},
            {"text": "un", "start": 0.51, "end": 0.6},
            {"text": "presupuesto.", "start": 0.6, "end": 1.02},
        ],
        "tinyasr_version": 10,
    }
)


# ---------------------------------------------------------------------------
# Output parser
# ---------------------------------------------------------------------------


def test_parse_tinyasr_output_valid(server_env):
    server = load_server()
    parsed = server.parse_tinyasr_output(TINYASR_JSON)
    assert parsed is not None
    assert parsed["text"] == "Hola, necesito un presupuesto."
    assert parsed["language"] == "es"
    assert len(parsed["words"]) == 4
    assert parsed["words"][0] == {"text": "Hola,", "start": 0.0, "end": 0.24}


def test_parse_tinyasr_output_empty_text(server_env):
    server = load_server()
    parsed = server.parse_tinyasr_output(
        json.dumps({"text": "", "language": "es", "words": [], "tinyasr_version": 10})
    )
    assert parsed is not None
    assert parsed["text"] == ""
    assert parsed["words"] == []


def test_parse_tinyasr_output_corrupted(server_env):
    server = load_server()
    assert server.parse_tinyasr_output("not json at all") is None
    assert server.parse_tinyasr_output("") is None
    # Valid JSON but not the expected object shape.
    assert server.parse_tinyasr_output("[1, 2, 3]") is None
    assert server.parse_tinyasr_output(json.dumps({"hello": "world"})) is None


# ---------------------------------------------------------------------------
# Backend detection
# ---------------------------------------------------------------------------


def test_tinyasr_status_available(server_env, tmp_path):
    server = load_server()
    models = make_models_dir(tmp_path)
    server_env(TINYASR_BIN=make_fake_binary(tmp_path))
    server_env(TINYASR_MODELS_DIR=models)
    stt = server.WhisperSTT()
    status = stt._tinyasr_status()
    assert status["available"] is True
    assert status["binary"].endswith("odooclaw-tinyasr")
    assert status["models_dir"] == models
    assert status["missing"] == []


def test_tinyasr_status_available_without_para(server_env, tmp_path):
    server = load_server()
    server_env(TINYASR_BIN=make_fake_binary(tmp_path))
    server_env(TINYASR_MODELS_DIR=make_models_dir(tmp_path, with_para=False))
    stt = server.WhisperSTT()
    status = stt._tinyasr_status()
    # tinypar.tpar is optional: its absence does not disable the backend.
    assert status["available"] is True
    assert status["missing"] == []


def test_tinyasr_status_missing_required_model(server_env, tmp_path):
    server = load_server()
    server_env(TINYASR_BIN=make_fake_binary(tmp_path))
    models = make_models_dir(tmp_path)
    pathlib.Path(models, "silero_vad.onnx").unlink()
    server_env(TINYASR_MODELS_DIR=models)
    stt = server.WhisperSTT()
    status = stt._tinyasr_status()
    assert status["available"] is False
    assert "silero_vad.onnx" in status["missing"]


def test_tinyasr_status_empty_model_file_counts_as_missing(server_env, tmp_path):
    server = load_server()
    server_env(TINYASR_BIN=make_fake_binary(tmp_path))
    models = make_models_dir(tmp_path)
    pathlib.Path(models, "en-es-it-pt.tzf").write_bytes(b"")
    server_env(TINYASR_MODELS_DIR=models)
    stt = server.WhisperSTT()
    status = stt._tinyasr_status()
    assert status["available"] is False
    assert "en-es-it-pt.tzf" in status["missing"]


def test_tinyasr_status_missing_binary(server_env, tmp_path):
    server = load_server()
    server_env(TINYASR_BIN="")
    server_env(TINYASR_MODELS_DIR=make_models_dir(tmp_path))
    # No binary anywhere: not even the fixed fallback path.
    with patch.object(server.WhisperSTT, "_TINYASR_DEFAULT_BIN", "/nonexistent/odooclaw-tinyasr"):
        with patch("shutil.which", return_value=None):
            stt = server.WhisperSTT()
            status = stt._tinyasr_status()
    assert status["available"] is False
    assert status["binary"] is None


def test_tinyasr_models_dir_ignores_placeholder(server_env, tmp_path, monkeypatch):
    server = load_server()
    # The MCP manager copies config env literally: a "${VAR}" value must be
    # treated as unconfigured, never as a directory name.
    monkeypatch.setenv("TINYASR_MODELS_DIR", "${TINYASR_MODELS_DIR}")
    monkeypatch.setenv("HOME", str(tmp_path))
    stt = server.WhisperSTT()
    resolved = stt._resolve_tinyasr_models_dir()
    assert not resolved.startswith("${")
    # Falls through to the deterministic candidate list; none of the fixed
    # candidates exists in this sandbox, so the user-level default wins.
    assert resolved == str(tmp_path / ".odooclaw" / "models" / "tinyasr")


def test_tinyasr_models_dir_env_wins(server_env, tmp_path):
    server = load_server()
    custom = make_models_dir(tmp_path)
    server_env(TINYASR_MODELS_DIR=custom)
    stt = server.WhisperSTT()
    assert stt._resolve_tinyasr_models_dir() == custom


# ---------------------------------------------------------------------------
# Sidecar invocation
# ---------------------------------------------------------------------------


def test_transcribe_tinyasr_success(server_env, tmp_path):
    server = load_server()
    binary = make_fake_binary(tmp_path)
    models = make_models_dir(tmp_path)
    server_env(TINYASR_BIN=binary)
    server_env(TINYASR_MODELS_DIR=models)
    stt = server.WhisperSTT()

    completed = patch("subprocess.run")
    with completed as run:
        run.return_value.returncode = 0
        run.return_value.stdout = TINYASR_JSON
        run.return_value.stderr = ""
        result = stt._transcribe_tinyasr(b"fake-audio", "voice.ogg")

    assert result.get("isError") is not True
    assert result["method"] == "tinyasr"
    assert result["language"] == "es"
    assert result["text"] == "Hola, necesito un presupuesto."

    argv = run.call_args.args[0]
    assert argv[0] == binary
    assert "--format" in argv and "json" in argv
    assert "--lang" in argv and "es" in argv
    assert "--models-dir" in argv and models in argv
    # The audio is passed as a real temp file path (positional argument).
    assert any(a.endswith(".ogg") for a in argv)


def test_transcribe_tinyasr_honors_lang_env(server_env, tmp_path):
    server = load_server()
    server_env(TINYASR_BIN=make_fake_binary(tmp_path))
    server_env(TINYASR_MODELS_DIR=make_models_dir(tmp_path))
    server_env(TINYASR_LANG="pt")
    stt = server.WhisperSTT()

    with patch("subprocess.run") as run:
        run.return_value.returncode = 0
        run.return_value.stdout = json.dumps(
            {"text": "ola", "language": "pt", "words": [], "tinyasr_version": 10}
        )
        result = stt._transcribe_tinyasr(b"audio", "voice.ogg")

    argv = run.call_args.args[0]
    assert argv[argv.index("--lang") + 1] == "pt"
    assert result["language"] == "pt"


def test_transcribe_tinyasr_nonzero_exit(server_env, tmp_path):
    server = load_server()
    server_env(TINYASR_BIN=make_fake_binary(tmp_path))
    server_env(TINYASR_MODELS_DIR=make_models_dir(tmp_path))
    stt = server.WhisperSTT()

    with patch("subprocess.run") as run:
        run.return_value.returncode = 1
        run.return_value.stdout = ""
        run.return_value.stderr = "model pack version mismatch"
        result = stt._transcribe_tinyasr(b"audio", "voice.ogg")

    assert result.get("isError") is True
    assert "model pack version mismatch" in result["content"]


def test_transcribe_tinyasr_corrupted_output(server_env, tmp_path):
    server = load_server()
    server_env(TINYASR_BIN=make_fake_binary(tmp_path))
    server_env(TINYASR_MODELS_DIR=make_models_dir(tmp_path))
    stt = server.WhisperSTT()

    with patch("subprocess.run") as run:
        run.return_value.returncode = 0
        run.return_value.stdout = "<<<not json>>>"
        run.return_value.stderr = ""
        result = stt._transcribe_tinyasr(b"audio", "voice.ogg")

    assert result.get("isError") is True


# ---------------------------------------------------------------------------
# Fallback chain (transcribe)
# ---------------------------------------------------------------------------


def _stub_download(server):
    return patch.object(
        server.WhisperSTT,
        "_download_attachment",
        return_value={"data": b"audio-bytes", "name": "voice.ogg", "mimetype": "audio/ogg"},
    )


def test_chain_tinyasr_success_skips_whisper_cli(server_env):
    server = load_server()
    stt = server.WhisperSTT()
    with _stub_download(server):
        with patch.object(
            server.WhisperSTT, "_tinyasr_status", return_value={"available": True}
        ):
            with patch.object(
                server.WhisperSTT,
                "_transcribe_tinyasr",
                return_value={"text": "hola", "language": "es", "method": "tinyasr"},
            ) as tiny:
                with patch.object(server.WhisperSTT, "_transcribe_local") as local:
                    result = stt.transcribe(1)
    assert result["method"] == "tinyasr"
    assert result["text"] == "hola"
    tiny.assert_called_once()
    local.assert_not_called()


def test_chain_tinyasr_unavailable_falls_back_to_whisper_cli(server_env, capsys):
    server = load_server()
    stt = server.WhisperSTT()
    with _stub_download(server):
        with patch.object(
            server.WhisperSTT,
            "_tinyasr_status",
            return_value={"available": False, "binary": None, "models_dir": "/nope", "missing": ["en-es-it-pt.tzf"]},
        ):
            with patch.object(server.WhisperSTT, "_transcribe_tinyasr") as tiny:
                with patch.object(
                    server.WhisperSTT,
                    "_transcribe_local",
                    return_value={"text": "hola", "language": "auto-detected", "method": "whisper_cli_local"},
                ) as local:
                    result = stt.transcribe(1)
    assert result["method"] == "whisper_cli_local"
    tiny.assert_not_called()
    local.assert_called_once()
    # The concrete reason must be logged to stderr (spec AC3).
    assert "tinyasr" in capsys.readouterr().err.lower()


def test_chain_tinyasr_failure_falls_back_to_whisper_cli(server_env, capsys):
    server = load_server()
    stt = server.WhisperSTT()
    with _stub_download(server):
        with patch.object(
            server.WhisperSTT, "_tinyasr_status", return_value={"available": True}
        ):
            with patch.object(
                server.WhisperSTT,
                "_transcribe_tinyasr",
                return_value={"isError": True, "content": "tinyasr failed: pack mismatch"},
            ):
                with patch.object(
                    server.WhisperSTT,
                    "_transcribe_local",
                    return_value={"text": "hola", "language": "auto-detected", "method": "whisper_cli_local"},
                ) as local:
                    result = stt.transcribe(1)
    assert result["method"] == "whisper_cli_local"
    local.assert_called_once()
    assert "tinyasr failed" in capsys.readouterr().err


def test_chain_tinyasr_empty_text_falls_back_to_whisper_cli(server_env):
    server = load_server()
    stt = server.WhisperSTT()
    with _stub_download(server):
        with patch.object(
            server.WhisperSTT, "_tinyasr_status", return_value={"available": True}
        ):
            with patch.object(
                server.WhisperSTT,
                "_transcribe_tinyasr",
                return_value={"text": "", "language": "es", "method": "tinyasr"},
            ):
                with patch.object(
                    server.WhisperSTT,
                    "_transcribe_local",
                    return_value={"text": "hola", "language": "auto-detected", "method": "whisper_cli_local"},
                ) as local:
                    result = stt.transcribe(1)
    # An empty transcript is not accepted from tinyasr: whisper CLI gets a turn.
    assert result["method"] == "whisper_cli_local"
    local.assert_called_once()


def test_chain_both_fail_local_provider_is_error(server_env):
    server = load_server()
    stt = server.WhisperSTT()
    with _stub_download(server):
        with patch.object(
            server.WhisperSTT, "_tinyasr_status", return_value={"available": False}
        ):
            with patch.object(
                server.WhisperSTT,
                "_transcribe_local",
                return_value={"isError": True, "content": "Whisper CLI not found"},
            ):
                server_env(STT_PROVIDER="local")
                result = stt.transcribe(1)
    assert result.get("isError") is True


def test_chain_both_fail_auto_provider_uses_api(server_env):
    server = load_server()
    stt = server.WhisperSTT()
    with _stub_download(server):
        with patch.object(
            server.WhisperSTT, "_tinyasr_status", return_value={"available": False}
        ):
            with patch.object(
                server.WhisperSTT,
                "_transcribe_local",
                return_value={"isError": True, "content": "Whisper CLI not found"},
            ):
                with patch.object(
                    server.WhisperSTT,
                    "_transcribe_whisper_api",
                    return_value={"text": "hola", "language": "auto-detected", "method": "whisper_api"},
                ) as api:
                    server_env(STT_PROVIDER="auto")
                    result = stt.transcribe(1)
    assert result["method"] == "whisper_api"
    api.assert_called_once()


def test_chain_openai_provider_goes_straight_to_api(server_env):
    server = load_server()
    stt = server.WhisperSTT()
    with _stub_download(server):
        with patch.object(
            server.WhisperSTT,
            "_transcribe_whisper_api",
            return_value={"text": "hola", "language": "auto-detected", "method": "whisper_api"},
        ) as api:
            with patch.object(server.WhisperSTT, "_transcribe_tinyasr") as tiny:
                server_env(STT_PROVIDER="openai")
                result = stt.transcribe(1)
    assert result["method"] == "whisper_api"
    api.assert_called_once()
    tiny.assert_not_called()


# ---------------------------------------------------------------------------
# whisper-list-methods
# ---------------------------------------------------------------------------


def test_list_methods_reports_tinyasr(server_env, tmp_path):
    server = load_server()
    server_env(TINYASR_BIN=make_fake_binary(tmp_path))
    server_env(TINYASR_MODELS_DIR=make_models_dir(tmp_path))
    response = server.handle_request(
        {"jsonrpc": "2.0", "id": 1, "method": "tools/call",
         "params": {"name": "whisper-list-methods", "arguments": {}}}
    )
    payload = json.loads(response["result"]["content"][0]["text"])
    methods = payload["methods"]
    assert "tinyasr" in methods
    assert methods["tinyasr"]["available"] is True
    assert methods["tinyasr"]["binary"].endswith("odooclaw-tinyasr")
    assert methods["tinyasr"]["models_dir"].endswith("tinyasr-models")
    assert methods["tinyasr"]["missing"] == []
    # The historical methods stay.
    assert "whisper_cli_local" in methods
    assert "whisper_api" in methods


def test_list_methods_reports_tinyasr_missing(server_env, tmp_path, monkeypatch):
    server = load_server()
    server_env(TINYASR_BIN="")
    server_env(TINYASR_MODELS_DIR=str(tmp_path / "empty-dir"))
    with patch.object(server.WhisperSTT, "_TINYASR_DEFAULT_BIN", "/nonexistent/odooclaw-tinyasr"):
        with patch("shutil.which", return_value=None):
            response = server.handle_request(
                {"jsonrpc": "2.0", "id": 1, "method": "tools/call",
                 "params": {"name": "whisper-list-methods", "arguments": {}}}
            )
    payload = json.loads(response["result"]["content"][0]["text"])
    tinyasr = payload["methods"]["tinyasr"]
    assert tinyasr["available"] is False
    assert "en-es-it-pt.tzf" in tinyasr["missing"]
    assert "silero_vad.onnx" in tinyasr["missing"]


# ---------------------------------------------------------------------------
# Fixture helpers
# ---------------------------------------------------------------------------

@pytest.fixture
def server_env(monkeypatch):
    """Set (or clear) the TinyASR-related env vars for one test."""

    def _apply(**kwargs):
        for key, value in kwargs.items():
            if value is None:
                monkeypatch.delenv(key, raising=False)
            else:
                monkeypatch.setenv(key, str(value))

    # Deterministic defaults: no tinyasr config unless a test sets it.
    _apply(
        TINYASR_BIN=None,
        TINYASR_MODELS_DIR=None,
        TINYASR_LANG=None,
        STT_PROVIDER="auto",
        STT_API_KEY="",
        OPENAI_API_KEY="",
    )
    return _apply