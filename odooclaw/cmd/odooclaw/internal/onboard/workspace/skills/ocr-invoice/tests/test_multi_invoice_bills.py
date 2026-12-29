"""One attachment with independent invoices books one bill per invoice."""

import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from server import OdooOCRSkill  # noqa: E402

INVOICE = {
    "partner_name": "Papelería Ejemplo SL",
    "partner_vat": "B12345674",
    "invoice_date": "2026-11-01",
    "ref": "FAC-2026-001",
    "currency": "EUR",
    "amount_total": 121.0,
    "amount_untaxed": 100.0,
    "amount_tax": 21.0,
    "validation_ok": True,
    "validation_issues": [],
    "invoice_line_ids": [
        {"name": "Papel A4", "quantity": 10, "price_unit": 10.0, "tax_percentage": 21}
    ],
}


def _skill_with_two_invoices(invoices):
    skill = OdooOCRSkill()
    skill.runtime_sender_id = 7
    skill.runtime_rpc_context = {"company_id": 3}
    skill._download_attachment = lambda attachment_id: {
        "attachment_id": attachment_id,
        "name": "invoice.pdf",
        "mimetype": "application/pdf",
        "data": b"%PDF-1.4 fake",
    }
    skill.extract_invoice = lambda *a, **k: {
        "content": json.dumps(
            {"success": True, "invoice_data": invoices[0], "invoices": invoices}
        )
    }
    calls = []

    def fake(model, method, args=None, kwargs=None):
        calls.append((model, method))
        if model == "odooclaw.document.intake" and method == "search_read":
            return {"result": [{"id": 5, "state": "new"}]}
        if model == "res.partner" and method == "search_read":
            return {"result": [{"id": 77}]}
        if model == "account.account" and method == "search_read":
            return {"result": [{"id": 300}]}
        if model == "account.tax" and method == "search_read":
            return {"result": [{"id": 40}]}
        if model == "res.currency" and method == "search_read":
            return {"result": [{"id": 1}]}
        if model == "account.move" and method == "create":
            return {"result": 900}
        if model == "ir.attachment" and method == "create":
            return {"result": 901}
        return {"result": True}

    skill._odoo_call = fake
    return skill, calls


def test_two_independent_invoices_create_two_bills():
    first = dict(INVOICE, ref="A-2026-001")
    second = dict(INVOICE, ref="A-2026-002")
    skill, calls = _skill_with_two_invoices([first, second])

    result = skill.extract_and_create_vendor_bill(1)
    payload = json.loads(result["content"])

    assert payload["success"] is True
    assert len(payload["move_ids"]) == 2
    assert len(payload["invoices"]) == 2
    assert sum(1 for model, method in calls if (model, method) == ("account.move", "create")) == 2


def test_one_bad_invoice_does_not_block_the_other():
    good = dict(INVOICE, ref="A-2026-001")
    bad = dict(INVOICE, ref="A-2026-002", validation_ok=False, validation_issues=["amount_total missing"])
    skill, calls = _skill_with_two_invoices([bad, good])

    result = skill.extract_and_create_vendor_bill(1)
    payload = json.loads(result["content"])

    assert payload["success"] is True
    assert len(payload["move_ids"]) == 1
    statuses = [row["ok"] for row in payload["invoices"]]
    assert statuses == [False, True]
    assert payload["invoices"][0]["error"]
