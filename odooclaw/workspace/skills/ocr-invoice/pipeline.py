"""
OdooClaw Invoice Pipeline — 4-layer, MODEL-AGNOSTIC document extraction.

Architecture:
  Layer 1: VISION (any OpenAI-compatible VLM/OCR endpoint)
           -> structured text
  Layer 2: FISCAL BLOCK (deterministic semantic patterns, NO model)
           -> tax bases per rate + totals
  Layer 3: HEADER (any OpenAI-compatible LLM endpoint)
           -> partner, date, ref (interpretation, not layout)
  Layer 4: VALIDATION + Odoo rules
           -> arithmetic sanity checks, partner find_or_create

Every model is swappable via OCRConfig: users can plug their own
vision model and their own LLM (local or cloud). Defaults point to
the OdooClaw stack (odooclaw-vision + LFM2.5-1.2B).
"""

import base64
import json
import re
import urllib.request
from dataclasses import dataclass, field


# --------------------------------------------------------------------------
# Configuration — THE agnostic part. Any OpenAI-compatible endpoint works.
# --------------------------------------------------------------------------
@dataclass
class OCRConfig:
    # Layer 1: vision / OCR endpoint (VLM, OpenAI-compatible chat/completions)
    # Default: odooclaw-vision (GLM-OCR) — 15/31 in real battery vs 7/31 Paddle.
    # Swap to any VLM: PaddleOCR-VL, Qwen-VL, GPT-4o, etc.
    vision_base_url: str = "http://127.0.0.1:8093/v1"      # odooclaw-vision (GLM-OCR)
    vision_model: str = "odooclaw-vision"
    vision_api_key: str = ""

    # Layer 3: LLM endpoint for header interpretation
    llm_base_url: str = "http://127.0.0.1:8000/v1"         # oMLX Mac Studio
    llm_model: str = "LFM2.5-1.2B-Instruct-MLX-4bit"          # base, no fine-tune
    llm_api_key: str = ""

    # OCR quality
    dpi: int = 96
    max_pages: int = 10
    ocr_timeout: int = 1500
    llm_timeout: int = 240

    # Reasoning models (LFM3 and friends) spend the whole budget in
    # reasoning_content and return content=null, which breaks every caller.
    # The flag is understood by the chat template; servers that ignore it are
    # unaffected.
    disable_thinking: bool = True


def _chat(base_url, model, api_key, messages, max_tokens, timeout, disable_thinking=True):
    """Generic OpenAI-compatible chat call (used by layers 1 and 3)."""
    payload = {
        "model": model,
        "messages": messages,
        "temperature": 0,
        "max_tokens": max_tokens,
    }
    if disable_thinking:
        payload["chat_template_kwargs"] = {"enable_thinking": False}
    headers = {"Content-Type": "application/json"}
    if api_key:
        headers["Authorization"] = f"Bearer {api_key}"
    req = urllib.request.Request(
        base_url.rstrip("/") + "/chat/completions",
        data=json.dumps(payload).encode(),
        headers=headers,
    )
    r = urllib.request.urlopen(req, timeout=timeout)
    message = json.loads(r.read())["choices"][0]["message"]
    # Never return None: a reasoning model that ignored the flag still leaves
    # its trace in reasoning_content, which is better than an AttributeError.
    return message.get("content") or message.get("reasoning_content") or ""


# --------------------------------------------------------------------------
# Layer 1 — Vision. MODEL-AGNOSTIC: any VLM that reads images.
# --------------------------------------------------------------------------
def pdf_to_images(pdf_path, dpi=96, max_pages=10):
    import fitz  # PyMuPDF
    doc = fitz.open(pdf_path)
    mat = fitz.Matrix(dpi / 72, dpi / 72)
    pages = []
    for i, page in enumerate(doc):
        if i >= max_pages:
            break
        pages.append(page.get_pixmap(matrix=mat).tobytes("png"))
    doc.close()
    return pages


VISION_PROMPT = (
    "Extract all structured fields from this invoice document. "
    "Output every field as a labeled line in the exact format 'Field: value', one per line. "
    "Include the supplier name, tax id (CIF/NIF), invoice number, date, and EVERY line item "
    "with quantity, unit price, discount, tax rate and amount. "
    "Include the tax summary lines exactly like 'Base: X - Tipo: Y - IGIC/IVA: Z' and "
    "'Subtotal: X', 'Total: X'. Preserve Spanish decimal separators as printed."
)


