"""RapidOCR engine compatibility and the positional parser fixes.

Two engines answer to the same skill: ``rapidocr`` >= 3 (PP-OCRv6, returns a
RapidOCROutput with txts/scores/boxes) and the legacy ``rapidocr_onnxruntime``
(PP-OCRv4, returns a list of tuples). Both must land in the parser as
[(box, text, confidence)].

The parser tests pin three readings that a scanned Spanish invoice exposed:
the header written as ``FACTURA:202509117`` (no space, no "nº"), the
day-first date under the ``FECHA`` label, and the total row with leader dots
plus a legal footer that also says "total" with no amount.
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

import pytest  # noqa: E402

import rapidocr_extractor as rx  # noqa: E402


class _V3Output:
    def __init__(self):
        self.txts = ("Hola", "25,00")
        self.scores = (0.99, 0.8)
        self.boxes = [
            [[0, 0], [10, 0], [10, 5], [0, 5]],
            [[0, 10], [10, 10], [10, 15], [0, 15]],
        ]


def _det(text, x, y, w=80, h=20, conf=0.95):
    return ([[x, y], [x + w, y], [x + w, y + h], [x, y + h]], text, conf)


def test_run_engine_normalises_v3_output(monkeypatch):
    monkeypatch.setattr(rx, "_engine_api", "v3")
    dets = rx._run_engine(lambda _path: _V3Output(), "page.png")
    assert [d[1] for d in dets] == ["Hola", "25,00"]
    assert dets[0][2] == pytest.approx(0.99)
    assert dets[0][0] == [[0.0, 0.0], [10.0, 0.0], [10.0, 5.0], [0.0, 5.0]]


def test_run_engine_keeps_legacy_output(monkeypatch):
    monkeypatch.setattr(rx, "_engine_api", "legacy")
    legacy = ([([[0, 0], [1, 0], [1, 1], [0, 1]], "Total", 0.5)], 0.01)
    dets = rx._run_engine(lambda _path: legacy, "page.png")
    assert dets == legacy[0]


def _scanned_invoice_dets():
    return [
        _det("SIEPER", 100, 100),
        _det("FACTURA:202509117", 500, 520),
        _det("FECHA:18/11/2025", 900, 522),
        _det("Base: 22,41 - Tipo: 7,00 - IGIC: 1,57", 500, 1500),
        _det("Total … 23,98", 500, 1600),
        _det("La mercancia viaja por cuenta y riesgo del comprador hasta la total cancelación.", 500, 1800),
    ]


def test_ref_when_header_uses_colon_without_n():
    dets = _scanned_invoice_dets()
    data = rx.parse_invoice(dets, "\n".join(t for _, t, _ in dets))
    assert data["ref"] == "202509117"


def test_spanish_fecha_label_is_day_first():
    dets = [_det("FECHA:11/12/2025", 900, 522)]
    data = rx.parse_invoice(dets, "\n".join(t for _, t, _ in dets))
    assert data["invoice_date"] == "2025-12-11"


def test_english_date_label_stays_month_first():
    dets = [_det("DATE:03/04/2026", 500, 520)]
    data = rx.parse_invoice(dets, "\n".join(t for _, t, _ in dets))
    assert data["invoice_date"] == "2026-03-04"


def test_total_with_leader_dots_ignores_footer_prose():
    dets = _scanned_invoice_dets()
    data = rx.parse_invoice(dets, "\n".join(t for _, t, _ in dets))
    assert data["amount_total"] == pytest.approx(23.98)


def test_fiscal_block_replaces_heuristic_lines_and_amounts():
    data = {
        "partner_name": "Proveedor",
        "ref": "",
        "vat": "B38951695",
        "amount_untaxed": 934.41,
        "amount_total": 23.98,
        "invoice_line_ids": [
            {
                "name": "Fila heuristica",
                "quantity": 1.0,
                "price_unit": 934.41,
                "price_subtotal": 934.41,
                "discount": 0.0,
                "tax_rate": 0.0,
            }
        ],
    }
    rx._apply_fiscal_block(
        data,
        "C.I.F.: B38951695\nBase: 22,41 - Tipo: 7,00 - IGIC: 1,57\nTotal … 23,98\n",
    )
    assert data["amount_untaxed"] == pytest.approx(22.41)
    assert data["amount_tax"] == pytest.approx(1.57)
    assert data["fiscal_found"] is True
    assert data["partner_vat"] == "B38951695"
    assert data["validation_ok"] is True
    assert data["validation_issues"] == []
    assert len(data["invoice_line_ids"]) == 1
    line = data["invoice_line_ids"][0]
    assert line["price_subtotal"] == pytest.approx(22.41)
    assert line["tax_rate"] == pytest.approx(7.0)


def test_missing_fiscal_block_is_declared_for_review():
    data = {
        "partner_name": "Proveedor",
        "ref": "X-1",
        "vat": "B38951695",
        "amount_untaxed": 10.0,
        "amount_total": 10.0,
        "invoice_line_ids": [],
    }
    rx._apply_fiscal_block(data, "Texto sin bloque fiscal\n")
    assert data.get("fiscal_found") is None
    assert data["validation_ok"] is False
    assert any("missing" in i for i in data["validation_issues"])


def test_rapidocr_params_default_to_tiny(monkeypatch):
    rapidocr = pytest.importorskip("rapidocr")
    monkeypatch.delenv("OCR_RAPIDOCR_TIER", raising=False)
    params = rx._rapidocr_params()
    assert params["Det.model_type"] == rapidocr.ModelType.TINY
    assert params["Rec.model_type"] == rapidocr.ModelType.TINY
    assert params["Rec.ocr_version"].value == "PP-OCRv6"
    assert params["Global.use_cls"] is False


def test_rapidocr_params_honour_tier_env(monkeypatch):
    rapidocr = pytest.importorskip("rapidocr")
    monkeypatch.setenv("OCR_RAPIDOCR_TIER", "small")
    assert rx._rapidocr_params()["Rec.model_type"] == rapidocr.ModelType.SMALL
    monkeypatch.setenv("OCR_RAPIDOCR_TIER", "nonsense")
    assert rx._rapidocr_params()["Det.model_type"] == rapidocr.ModelType.TINY
