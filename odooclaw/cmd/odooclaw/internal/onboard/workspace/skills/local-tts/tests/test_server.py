import importlib.util
import json
from pathlib import Path

import pytest

SERVER = Path(__file__).resolve().parents[1] / "server.py"


def load_server():
    spec = importlib.util.spec_from_file_location("local_tts_server", SERVER)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.fixture()
def server():
    return load_server()


# --- split_text -------------------------------------------------------------


def test_short_text_is_one_chunk(server):
    assert server.split_text("Su ticket ha quedado registrado.") == [
        "Su ticket ha quedado registrado."
    ]


def test_empty_text_returns_no_chunks(server):
    assert server.split_text("   ") == []


def test_long_text_splits_under_limit_and_keeps_every_word(server):
    text = " ".join(
        [
            "Su factura F2026-0187 por 1.250,50 euros vence el 15 de marzo de 2027.",
            "El pedido numero 4521 salio ayer por la tarde y llegara a su almacen antes del viernes.",
            "Hemos revisado el CIF B38951695 y el correo de contacto no coincide con el del cliente.",
            "Su ticket ha quedado registrado y le responderemos en cuanto lo revise el tecnico.",
            "Para cualquier duda, responda a este mensaje o llame al 922 123 456 en horario de oficina.",
        ]
    )
    chunks = server.split_text(text, limit=120)
    assert len(chunks) > 1
    assert all(len(c) <= 120 for c in chunks)
    assert " ".join(chunks).split() == text.split()


def test_overlong_sentence_is_split_at_commas_and_spaces(server):
    sentence = (
        "Cliente: Acme Corp, Direccion: Calle Falsa 123, Ciudad: Santa Cruz de Tenerife, "
        "Pedido: S00042, Total: 1.500 euros, Estado: pendiente de confirmacion, "
        "Comercial: Juan Perez, Telefono: 922 123 456, Observaciones: entregar por la tarde."
    )
    chunks = server.split_text(sentence, limit=80)
    assert len(chunks) > 1
    assert all(len(c) <= 80 for c in chunks)
    assert " ".join(chunks).split() == sentence.split()


def test_word_without_spaces_is_cut_under_limit(server):
    chunks = server.split_text("x" * 250, limit=100)
    assert all(len(c) <= 100 for c in chunks)
    assert "".join(chunks) == "x" * 250


# --- MCP contract (no model needed) ----------------------------------------


