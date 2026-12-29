import importlib.util
import pathlib
from unittest.mock import MagicMock, patch


def load_server():
    path = pathlib.Path(__file__).resolve().parent.parent / "server.py"
    spec = importlib.util.spec_from_file_location("whisper_stt_server", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_authenticate_sends_the_shared_token(monkeypatch):
    monkeypatch.setenv("ODOO_URL", "http://odoo:8069")
    monkeypatch.setenv("ODOO_DB", "prod")
    monkeypatch.setenv("ODOO_USERNAME", "admin")
    monkeypatch.setenv("ODOO_PASSWORD", "secret")
    monkeypatch.setenv("ODOOCLAW_REPLY_TOKEN", "shared-secret")
    server = load_server()

    fake_session = MagicMock()
    response = MagicMock()
    response.raise_for_status.return_value = None
    response.json.return_value = {"result": {"uid": 2}}
    fake_session.post.return_value = response

    with patch.object(server.requests, "Session", return_value=fake_session):
        stt = server.WhisperSTT()
        assert stt._authenticate() is None

    fake_session.headers.update.assert_any_call({"X-OdooClaw-Token": "shared-secret"})


def test_authenticate_omits_the_token_when_unset(monkeypatch):
    monkeypatch.setenv("ODOO_URL", "http://odoo:8069")
    monkeypatch.setenv("ODOO_DB", "prod")
    monkeypatch.setenv("ODOO_USERNAME", "admin")
    monkeypatch.setenv("ODOO_PASSWORD", "secret")
    monkeypatch.delenv("ODOOCLAW_REPLY_TOKEN", raising=False)
    server = load_server()

    fake_session = MagicMock()
    response = MagicMock()
    response.raise_for_status.return_value = None
    response.json.return_value = {"result": {"uid": 2}}
    fake_session.post.return_value = response

    with patch.object(server.requests, "Session", return_value=fake_session):
        stt = server.WhisperSTT()
        assert stt._authenticate() is None

    calls = [c.args[0] for c in fake_session.headers.update.call_args_list]
    assert {"X-OdooClaw-Token": "shared-secret"} not in calls
