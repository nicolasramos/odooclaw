"""Attachment downloads must keep the message sender's Odoo permissions.

``_download_attachment`` used to clear ``runtime_sender_id`` and read
``ir.attachment`` through the service session, so any chat user could read
attachments linked to records (or owned by other users) that their own Odoo
user could not. The tests pin the delegation contract:

- an accessible attachment is read once, as the sender;
- a blocked attachment is never served by a service-session fallback unless
  it is a loose attachment (``res_model`` false/empty) owned by the sender;
- the sender context is always restored.
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

import server  # noqa: E402


def _row(att_id):
    return {
        "id": att_id,
        "name": "doc.pdf",
        "mimetype": "application/pdf",
        "datas": "JVBERi0xLjQ=",
    }


def _make_skill():
    skill = server.OdooOCRSkill()
    skill.runtime_sender_id = 7
    return skill


def test_download_reads_as_sender_and_does_not_use_the_service_session():
    skill = _make_skill()
    calls = []

    def fake(model, method, args=None, kwargs=None):
        calls.append((skill.runtime_sender_id, kwargs["fields"]))
        return {"result": [_row(42)]}

    skill._odoo_call = fake

    result = skill._download_attachment(42)

    assert not result.get("isError")
    assert result["attachment_id"] == 42
    assert calls == [(7, ["id", "name", "mimetype", "datas"])]
    assert skill.runtime_sender_id == 7


def test_download_denies_attachment_of_a_record_the_sender_cannot_read():
    skill = _make_skill()
    calls = []

    def fake(model, method, args=None, kwargs=None):
        calls.append((skill.runtime_sender_id, kwargs["fields"]))
        if skill.runtime_sender_id == 7:
            return {"result": []}
        return {
            "result": [
                {"id": 99, "res_model": "account.move", "create_uid": [7, "Alice"]}
            ]
        }

    skill._odoo_call = fake

    result = skill._download_attachment(99)

    assert result.get("isError") is True
    assert result["content"] == "Attachment 99 not found"
    assert skill.runtime_sender_id == 7
    assert len(calls) == 2


def test_download_denies_loose_attachment_of_another_user():
    skill = _make_skill()

    def fake(model, method, args=None, kwargs=None):
        if skill.runtime_sender_id == 7:
            return {"isError": True, "content": "Odoo error: access denied"}
        return {
            "result": [
                {"id": 99, "res_model": False, "create_uid": [2, "Admin"]}
            ]
        }

    skill._odoo_call = fake

    result = skill._download_attachment(99)

    assert result.get("isError") is True
    assert skill.runtime_sender_id == 7


def test_download_allows_the_senders_own_loose_attachment():
    skill = _make_skill()
    calls = []

    def fake(model, method, args=None, kwargs=None):
        calls.append((skill.runtime_sender_id, kwargs["fields"]))
        if skill.runtime_sender_id == 7:
            return {"result": []}
        if kwargs["fields"] == ["id", "res_model", "create_uid"]:
            return {
                "result": [
                    {"id": 55, "res_model": False, "create_uid": [7, "Alice"]}
                ]
            }
        return {"result": [_row(55)]}

    skill._odoo_call = fake

    result = skill._download_attachment(55)

    assert not result.get("isError")
    assert result["attachment_id"] == 55
    assert skill.runtime_sender_id == 7
    assert calls == [
        (7, ["id", "name", "mimetype", "datas"]),
        (None, ["id", "res_model", "create_uid"]),
        (None, ["id", "name", "mimetype", "datas"]),
    ]


def test_download_without_a_sender_keeps_the_service_session_read():
    skill = server.OdooOCRSkill()
    calls = []

    def fake(model, method, args=None, kwargs=None):
        calls.append((skill.runtime_sender_id, kwargs["fields"]))
        return {"result": [_row(8)]}

    skill._odoo_call = fake

    result = skill._download_attachment(8)

    assert not result.get("isError")
    assert calls == [(None, ["id", "name", "mimetype", "datas"])]


def test_contact_proposal_forwards_sender_and_company_context(monkeypatch):
    got = {}

    def fake(
        attachment_id,
        dry_run=False,
        sender_id=None,
        company_id=None,
        allowed_company_ids=None,
    ):
        got.update(
            attachment_id=attachment_id,
            dry_run=dry_run,
            sender_id=sender_id,
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
        )
        return {"content": "{}"}

    monkeypatch.setattr(server.ocr, "extract_and_propose_contact", fake)

    response = server.handle_request(
        {
            "jsonrpc": "2.0",
            "id": 1,
            "method": "tools/call",
            "params": {
                "name": "ocr-contact-proposal",
                "arguments": {
                    "attachment_id": 12,
                    "sender_id": 7,
                    "company_id": 3,
                    "allowed_company_ids": [1],
                },
            },
        }
    )

    assert response["result"]["isError"] is False
    assert got == {
        "attachment_id": 12,
        "dry_run": False,
        "sender_id": 7,
        "company_id": 3,
        "allowed_company_ids": [1],
    }


def test_contact_proposal_schema_exposes_sender_context():
    tools = {tool["name"]: tool for tool in server.build_tools()}
    properties = tools["ocr-contact-proposal"]["inputSchema"]["properties"]

    assert "sender_id" in properties
    assert "company_id" in properties
    assert "allowed_company_ids" in properties