def layer1_vision(cfg: OCRConfig, image_bytes) -> str:
    """Image -> structured text. Swap cfg.vision_* to use any VLM."""
    b64 = base64.b64encode(image_bytes).decode()
    messages = [{"role": "user", "content": [
        {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{b64}"}},
        {"type": "text", "text": VISION_PROMPT},
    ]}]
    return _chat(cfg.vision_base_url, cfg.vision_model, cfg.vision_api_key,
                 messages, max_tokens=2048, timeout=cfg.ocr_timeout,
                 disable_thinking=cfg.disable_thinking)


# --------------------------------------------------------------------------
# Layer 2 — Fiscal block. DETERMINISTIC, MODEL-FREE, LAYOUT-INDEPENDENT.
# Works on any structured text from any vision model. No hardcoded tax
# positions: it recognizes rates (numbers followed by %) and tax summaries
# (Base/IGIC/IVA/IRPF keywords) wherever they appear.
# --------------------------------------------------------------------------
def _norm_number(s):
    """Spanish/European number normalization: '1.013,45' -> 1013.45."""
    s = s.strip().replace(" ", "").replace("\u00a0", "")
    if not s or not re.search(r"\d", s):
        return None
    s = s.replace("€", "").replace("EUR", "").replace("$", "").replace("£", "").replace("USD", "").replace("GBP", "").strip()
    if "," in s and "." in s:
        if s.rfind(",") > s.rfind("."):   # 1.013,45 -> thousands dot, decimal comma
            s = s.replace(".", "").replace(",", ".")
        else:                              # 1,013.45 -> US format
            s = s.replace(",", "")
    elif "," in s:                          # 22,52 -> 22.52
        s = s.replace(",", ".")
    try:
        return round(float(s), 4)
    except ValueError:
        return None


def _detect_reverse_charge(text):
    """Detect reverse charge / subject-passive / exempt invoices (no tax due)."""
    patterns = [
        r"reverse\s*charge",
        r"inversi[oó]n\s+del\s+sujeto\s+pasivo",
        r"inversi[oó]n\s+sujeto\s+pasivo",
        r"sujeto\s+pasivo",
        r"impuesto\s+devengado\s+por\s+el\s+adquiriente",
        r"intracomunitari[oa].*exent",
        r"exent[oa]?\s+de\s+(?:iva|igic)",
        r"(?:iva|igic)\s+exent[oa]?",
        r"sin\s+(?:iva|igic)",
        r"operaci[oó]n\s+exent[oa]?",
    ]
    for p in patterns:
        if re.search(p, text, re.IGNORECASE):
            return True
    return False


# --------------------------------------------------------------------------
# Layer 0 — Deterministic fiscal-id validator (NIF / CIF / NIE).
#
# Model-independent: a fiscal id is valid only when its control digit/letter
# matches. A vision/LLM model therefore cannot manufacture a valid NIF out of
# a malformed one — the control digit is the gate, not the model's confidence.
# --------------------------------------------------------------------------
_NIF_LETTER_TABLE = "TRWAGMYFPDXBNJZSQVHLCKE"  # 23 letters, index = number % 23
_CIF_CONTROL_LETTERS = "JKLXYZ"                # reserved letters, only for letter controls


def _cif_control_digit(data7):
    """Expected control char for a 7-digit CIF data block.

    Odd positions (1st, 3rd, 5th, 7th) are multiplied by 2 and their digits
    summed; even positions are added as-is; control = (10 - sum % 10) % 10.
    """
    total = 0
    for i, ch in enumerate(data7):
        digit = ord(ch) - 48
        if i % 2 == 0:  # 1st, 3rd, 5th, 7th (1-indexed) -> x2
            digit *= 2
            digit = (digit // 10) + (digit % 10)
        total += digit
    control = (10 - (total % 10)) % 10
    return str(control) if control < 10 else _CIF_CONTROL_LETTERS[control - 10]


def validate_nif(nif):
    """Return True only when a Spanish fiscal id's control matches.

    Malformed ids (wrong length, non-alphanumeric, unknown shape) return False,
    so an invalid NIF always fails closed to review regardless of model output.
    """
    if not nif:
        return False
    s = re.sub(r"\s+", "", nif).upper()
    # NIF (person): 8 digits + control letter.
    m = re.fullmatch(r"(\d{8})([A-Z])", s)
    if m:
        return m.group(2) == _NIF_LETTER_TABLE[int(m.group(1)) % 23]
    # NIE / passport: letter + 7 digits + control letter.
    m = re.fullmatch(r"([XYZ])(\d{7})([A-Z])", s)
    if m:
        prefix = {"X": 0, "Y": 1, "Z": 2}[m.group(1)]
        number = prefix * 10_000_000 + int(m.group(2))
        return m.group(3) == _NIF_LETTER_TABLE[number % 23]
    # CIF (company): leading letter + 7 data digits + control digit/letter.
    m = re.fullmatch(r"([ABCDEFHJNPQRSUVW])(\d{7})([\dA-Z])", s)
    if m:
        return m.group(3) == _cif_control_digit(m.group(2))
    return False


def _parse_fiscal(text):
    """Extract (base, rate) pairs from tax summary lines.

    Recognized shapes (semantic, not positional):
      'Base: 100.00 - Tipo: 7% - IGIC: 7.00'
      'Base imponible 100.00 al 21%'
      'Base al 7%: 100.00'
      'Base: 100.00  Tipo: 21%  Cuota: 21.00'
      '7% : 100.00'
      'IVA 21% 441.00' / 'USt. 19% 247.10' / 'Tax: 20% 990.00'  (quota after rate)
    """
    pairs = []  # (rate_percent, base_amount)
    num = r"\d[\d.,\s]*\d|\d"

    # Shape 5 runs FIRST: quota-after-rate summary lines — 'IVA 21% 441.00',
    # 'USt. 19% 247.10', 'Tax: 20% 990.00', 'TVA 20% 488.00'. The number AFTER
    # the % is the QUOTA; derive base = quota * 100 / rate. The matched spans
    # are masked so Shape 3/4 cannot double-count the same summary line.
    quota_spans = []
    for m in re.finditer(
        rf"(?:iva|igic|tva|ust|vat|tax|steuer|impuesto|cuota|mehrwertsteuer|m\s?w\s?st)[\s:.]*"
        rf"(\d+(?:[.,]\d+)?)\s*%\s*[:=]?\s*({num})\b",
        text, re.IGNORECASE,
    ):
        rate = _norm_number(m.group(1))
        quota = _norm_number(m.group(2))
        if quota is not None and rate is not None and 0 < rate <= 100 and quota > 0:
            base = round(quota * 100.0 / rate, 2)
            if base > 0:
                pairs.append((rate, base))
                quota_spans.append(m.span())

    masked = text
    if quota_spans:
        masked = list(text)
        for s, e in quota_spans:
            for i in range(s, e):
                masked[i] = " "
        masked = "".join(masked)

    # Shape 1: Base/Subtotal ... (Tipo|al) ... N%  — PaddleOCR output omits '%' after rate
    for m in re.finditer(
        rf"(?:base|subtotal)\s*(?:imponible)?\s*[:=]?\s*({num})\s*"
        rf"(?:-|,|;)?\s*(?:tipo|al|a)\s*[:=]?\s*(\d+(?:[.,]\d+)?)\s*%?",
        masked, re.IGNORECASE,
    ):
        base = _norm_number(m.group(1))
        rate = _norm_number(m.group(2))
        if base is not None and rate is not None and base > 0 and 0 < rate <= 100:
            pairs.append((rate, base))

    # Shape 2: Base al N% : amount  /  Base al N% = amount
    for m in re.finditer(
        rf"(?:base|subtotal)\s+(?:imponible\s+)?al\s+(\d+(?:[.,]\d+)?)\s*%\s*[:=]?\s*({num})",
        masked, re.IGNORECASE,
    ):
        rate = _norm_number(m.group(1))
        base = _norm_number(m.group(2))
        if base is not None and rate is not None and base > 0:
            pairs.append((rate, base))

    # Shape 3: rate% alone next to an amount (table cells) — masked text so
    # quota-after-rate lines (Shape 5) are not double-counted.
    for m in re.finditer(
        r"(?:^|\s)(\d+(?:[.,]\d+)?)\s*%\s*(?:de\s+)?([\d.,]{2,})\b",
        masked,
    ):
        rate = _norm_number(m.group(1))
        base = _norm_number(m.group(2))
        if base is not None and rate is not None and base > 0:
            pairs.append((rate, base))

    # Shape 4: per-rate cuota lines: '7% ... 100,00 7,00' or 'Base 100,00  Cuota 7,00'
    for m in re.finditer(
        rf"(?:^|\s)(\d+(?:[.,]\d+)?)\s*%\s*[:\s-]+\s*({num})\s*[:\s-]+\s*({num})",
        masked,
    ):
        rate = _norm_number(m.group(1))
        base = _norm_number(m.group(2))
        quota = _norm_number(m.group(3))
        if base is not None and rate is not None and base > 0 and quota is not None:
            pairs.append((rate, base))

    # Deduplicate (rate, base) keeping order
    seen = set()
    out = []
    for p in pairs:
        k = (round(p[0], 2), round(p[1], 2))
        if k not in seen:
            seen.add(k)
            out.append(p)
    return out


def _parse_subtotal(text):
    """Find the SUBTOTAL (before tax) of the invoice."""
    num = r"[$\u20ac\u00a3]?\s*\d[\d.,\s]*\d|[$\u20ac\u00a3]?\s*\d"
    pattern = (
        r"(?:subtotal|untaxed\s+amount|base\s+imponible|importe\s+neto|neto)"
        r"\s*[:=]?\s*(" + num + r")\s*(?:€|eur|usd)?"
    )
    for m in re.finditer(pattern, text, re.IGNORECASE):
        v = _norm_number(m.group(1))
        if v is not None and 0 < v < 1_000_000:
            return v
    return None


def _parse_invoice_number(text):
    """Invoice number by shape, not by layout: INV/2026/00001, F-2026-001, etc."""
    patterns = [
        r"\b([A-Z]{2,6}[/-]\d{2,4}[/-]\d{1,6})\b",
        r"(?:factura|invoice|fra)\s*(?:n[o°º.]*|number|#)?\s*[:#]?\s*([A-Z0-9][A-Z0-9/\-]{3,20})",
    ]
    for pat in patterns:
        m = re.search(pat, text, re.IGNORECASE)
        if m:
            return m.group(1).strip(" :#")
    return None


def invoice_numbers_in_text(text):
    """Distinct invoice numbers stated as headers in the document.

    Only line-anchored labels with a separator count ("FACTURA: 202509117",
    "FACTURA N.: 202504876", "INVOICE # 88"): a bare 'FACTURA' column heading
    followed by the vendor's postcode on the next line, or a per-row
    'FACTURA N.:' inside a summary, must not look like another invoice.
    """
    pattern = re.compile(
        r"(?im)^\s*(?:factura|invoice|fra)\s*(?:n[°ºo.]*\s*)?[:#]\s*"
        r"([A-Z0-9][A-Z0-9/\-]{3,20})\s*$"
    )
    found = []
    for m in pattern.finditer(text or ""):
        number = m.group(1).strip(" :#")
        if not any(ch.isdigit() for ch in number):
            continue
        if number.upper() not in [f.upper() for f in found]:
            found.append(number)
    return found


def multi_invoice_issue(text):
    """Return (issue, numbers) when the document holds more than one invoice."""
    numbers = invoice_numbers_in_text(text)
    if len(numbers) > 1:
        return (
            "document contains "
            f"{len(numbers)} invoices ({', '.join(numbers)}): split it before booking",
            numbers,
        )
    return None, numbers


def _apply_multi_invoice_issue(text, ok, issues):
    """Explain a failed validation: the numbers came from several invoices.

    It never turns a valid invoice into a review case. The arithmetic check
    is what catches a document holding two invoices (their bases get summed
    against one total); this only names the cause so the intake can say why.
    """
    if ok:
        return ok, issues
    issue, _numbers = multi_invoice_issue(text)
    if issue and issue not in issues:
        issues.append(issue)
    return ok, issues


def split_invoice_pages(pages):
    """Group consecutive pages that belong to the same invoice.

    A page that states its own invoice number opens a new invoice unless the
    number is the one already open (a header repeated on page 2 of 3). Pages
    without a number of their own (continuations, the totals sheet) stay with
    the invoice they follow. So one invoice on four pages is ONE group and four
    invoices on four pages are FOUR groups: page count never decides.
    """
    groups = []
    current = []
    open_numbers = set()
    for index, page in enumerate(pages or []):
        numbers = {n.upper() for n in invoice_numbers_in_text(page)}
        if current and open_numbers and (numbers - open_numbers):
            groups.append(current)
            current = []
            open_numbers = set()
        current.append(index)
        open_numbers |= numbers
    if current:
        groups.append(current)
    return groups or [[]]


_MONEY_TOKEN = re.compile(
    r"^-?\d{1,3}(?:\.\d{3})*(?:,\d{1,2})?$"  # 1.234,56 / 200,00 / 7
    r"|^-?\d+(?:[.,]\d{1,2})?$"  # 200.00 / 200
)


def _parse_item_lines(text, max_rows=50):
    """Read the item table: quantity, description, unit price, amount.

    Works on the ``pdftotext -layout`` row shape (``2  Servicio  100,00  200,00``)
    and on the same row after a vision model has flattened it. Purely
    deterministic: a row counts only when ``quantity * unit == amount``, and the
    caller only accepts the block when the rows add up to the untaxed base the
    fiscal layer read. That double check is what stops a stray numeric line from
    becoming an invoice line.
    """
    rows = []
    for raw in (text or "").splitlines():
        line = raw.strip()
        if len(line) < 6:
            continue
        tokens = line.split()
        if len(tokens) < 3:
            continue

        # A row carries (quantity, unit price, amount) in that order somewhere
        # between the description and the line end: "2 100,00 200,00" or
        # "Servicio de prueba 2 100,00 200,00". Find the leftmost triple whose
        # multiplication holds; the tokens before it are the description.
        found = None
        for index in range(len(tokens) - 2):
            quantity = _norm_number(tokens[index])
            if quantity is None or not 0 < quantity <= 10_000:
                continue
            if not _MONEY_TOKEN.match(tokens[index + 1]):
                continue
            if not _MONEY_TOKEN.match(tokens[index + 2]):
                continue
            unit_price = _norm_number(tokens[index + 1])
            amount = _norm_number(tokens[index + 2])
            if not unit_price or unit_price <= 0 or amount is None or amount <= 0:
                continue
            if abs(round(quantity * unit_price, 2) - round(amount, 2)) > 0.02:
                continue
            found = (index, tokens[index], quantity, unit_price, amount)
            break
        if found is None:
            continue

        index, qty_token, quantity, unit_price, amount = found
        name = " ".join(tokens[:index]).strip(" -:x\t*")
        if not name:
            # No description column: leave the rest of the line out of the name.
            name = " ".join(tokens[index + 3 :]).strip(" -:x\t*") or "Item"
        rows.append(
            {
                "name": name,
                "quantity": _norm_number(qty_token),
                "price_unit": unit_price,
                "price_subtotal": round(amount, 2),
                "tax_percentage": None,
            }
        )
        if len(rows) >= max_rows:
            break
    return rows


def _parse_rate_cuota(text):
    """Capture per-rate quota lines like 'I.G.I.C. General (7%): 7,00' -> (rate, cuota)."""
    for m in re.finditer(
        r"(?:i\.?g\.?i\.?c\.?|i\.?v\.?a\.?|igic|iva)\s*[^:(]*\(\s*(\d+(?:[.,]\d+)?)\s*%\)\s*[:=]?\s*"
        r"(\d[\d.,\s]*\d)\b", text, re.IGNORECASE,
    ):
        rate = _norm_number(m.group(1))
        cuota = _norm_number(m.group(2))
        if rate is not None and cuota is not None and 0 < rate <= 100:
            yield rate, cuota


def _parse_total(text):
    """Find the final TOTAL of the invoice (semantic keyword search).
    Uses negative lookbehind to NOT match 'Subtotal'."""
    num = r"[$\u20ac\u00a3]?\s*\d[\d.,\s]*\d|[$\u20ac\u00a3]?\s*\d"
    patterns = [
        rf"(?<!sub)total\s*(?:a\s+pagar|factura|neto)?\s*[\s.:…\-=]*({num})\s*(?:€|eur|usd)?",
        rf"importe\s+total\s*[:=]?\s*({num})",
        rf"amount\s*(?:due|total)?\s*[:=]?\s*({num})\s*(?:€|eur|usd)?",
    ]
    # Patterns are ordered by confidence: stop at the first one that matches.
    # Scanning every pattern and keeping the last match let a loose "amount"
    # label ("Untaxed Amount 100.00") overwrite the real "Total 115.00".
    for pat in patterns:
        best = None
        for m in re.finditer(pat, text, re.IGNORECASE):
            v = _norm_number(m.group(1))
            if v is not None and 0 < v < 1_000_000:
                best = v  # keep last within the pattern: the total closes the block
        if best is not None:
            return best
    return None


def _parse_tax_total(text):
    """Find the total tax amount (sum of cuotas)."""
    num = r"\d[\d.,\s]*\d|\d"
    # Handles 'IGIC: 7,00', 'I.G.I.C. General (7%): 7,00', 'IVA: 21,00', 'Cuota: 4,93',
    # and quota-after-rate: 'IVA 21% 441.00', 'USt. 19% 247.10', 'Tax: 20% 990.00'.
    # Quota-after-rate wins: the number following '%' is the tax amount, not the rate.
    for m in re.finditer(
        rf"(?:i\.?g\.?i\.?c\.?|i\.?v\.?a\.?|igic|iva|tva|ust|vat|tax|steuer|impuesto|cuota|mehrwertsteuer|m\s?w\s?st)"
        rf"[\s:.]*(\d+(?:[.,]\d+)?)\s*%\s*[:=]?\s*({num})\b",
        text, re.IGNORECASE,
    ):
        v = _norm_number(m.group(2))
        if v is not None and 0 < v < 1_000_000:
            return v
    for m in re.finditer(
        rf"(?:i\.?g\.?i\.?c\.?|i\.?v\.?a\.?|igic|iva|impuesto|cuota|tax)"
        rf"\s*(?:general|total|soportado|repercutido)?\s*(?:\(\d+(?:[.,]\d+)?%\))?\s*[:=]?\s*"
        rf"({num})\b", text, re.IGNORECASE,
    ):
        v = _norm_number(m.group(1))
        if v is not None and 0 < v < 1_000_000:
            return v
    return None


def layer2_fiscal(text):
    """Text -> tax lines + totals. Pure logic, no model, no layout."""
    pairs = _parse_fiscal(text)
    total = _parse_total(text)
    tax = _parse_tax_total(text)
    subtotal = _parse_subtotal(text)
    rate_cuotas = list(_parse_rate_cuota(text))
    reverse_charge = _detect_reverse_charge(text)

    # Reverse charge / exempt: tax due is ZERO (valid), not missing
    if reverse_charge and tax is None:
        tax = 0.0
    # No-tax invoice: subtotal == total and no tax lines found -> tax is zero, not missing
    if tax is None and total is not None and subtotal is not None and abs(total - subtotal) < 0.01:
        tax = 0.0

    lines = []
    if pairs:
        for rate, base in pairs:
            lines.append({
                "name": f"Base al {rate:g}%",
                "quantity": 1,
                "price_unit": base,
                "price_subtotal": base,
                "tax_percentage": rate,
            })
    elif subtotal and rate_cuotas and total:
        # Style: 'Subtotal: X / I.G.I.C. General (Y%): Z / Total: W'
        # One line per rate quota, base = subtotal (validated by arithmetic)
        if abs(subtotal + sum(c for _, c in rate_cuotas) - total) < 1.0:
            for rate, _cuota in rate_cuotas:
                lines.append({
                    "name": f"Base al {rate:g}%",
                    "quantity": 1,
                    "price_unit": round(subtotal, 2),
                    "price_subtotal": round(subtotal, 2),
                    "tax_percentage": rate,
                })
            pairs = [(r, subtotal) for r, _ in rate_cuotas]
    if not lines:
        # No fiscal summary found: single line with the subtotal/total as fallback
        fallback = total or subtotal
        if fallback:
            lines.append({
                "name": "Base",
                "quantity": 1,
                "price_unit": fallback,
                "price_subtotal": fallback,
                "tax_percentage": 0,
            })

    # Prefer the printed item rows over the per-rate base when they reproduce
    # the untaxed base: a bill with "2 x 100" is the document's own shape, and
    # the arithmetic check above is what makes that safe. Only with a single
    # tax rate, since assigning a rate per item would be a guess.
    item_lines = _parse_item_lines(text)
    if (
        item_lines
        and subtotal is not None
        and len(pairs) == 1
        and abs(sum(row["price_subtotal"] for row in item_lines) - subtotal) <= 0.02
    ):
        for row in item_lines:
            row["tax_percentage"] = pairs[0][0]
        lines = item_lines

    return {
        "fiscal_lines": lines,
        "amount_total": total,
        "amount_subtotal": _parse_subtotal(text),
        "amount_tax": tax,
        "invoice_number": _parse_invoice_number(text),
        "fiscal_found": bool(pairs),
        "is_reverse_charge": reverse_charge,
    }


# --------------------------------------------------------------------------
# Layer 3 — Header: deterministic rules first, the model only fills gaps.
# --------------------------------------------------------------------------
HEADER_PROMPT = """You are an accounting assistant. From the OCR text of a supplier invoice,
extract ONLY these header fields as JSON (no explanations):
{"partner_name": string, "vat": string, "customer_vat": string, "ref": string,
 "invoice_date": "YYYY-MM-DD", "currency": string}
Rules: partner_name is the SUPPLIER name (not the recipient). vat is the SUPPLIER tax id
(CIF/NIF). invoice_date: convert to ISO (Spanish dates are DD/MM/YYYY). If a field is not
present use an empty string. Output ONLY the JSON."""

# A fiscal id is written with a label far more often than bare.
_VAT_LABEL = re.compile(
    r"(?:\bCIF\b|\bNIF\b|\bVAT\b|\bC\.?I\.?F\.?|\bN\.?I\.?F\.?)\.?\s*[:#]?\s*"
    r"([A-Za-z]{1,2}\d{5,8}[A-Za-z0-9]?)\b",
    re.IGNORECASE,
)
_VAT_BARE = re.compile(r"\b([ABCDEFGHJNPQRSUVW]\d{7}[0-9A-J])\b")
_DATE_LABEL = re.compile(
    r"(?:fecha\s*(?:de\s*emisi[oó]n)?|date|f\.?\s*fecha)\s*[:.\-]?\s*"
    r"(\d{4}-\d{2}-\d{2}|\d{1,2}[/.\-]\d{1,2}[/.\-]\d{2,4})",
    re.IGNORECASE,
)
_DATE_ANY = re.compile(r"\b(\d{1,2}[/.\-]\d{1,2}[/.\-]\d{2,4})\b")
# Lines that are labels, addresses or column headers, never the supplier name.
_NOT_A_NAME = re.compile(
    r"\b(?:factura|invoice|fra\.?|cif|nif|vat|fecha|date|tel[eé]fono|tel|fax|iban|"
    r"descripci[oó]n|concepto|cantidad|precio|importe|base|total|iva|igic|"
    r"www|http|calle|avda|avenida|pol[ií]gono|n[uú]mero)\b|@|^\d",
    re.IGNORECASE,
)


def _iso_date(token):
    """``03/11/2026`` / ``03-11-26`` / ``2026-11-03`` -> ``2026-11-03``."""
    token = (token or "").strip()
    if re.fullmatch(r"\d{4}-\d{2}-\d{2}", token):
        return token
    parts = re.split(r"[/.\-]", token)
    if len(parts) != 3:
        return ""
    day, month, year = parts
    if len(year) == 2:
        year = ("20" if int(year) < 70 else "19") + year
    try:
        return f"{int(year):04d}-{int(month):02d}-{int(day):02d}"
    except ValueError:
        return ""


def _parse_partner_name(text):
    """Supplier name: the first line that reads as a name, not as a label.

    The letterhead is the first block of a supplier invoice, so the rule is
    readable and cheap. It matters that it is deterministic: a small model that
    runs past its JSON budget used to leave this empty, and an empty supplier
    created a partner called "Proveedor OCR" on every bill.
    """
    for raw in (text or "").splitlines():
        line = raw.strip()
        if not 3 <= len(line) <= 80:
            continue
        if ":" in line or "@" in line:
            continue
        if _NOT_A_NAME.search(line):
            continue
        if len([char for char in line if char.isalpha()]) < 3:
            continue
        return line
    return ""


def layer3_header_rules(text):
    """Text -> header fields the document states plainly. No model involved."""
    text = text or ""
    header = {
        "partner_name": _parse_partner_name(text),
        "vat": "",
        "customer_vat": "",
        "ref": _parse_invoice_number(text) or "",
        "invoice_date": "",
        "currency": "",
    }

    match = _VAT_LABEL.search(text) or _VAT_BARE.search(text)
    if match:
        header["vat"] = re.sub(r"\s+", "", match.group(1)).upper()

    match = _DATE_LABEL.search(text)
    if match:
        header["invoice_date"] = _iso_date(match.group(1))
    if not header["invoice_date"]:
        match = _DATE_ANY.search(text)
        if match:
            header["invoice_date"] = _iso_date(match.group(1))

    if re.search(r"€|\bEUR\b", text, re.IGNORECASE):
        header["currency"] = "EUR"
    elif header["vat"] and re.search(
        r"\bIVA\b|\bIGIC\b|base\s+imponible", text, re.IGNORECASE
    ):
        # Spanish tax id plus Spanish tax wording: the document is in euros even
        # when it never prints the symbol, and this stops a model from guessing
        # a foreign currency on a Spanish supplier invoice.
        header["currency"] = "EUR"
    return header


def _layer3_header_llm(cfg: OCRConfig, text):
    """Text -> header JSON from the configured model. Swap cfg.llm_* for any."""
    out = _chat(cfg.llm_base_url, cfg.llm_model, cfg.llm_api_key,
                [{"role": "system", "content": HEADER_PROMPT},
                 {"role": "user", "content": text[:4500]}],
                max_tokens=300, timeout=cfg.llm_timeout,
                disable_thinking=cfg.disable_thinking)
    m = re.search(r"\{.*\}", out, re.DOTALL)
    if not m:
        return {}
    for end in range(len(m.group(0)), 0, -1):
        if m.group(0)[end - 1] != "}":
            continue
        try:
            return json.loads(m.group(0)[:end])
        except Exception:
            continue
    return {}


def layer3_header(cfg: OCRConfig, text):
    """Text -> header JSON: rules first, the model only fills what is missing.

    The document is the source of truth for what it states plainly (letterhead,
    CIF, date), so a guess never overwrites it. The model is best-effort: an
    endpoint that is down or rejects the key leaves the deterministic header
    intact instead of failing the whole pipeline, because the amounts come from
    the fiscal layer and those must still reach the caller.
    """
    header = layer3_header_rules(text)
    try:
        guessed = _layer3_header_llm(cfg, text)
    except Exception:  # noqa: BLE001 — a dead model must not lose the numbers
        return header
    for key, value in (guessed or {}).items():
        if value and not header.get(key):
            header[key] = value
    return header


# --------------------------------------------------------------------------
# Layer 4 — Validation + Odoo mapping rules (model-free).
# --------------------------------------------------------------------------
def layer4_validate(header, fiscal):
    """Arithmetic sanity checks + hard validators. Returns (ok, issues, merged).

    Two things are now model-independent, so they override the header model's
    confidence: the NIF control digit (``validate_nif``) and the presence of a
    bookable total. A hard failure forces review even when the model reports
    0.99. Per-field ``{value, confidence, provenance}`` is attached so the UI
    can say "read" vs "calculated"; unread fields are not recorded at all.
    """
    issues = []
    hard_failures = []
    field_confidence = {}
    merged = dict(header)
    merged.update({
        "invoice_line_ids": fiscal["fiscal_lines"],
        "amount_total": fiscal["amount_total"],
        "amount_tax": fiscal["amount_tax"],
        "fiscal_found": fiscal["fiscal_found"],
    })
    # Deterministic values win over the model: a 1.7B header guess is not a
    # source of truth for numbers that can be read off the document.
    for key in ("amount_subtotal", "invoice_number"):
        if fiscal.get(key) is not None:
            merged[key] = fiscal[key]
    if merged.get("amount_subtotal") is not None:
        merged.setdefault("amount_untaxed", merged["amount_subtotal"])

    total = fiscal["amount_total"]
    tax = fiscal["amount_tax"]
    lines = fiscal["fiscal_lines"]
    reverse_charge = fiscal.get("is_reverse_charge", False)

    if total is None:
        issues.append("amount_total missing: invoice flagged for human review")
    elif fiscal.get("fiscal_found"):
        field_confidence["amount_total"] = {
            "value": total, "confidence": 0.95, "provenance": "fiscal_summary",
        }
    elif lines:
        field_confidence["amount_total"] = {
            "value": total, "confidence": 0.8, "provenance": "item_lines",
        }
    else:
        field_confidence["amount_total"] = {
            "value": total, "confidence": 0.5, "provenance": "document_text",
        }

    if tax is None and not reverse_charge:
        issues.append("amount_tax missing (may be reverse charge / exempt)")

    # Arithmetic: sum of bases should equal total minus tax (when both known)
    if total is not None and tax is not None and lines and fiscal["fiscal_found"]:
        bases_sum = round(sum(l["price_subtotal"] for l in lines), 2)
        delta = abs(bases_sum + tax - total)
        if delta > 1.0 and delta / max(total, 1e-9) > 0.01:
            issues.append(
                f"arithmetic mismatch: bases={bases_sum} + tax={tax} != total={total}"
            )

    # Hard validator: NIF control digit. Model-independent — it caps the
    # field confidence at 0 and forces review, so the model cannot vouch for
    # a fiscal id it could not have read correctly.
    vat = merged.get("vat") or ""
    if vat:
        if validate_nif(vat):
            field_confidence["vat"] = {
                "value": vat, "confidence": 1.0, "provenance": "deterministic",
            }
        else:
            hard_failures.append("vat")
            issues.append(f"vat: NIF/CIF with invalid control digit ({vat})")
            field_confidence["vat"] = {
                "value": vat, "confidence": 0.0,
                "provenance": "deterministic", "valid": False,
            }

    ok = (
        total is not None
        and not hard_failures
        and not any("mismatch" in i or "missing" in i for i in issues)
    )
    merged["_field_confidence"] = field_confidence
    return ok, issues, merged


# --------------------------------------------------------------------------
# Document type classification (T5 · NRA-5525)
#
# Decide what a document is (invoice / expense ticket / business card /
# unknown) BEFORE extracting amounts, so the right extractor can be chosen.
# Pre-classification is DETERMINISTIC; the layer-3 LLM is only consulted when
# the signals conflict — that is the whole point of the gate (cost + latency).
#
# Gating principle: a document that carries monetary amounts is either an
# invoice or a receipt; a document without amounts is either a card or
# nothing. That cleanly separates the two families before the finer
# invoice/ticket distinction (VAT presence).
# --------------------------------------------------------------------------

_CARD_EMAIL_RE = re.compile(
    r"\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b", re.IGNORECASE
)
_CARD_PHONE_RE = re.compile(r"[+]?\d[\d .\-]{6,}\d")
_CARD_DATE_RE = re.compile(r"\b\d{1,2}[-/.]\d{1,2}[-/.]\d{2,4}\b")


class DocumentClassification:
    """The result of classifying a document's type."""

    __slots__ = ("type", "confidence", "source", "reason")

    def __init__(self, type, confidence, source, reason=""):
        self.type = type
        self.confidence = confidence
        self.source = source
        self.reason = reason

    def as_dict(self):
        return {
            "type": self.type,
            "confidence": self.confidence,
            "source": self.source,
            "reason": self.reason,
        }


def _has_phone_number(text):
    """A phone-like run of 7-15 digits that is not a date (DD/MM/YYYY).

    Dates are excluded on purpose: a document can carry a date and a total
    without being a card, and "03/11/2026" would otherwise look like a phone.
    """
    for match in _CARD_PHONE_RE.finditer(text):
        digits = re.sub(r"\D", "", match.group())
        if 7 <= len(digits) <= 15 and not _CARD_DATE_RE.search(match.group()):
            return True
    return False


def _classify_deterministic(text, fiscal):
    """Decide a clear-cut type, or return None when the document is ambiguous.

    The ambiguous branch is deliberately small: an invoice whose VAT was not
    read (it still carries an invoice reference) and a receipt that also
    carries contact info both defer to the model, rather than being
    mislabelled as the wrong document.
    """
    has_vat = bool(_VAT_LABEL.search(text) or _VAT_BARE.search(text))
    has_amounts = bool(
        fiscal.get("amount_subtotal")
        or fiscal.get("amount_total")
        or fiscal.get("amount_tax")
        or re.search(r"\b\d[\d .]\d{2}[,\.]\d{2}\b", text)
    )

    # No amounts -> a card or nothing.
    if not has_amounts:
        if _CARD_EMAIL_RE.search(text):
            return DocumentClassification(
                "contact", 0.9, "deterministic", "email, no amounts"
            )
        if _has_phone_number(text) and _parse_partner_name(text):
            return DocumentClassification(
                "contact", 0.8, "deterministic", "phone + name, no amounts"
            )
        return None

    # Amounts present -> invoice or receipt.
    if has_vat:
        # A supplier VAT is a strong invoice signal; a receipt does not carry one.
        return DocumentClassification(
            "invoice", 0.85, "deterministic", "VAT present with amounts"
        )
    if fiscal.get("invoice_number"):
        # Amounts but no VAT, yet an invoice reference is present: an invoice
        # whose CIF was not read. Defer rather than book it as an expense.
        return None
    return DocumentClassification(
        "expense", 0.8, "deterministic", "amounts, no supplier VAT"
    )


def _fallback_best_effort(text, fiscal):
    """Used when the model is unavailable for an ambiguous document."""
    if fiscal.get("invoice_number") or _VAT_LABEL.search(text) or _VAT_BARE.search(text):
        return DocumentClassification(
            "invoice", 0.0, "model-unavailable",
            "model unavailable; invoice reference, no VAT",
        )
    if any(fiscal.get(k) for k in ("amount_subtotal", "amount_total", "amount_tax")):
        return DocumentClassification(
            "expense", 0.0, "model-unavailable",
            "model unavailable; amounts, no VAT fallback",
        )
    return DocumentClassification(
        "unknown", 0.0, "model-unavailable", "model unavailable; no signal"
    )


def _classify_document_type_llm(cfg: OCRConfig, text):
    """Layer-3 LLM fallback: text -> a document type string, or None."""
    if cfg is None:
        cfg = OCRConfig()
    prompt = (
        "You are a document intake classifier. Decide the type of the document "
        "from its OCR text and reply with ONLY a JSON object: "
        '{"type": "invoice" | "expense" | "contact" | "unknown"}.\n\n'
        "Definitions: invoice = a purchase bill with supplier + amounts; "
        "expense = a receipt/ticket; contact = a business card with "
        "name/email/phone; unknown = none of the above.\n\n"
        f"OCR text:\n{text[:3000]}"
    )
    raw = _chat(
        cfg.llm_base_url, cfg.llm_model, cfg.llm_api_key,
        [{"role": "user", "content": prompt}],
        max_tokens=50, timeout=cfg.llm_timeout, disable_thinking=cfg.disable_thinking,
    )
    parsed = re.search(r"\{.*\}", raw, re.DOTALL)
    if not parsed:
        return None
    try:
        data = json.loads(parsed.group(0))
    except (ValueError, TypeError):
        return None
    if not isinstance(data, dict):
        return None
    return data.get("type")


def classify_document_type(text, fiscal=None, cfg: OCRConfig = None):
    """Classify a document's type BEFORE extracting amounts.

    Deterministic pre-classification; the layer-3 LLM only runs on ambiguous
    documents. If the model is unavailable for an ambiguous document, the
    result degrades to a deterministic best effort rather than losing it.
    """
    text = (text or "").strip()
    if not text:
        return DocumentClassification("unknown", 0.0, "deterministic", "empty document")

    if fiscal is None:
        fiscal = layer2_fiscal(text)

    decision = _classify_deterministic(text, fiscal)
    if decision is not None:
        return decision

    try:
        mtype = _classify_document_type_llm(cfg, text)
    except Exception:  # noqa: BLE001 — a dead model must not lose the document
        return _fallback_best_effort(text, fiscal)

    if mtype in ("invoice", "expense", "contact", "unknown"):
        return DocumentClassification(mtype, 0.6, "model", "layer-3 LLM disambiguated")
    return _fallback_best_effort(text, fiscal)


# --------------------------------------------------------------------------
# Orchestrator — the 4-layer pipeline. Agnostic end to end.
# --------------------------------------------------------------------------
def _run_text_layers(text, cfg, source="client-ocr"):
    """Layers 2-4 over one invoice's text."""
    # Layer 2: fiscal block (deterministic, no model).
    fiscal = layer2_fiscal(text)
    # Layer 3: header (LLM interpretation).
    header = layer3_header(cfg, text)
    # Layer 4: validation + Odoo rules.
    ok, issues, merged = layer4_validate(header, fiscal)
    ok, issues = _apply_multi_invoice_issue(text, ok, issues)
    merged["_ok"] = ok
    merged["_issues"] = issues
    merged["_raw_text"] = text[:2000]
    merged["_source"] = source
    # Document type: decided before extraction, deterministic when clear.
    classification = classify_document_type(text, fiscal=fiscal, cfg=cfg)
    merged["document_type"] = classification.type
    merged["classification_source"] = classification.source
    merged["classification_reason"] = classification.reason
    return merged


def run_pipeline_from_text(text, cfg: OCRConfig = None):
    """Run layers 2-4 on text already extracted in the client (runonweb OCR).

    Layer 1 (vision) is skipped: the browser produced the text locally, so
    the image never has to reach a vision model. The output schema matches
    :func:`run_pipeline` exactly, so callers do not branch on the source.

    A document that holds several independent invoices (each page opens its
    own invoice number) is run once per invoice: the first invoice is the
    result and ``_invoices`` carries the rest. One invoice on several pages
    stays one invoice.
    """
    cfg = cfg or OCRConfig()
    text = (text or "").strip()
    if not text:
        raise ValueError("run_pipeline_from_text requires non-empty text")

    pages = text.split("\f")
    groups = split_invoice_pages(pages)
    if len(groups) <= 1:
        return _run_text_layers(text, cfg)

    invoices = [
        _run_text_layers("\n".join(pages[i] for i in group).strip(), cfg)
        for group in groups
    ]
    merged = dict(invoices[0])
    merged["_invoices"] = invoices
    merged["_invoice_count"] = len(invoices)
    return merged


def run_pipeline(pdf_path, cfg: OCRConfig = None):
    cfg = cfg or OCRConfig()
    import fitz
    # Layer 1: native text layer FIRST (digital PDFs: exact, deterministic, no model).
    # Vision is only the fallback when the text layer has no usable total
    # (scanned/image-only PDFs, or layouts where values precede labels).
    doc = fitz.open(pdf_path)
    text_layer = "\n".join(p.get_text() for p in doc[: cfg.max_pages])
    doc.close()
    text_layer = text_layer.strip()
    source = "text-layer"

    # Vision fallback: scanned/image-only PDFs, or layouts where the text
    # layer has no usable total (values precede labels).
    vision_text = None
    if len(text_layer) < 60 or layer2_fiscal(text_layer).get("amount_total") is None:
        images = pdf_to_images(pdf_path, cfg.dpi, cfg.max_pages)
        vision_text = ""
        for img in images:
            vision_text += layer1_vision(cfg, img) + "\n"
        vision_text = vision_text.strip()

    # Layer 1 decision: fiscal wants a total-bearing text, header wants exact text.
    fiscal_text = vision_text if (vision_text and layer2_fiscal(text_layer).get("amount_total") is None) else text_layer
    header_text = text_layer if len(text_layer) >= 60 else (vision_text or text_layer)
    if vision_text and layer2_fiscal(fiscal_text).get("amount_total") is None:
        source = "vision"
    elif not vision_text and fiscal_text == text_layer:
        source = "text-layer"
    elif vision_text:
        source = "hybrid"
    else:
        source = "text-layer"

    # Layer 2: fiscal block (deterministic)
    fiscal = layer2_fiscal(fiscal_text)

    # Layer 3: header (LLM)
    header = layer3_header(cfg, header_text)

    # Layer 4: validation
    ok, issues, merged = layer4_validate(header, fiscal)
    ok, issues = _apply_multi_invoice_issue(fiscal_text, ok, issues)
    merged["_ok"] = ok
    merged["_issues"] = issues
    merged["_raw_text"] = (fiscal_text + "\n---HEADER---\n" + header_text)[:2000]
    merged["_source"] = source
    # Document type: decided before extraction, deterministic when clear.
    classification = classify_document_type(fiscal_text, fiscal=fiscal, cfg=cfg)
    merged["document_type"] = classification.type
    merged["classification_source"] = classification.source
    merged["classification_reason"] = classification.reason
    return merged
