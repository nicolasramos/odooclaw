"""A PDF with two invoices must not be summed into one bill."""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

import pipeline  # noqa: E402
import rapidocr_extractor as rx  # noqa: E402


def test_two_invoice_numbers_are_detected():
    text = "FACTURA: 202509116\n...\nFACTURA: 202509117\n"
    numbers = pipeline.invoice_numbers_in_text(text)
    assert numbers == ["202509116", "202509117"]
    issue, numbers = pipeline.multi_invoice_issue(text)
    assert issue is not None
    assert "2 invoices" in issue
    assert "202509116" in issue and "202509117" in issue


def test_repeated_same_number_is_one_invoice():
    text = "FACTURA: 202509117\nPág.: 1 de 2\nFACTURA: 202509117\n"
    assert pipeline.invoice_numbers_in_text(text) == ["202509117"]
    assert pipeline.multi_invoice_issue(text)[0] is None


def test_prose_with_factura_word_is_not_a_number():
    text = "Factura simplificada\nFactura de proveedor\n"
    assert pipeline.invoice_numbers_in_text(text) == []


def test_apply_marks_validation_not_ok():
    ok, issues = pipeline._apply_multi_invoice_issue("FACTURA: 1001\nFACTURA: 1002\n", False, [])
    assert ok is False
    assert len(issues) == 1 and "document contains 2 invoices" in issues[0]


def test_apply_leaves_a_valid_invoice_alone():
    ok, issues = pipeline._apply_multi_invoice_issue("FACTURA: 1001\nFACTURA: 1002\n", True, [])
    assert ok is True
    assert issues == []


def test_rapidocr_fiscal_block_flags_multi_invoice():
    data = {
        "partner_name": "Proveedor",
        "ref": "",
        "vat": "B38951695",
        "amount_untaxed": 180.68,
        "amount_total": 23.98,
        "invoice_line_ids": [],
    }
    text = (
        "FACTURA: 202509116\nFECHA: 18/11/2025\n"
        "Base: 158,27 - Tipo: 7,00 - IGIC: 11,08\n"
        "FACTURA: 202509117\nFECHA: 18/11/2025\n"
        "Base: 22,41 - Tipo: 7,00 - IGIC: 1,57\n"
        "Total 23,98\n"
    )
    rx._apply_fiscal_block(data, text)
    assert data["validation_ok"] is False
    assert any("document contains 2 invoices" in i for i in data["validation_issues"])
    assert data["invoice_numbers"] == ["202509116", "202509117"]


def test_multipage_single_invoice_keeps_one_number():
    text = (
        "FACTURA: 202509117\nPág.: 1 de 3\nBase: 22,41 - Tipo: 7,00 - IGIC: 1,57\n"
        "Pág.: 2 de 3\nArticulo 2\n"
        "Pág.: 3 de 3\nTotal 23,98\n"
    )
    assert pipeline.invoice_numbers_in_text(text) == ["202509117"]
    assert pipeline.multi_invoice_issue(text)[0] is None


def test_split_four_invoices_on_four_pages():
    pages = [
        "FACTURA: 202500001\nBase: 10,00 - Tipo: 7,00 - IGIC: 0,70\nTotal 10,70\n",
        "FACTURA: 202500002\nBase: 20,00 - Tipo: 7,00 - IGIC: 1,40\nTotal 21,40\n",
        "FACTURA: 202500003\nBase: 30,00 - Tipo: 7,00 - IGIC: 2,10\nTotal 32,10\n",
        "FACTURA: 202500004\nBase: 40,00 - Tipo: 7,00 - IGIC: 2,80\nTotal 42,80\n",
    ]
    groups = pipeline.split_invoice_pages(pages)
    assert groups == [[0], [1], [2], [3]]


def test_split_one_invoice_on_four_pages():
    pages = [
        "FACTURA: 202509117\nPág.: 1 de 4\nArticulo 1\n",
        "Pág.: 2 de 4\nArticulo 2\n",
        "Pág.: 3 de 4\nArticulo 3\n",
        "Pág.: 4 de 4\nBase: 22,41 - Tipo: 7,00 - IGIC: 1,57\nTotal 23,98\n",
    ]
    assert pipeline.split_invoice_pages(pages) == [[0, 1, 2, 3]]


def test_split_repeated_header_on_every_page_is_one_invoice():
    pages = [
        "FACTURA: 202509117\nPág.: 1 de 2\n",
        "FACTURA: 202509117\nPág.: 2 de 2\nTotal 23,98\n",
    ]
    assert pipeline.split_invoice_pages(pages) == [[0, 1]]


def test_split_two_invoices_with_continuation_page():
    pages = [
        "FACTURA: 202509116\nPág.: 1 de 1\nBase: 158,27 - Tipo: 7,00 - IGIC: 11,08\nTotal 169,35\n",
        "FACTURA: 202509117\nPág.: 1 de 2\n",
        "Pág.: 2 de 2\nBase: 22,41 - Tipo: 7,00 - IGIC: 1,57\nTotal 23,98\n",
    ]
    assert pipeline.split_invoice_pages(pages) == [[0], [1, 2]]


def test_pipeline_from_text_splits_two_invoices_with_page_breaks(monkeypatch):
    monkeypatch.setattr(
        pipeline, "layer3_header", lambda cfg, text: pipeline.layer3_header_rules(text)
    )
    monkeypatch.setattr(
        pipeline, "classify_document_type",
        lambda text, fiscal=None, cfg=None: pipeline.DocumentClassification(
            "invoice", 1.0, "rules", "test"
        ),
    )
    page_a = "FACTURA: 202500001\nCIF: B12345674\nBase: 100,00 - Tipo: 21,00 - IVA: 21,00\nTotal 121,00\n"
    page_b = "FACTURA: 202500002\nCIF: B12345674\nBase: 200,00 - Tipo: 21,00 - IVA: 42,00\nTotal 242,00\n"
    out = pipeline.run_pipeline_from_text(page_a + "\f" + page_b)
    assert out["_invoice_count"] == 2
    refs = [one.get("invoice_number") for one in out["_invoices"]]
    assert refs == ["202500001", "202500002"]
    assert [one.get("amount_total") for one in out["_invoices"]] == [121.0, 242.0]