def test_initialize_and_tools_list(server):
    init = server.handle_request({"jsonrpc": "2.0", "id": 1, "method": "initialize"})
    assert init["result"]["serverInfo"]["name"] == "local-tts-mcp"

    listed = server.handle_request({"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
    names = [t["name"] for t in listed["result"]["tools"]]
    assert names == ["tts-synthesize", "tts-list-voices"]
    assert "lucia" in listed["result"]["tools"][0]["description"]


def test_initialized_notification_has_no_response(server):
    assert server.handle_request({"jsonrpc": "2.0", "method": "notifications/initialized"}) is None


def test_synthesize_requires_text(server):
    resp = server.handle_request(
        {
            "jsonrpc": "2.0",
            "id": 3,
            "method": "tools/call",
            "params": {"name": "tts-synthesize", "arguments": {}},
        }
    )
    assert resp["result"]["isError"] is True
    assert "'text' is required" in resp["result"]["content"][0]["text"]


def test_synthesize_uploads_and_reports_ids(server, monkeypatch):
    monkeypatch.setattr(server.tts, "synthesize", lambda text, voice=None, language=None: b"mp3-bytes")
    seen = {}

    def fake_upload(data, filename, model=None, res_id=None):
        seen["model"] = model
        seen["res_id"] = res_id
        return 4321, 876

    monkeypatch.setattr(server.odoo, "upload_voice", fake_upload)

    resp = server.handle_request(
        {
            "jsonrpc": "2.0",
            "id": 4,
            "method": "tools/call",
            "params": {"name": "tts-synthesize", "arguments": {"text": "Hola."}},
        }
    )
    body = json.loads(resp["result"]["content"][0]["text"])
    assert resp["result"]["isError"] is False
    assert body["attachment_id"] == 4321
    assert body["voice_metadata_id"] == 876
    # Upload-only: no thread, no message posted.
    assert seen == {"model": None, "res_id": None}
    assert "message_id" not in body
    # Odoo 18 rejects voice_ids in message_post: the recipe must not carry it.
    assert body["next_message_post"] == {"body": "🎤 Nota de voz", "attachment_ids": [4321]}
    assert body["filename"].startswith("voice_") and body["filename"].endswith(".mp3")


def test_synthesize_with_thread_posts_the_voice_note(server, monkeypatch):
    monkeypatch.setattr(server.tts, "synthesize", lambda text, voice=None, language=None: b"mp3-bytes")
    seen = {}

    def fake_upload(data, filename, model=None, res_id=None):
        seen["upload"] = (model, res_id)
        return 4321, 876

    def fake_post(model, res_id, attachment_id, body=None):
        seen["post"] = (model, res_id, attachment_id, body)
        return 99

    monkeypatch.setattr(server.odoo, "upload_voice", fake_upload)
    monkeypatch.setattr(server.odoo, "post_voice_message", fake_post)

    resp = server.handle_request(
        {
            "jsonrpc": "2.0",
            "id": 7,
            "method": "tools/call",
            "params": {
                "name": "tts-synthesize",
                "arguments": {"text": "Hola.", "model": "discuss.channel", "res_id": 4},
            },
        }
    )
    body = json.loads(resp["result"]["content"][0]["text"])
    assert resp["result"]["isError"] is False
    assert seen["upload"] == ("discuss.channel", 4)
    assert seen["post"] == ("discuss.channel", 4, 4321, None)
    assert body["message_id"] == 99
    assert body["posted_to"] == "discuss.channel,4"
    assert "next_message_post" not in body


def test_synthesize_rejects_a_non_integer_res_id(server, monkeypatch):
    monkeypatch.setattr(server.tts, "synthesize", lambda text, voice=None, language=None: b"mp3-bytes")
    resp = server.handle_request(
        {
            "jsonrpc": "2.0",
            "id": 8,
            "method": "tools/call",
            "params": {
                "name": "tts-synthesize",
                "arguments": {"text": "Hola.", "model": "discuss.channel", "res_id": "cuatro"},
            },
        }
    )
    assert resp["result"]["isError"] is True
    assert "res_id must be an integer" in resp["result"]["content"][0]["text"]


def test_post_voice_message_uses_the_bot_partner_as_author(server, monkeypatch):
    calls = {}

    def fake_call_kw(model, method, args, kwargs=None):
        calls["model"] = model
        calls["method"] = method
        calls["args"] = args
        calls["kwargs"] = kwargs
        return 77

    monkeypatch.setattr(server.odoo, "call_kw", fake_call_kw)
    monkeypatch.setattr(server.odoo, "bot_partner_id", lambda: 7)

    message_id = server.odoo.post_voice_message("discuss.channel", 4, 4321)
    assert message_id == 77
    assert calls["model"] == "discuss.channel"
    assert calls["method"] == "message_post"
    assert calls["args"] == [[4]]
    assert calls["kwargs"]["attachment_ids"] == [4321]
    assert calls["kwargs"]["author_id"] == 7
    assert "voice_ids" not in calls["kwargs"]


def test_bot_partner_id_resolves_xmlid_and_caches(server, monkeypatch):
    calls = []

    def fake_call_kw(model, method, args, kwargs=None):
        calls.append((model, method))
        if model == "ir.model.data":
            return [{"res_id": 6, "model": "res.users"}]
        return [{"partner_id": [7, "OdooClaw"]}]

    monkeypatch.setattr(server.odoo, "call_kw", fake_call_kw)
    server.odoo._bot_partner_id = None
    assert server.odoo.bot_partner_id() == 7
    assert server.odoo.bot_partner_id() == 7
    assert len(calls) == 2  # resolved once, second call cached


def test_synthesize_reports_engine_errors_cleanly(server, monkeypatch):
    def boom(*_args, **_kwargs):
        raise RuntimeError("missing model files")

    monkeypatch.setattr(server.tts, "synthesize", boom)
    resp = server.handle_request(
        {
            "jsonrpc": "2.0",
            "id": 5,
            "method": "tools/call",
            "params": {"name": "tts-synthesize", "arguments": {"text": "Hola."}},
        }
    )
    assert resp["result"]["isError"] is True
    assert "TTS failed" in resp["result"]["content"][0]["text"]


def test_list_voices_reports_default(server):
    resp = server.handle_request(
        {
            "jsonrpc": "2.0",
            "id": 6,
            "method": "tools/call",
            "params": {"name": "tts-list-voices", "arguments": {}},
        }
    )
    body = json.loads(resp["result"]["content"][0]["text"])
    assert body["default"] == server.DEFAULT_VOICE
    assert "lucia" in body["voices"]


def test_unknown_tool_is_an_error(server):
    resp = server.handle_request(
        {
            "jsonrpc": "2.0",
            "id": 7,
            "method": "tools/call",
            "params": {"name": "nope", "arguments": {}},
        }
    )
    assert resp["error"]["code"] == -32601


def test_default_voice_and_language(server):
    assert server.DEFAULT_VOICE == "lucia"
    assert server.DEFAULT_LANGUAGE == "es"
