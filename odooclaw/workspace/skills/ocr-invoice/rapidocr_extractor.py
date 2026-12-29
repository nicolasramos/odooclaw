#!/usr/bin/env python3
"""RapidOCR extractor for OdooClaw OCR skill.

Pipeline 100% CPU (N100): RapidOCR (texto + coordenadas) -> parser posicional
-> lógica de negocio (vendors conocidos, impuestos, validaciones).

Portado de las pautas del flujo n8n de OCR de facturas
(limpiador universal) + módulo account_dynamic_rules (reglas Odoo).
Reemplaza al VL 450M en el flujo de facturas: un solo motor, sin modelo de visión.
"""

import json
import os
import re
import subprocess
import sys
import tempfile
from typing import Any, Optional


def log(msg: str) -> None:
    sys.stderr.write(f"[ocr-rapidocr] {msg}\n")
    sys.stderr.flush()


# ---------------------------------------------------------------------------
# Mapa de vendors conocidos (configurable, sin datos especificos)
# ---------------------------------------------------------------------------
KNOWN_VENDORS: dict[str, dict[str, str]] = {}


def _load_known_vendors(extra: Optional[dict[str, dict[str, str]]] = None) -> None:
    """Carga vendors conocidos. Por defecto vacío (configurable por el usuario)."""
    KNOWN_VENDORS.clear()
    if extra:
        KNOWN_VENDORS.update(extra)


# ---------------------------------------------------------------------------
# Números
# ---------------------------------------------------------------------------
def clean_number(num: Any) -> float:
    if isinstance(num, (int, float)):
        return float(num)
    if num is None:
        return 0.0
    s = str(num).strip()
    if not s:
        return 0.0
    # Quitar símbolos de moneda y espacios
    s = s.replace("€", "").replace("EUR", "").replace("$", "").replace("USD", "")
    s = s.replace(" ", "").replace("\u00a0", "")
    if s.count(",") == 1 and s.count(".") == 0:
        s = s.replace(",", ".")
    elif s.count(",") >= 1 and s.count(".") >= 1:
        # europeo 1.234,56 -> el separador decimal es la última coma
        if s.rfind(",") > s.rfind("."):
            s = s.replace(".", "").replace(",", ".")
        else:
            s = s.replace(",", "")
    try:
        return float(s)
    except ValueError:
        return 0.0


# ---------------------------------------------------------------------------
# Fechas (heurística DD/MM/YYYY vs MM/DD/YYYY)
# ---------------------------------------------------------------------------
def norm_date(value: Any, default: str = "", day_first: bool = False) -> str:
    if not value:
        return default
    s = str(value).strip()
    if re.match(r"\d{4}-\d{2}-\d{2}", s):
        return s[:10]
    m = re.match(r"(\d{1,2})[/.](\d{1,2})[/.](\d{2,4})", s)
    if m:
        a, b, y = m.groups()
        y = "20" + y if len(y) == 2 else y
        if int(a) > 12:
            d, mo = int(a), int(b)
        elif int(b) > 12:
            mo, d = int(a), int(b)
        elif day_first:
            d, mo = int(a), int(b)  # etiqueta europea (fecha): día/mes
        else:
            mo, d = int(a), int(b)  # ambiguo: asumir mes/día (US)
        return f"{int(y):04d}-{mo:02d}-{d:02d}"
    # formato largo "May 7th, 2025" / "Aug 13, 2018"
    from datetime import datetime

    cleaned = re.sub(r"(\d+)(st|nd|rd|th)", r"\1", s)
    for fmt in ("%b %d, %Y", "%B %d, %Y", "%d %b %Y", "%d %B %Y", "%b %d %Y", "%B %d %Y"):
        try:
            return datetime.strptime(cleaned, fmt).strftime("%Y-%m-%d")
        except Exception:
            continue
    return default


# ---------------------------------------------------------------------------
# RapidOCR engine (lazy singleton)
# ---------------------------------------------------------------------------
_engine = None
_engine_api = None  # "v3" (rapidocr >= 3, PP-OCRv6) | "legacy" (rapidocr_onnxruntime, PP-OCRv4)


def _rapidocr_params() -> dict:
    """Modelo PP-OCRv6 segun OCR_RAPIDOCR_TIER (tiny por defecto).

    Todos son Apache-2.0 y corren en CPU con onnxruntime; lo unico que cambia
    es el tamano de los pesos y el coste: tiny ~6 MB (1.5M parametros), small
    ~31 MB (7.7M), medium ~139 MB (34.5M). tiny lee la cabecera, el bloque
    fiscal y los totales igual que small con 5 veces menos pesos.
    """
    tier = os.environ.get("OCR_RAPIDOCR_TIER", "tiny").strip().lower()
    if tier not in ("tiny", "small", "medium"):
        tier = "tiny"
    from rapidocr import EngineType, LangDet, LangRec, ModelType, OCRVersion

    model_type = {
        "tiny": ModelType.TINY,
        "small": ModelType.SMALL,
        "medium": ModelType.MEDIUM,
    }[tier]
    return {
        "Det.engine_type": EngineType.ONNXRUNTIME,
        "Det.lang_type": LangDet.CH,
        "Det.model_type": model_type,
        "Det.ocr_version": OCRVersion.PPOCRV6,
        "Rec.engine_type": EngineType.ONNXRUNTIME,
        "Rec.lang_type": LangRec.CH,
        "Rec.model_type": model_type,
        "Rec.ocr_version": OCRVersion.PPOCRV6,
        "Global.use_cls": False,
    }


def _get_engine():
    global _engine, _engine_api
    if _engine is not None:
        return _engine
    try:
        # rapidocr >= 3.x trae PP-OCRv6 (Apache-2.0) y devuelve RapidOCROutput.
        from rapidocr import RapidOCR

        try:
            _engine = RapidOCR(params=_rapidocr_params())
        except Exception:
            _engine = RapidOCR()
        _engine_api = "v3"
    except ImportError:
        try:
            # Paquete legacy: PP-OCRv4 chino/inglés, devuelve (lista, tiempo).
            from rapidocr_onnxruntime import RapidOCR

            _engine = RapidOCR()
            _engine_api = "legacy"
        except ImportError:
            raise RuntimeError(
                "RapidOCR no está instalado. "
                "Instala con: pip install rapidocr onnxruntime"
            )
    return _engine


def _run_engine(engine, image_path):
    """Ejecuta RapidOCR y normaliza la salida a [(box, texto, confianza)].

    rapidocr >= 3.x devuelve un RapidOCROutput con txts/scores/boxes; el
    paquete legacy rapidocr_onnxruntime devuelve (lista, tiempo).
    """
    if _engine_api == "v3":
        out = engine(image_path)
        txts = getattr(out, "txts", None)
        if not txts:
            return []
        boxes = getattr(out, "boxes", None)
        scores = getattr(out, "scores", None)
        dets = []
        for i, text in enumerate(txts):
            box = boxes[i] if boxes is not None and i < len(boxes) else None
            if box is not None:
                box = [[float(p[0]), float(p[1])] for p in box]
            else:
                box = [[0.0, 0.0]] * 4
            conf = 1.0
            if scores is not None and i < len(scores):
                conf = float(scores[i])
            dets.append((box, text, conf))
        return dets
    result, _elapse = engine(image_path)
    return result or []


def _pdf_to_images(pdf_data: bytes, dpi: int = 170, max_pages: int = 10):
    """Convierte PDF a imágenes JPEG. Devuelve lista de (bytes, path)."""
    out = []
    with tempfile.TemporaryDirectory(prefix="ocr_rapid_") as workdir:
        pdf_path = os.path.join(workdir, "invoice.pdf")
        with open(pdf_path, "wb") as f:
            f.write(pdf_data)
        prefix = os.path.join(workdir, "page")
        bin_path = (
            "/opt/homebrew/bin/pdftoppm"
            if os.path.exists("/opt/homebrew/bin/pdftoppm")
            else "pdftoppm"
        )
        cmd = [bin_path, "-jpeg", "-r", str(dpi), pdf_path, prefix]
        proc = subprocess.run(cmd, capture_output=True, timeout=120)
        if proc.returncode != 0:
            return {"isError": True, "content": f"pdftoppm failed: {proc.stderr.decode(errors='replace')[:500]}"}
        pages = sorted(
            [p for p in os.listdir(workdir) if p.endswith(".jpg")],
            key=lambda p: int(re.search(r"(\d+)", p).group(1)),
        )[:max_pages]
        for page in pages:
            with open(os.path.join(workdir, page), "rb") as f:
                out.append((f.read(), os.path.join(workdir, page)))
    return {"images": out}


# ---------------------------------------------------------------------------
# Parser posicional: convierte resultados de RapidOCR en filas/columnas
# ---------------------------------------------------------------------------
def _rows_from_ocr(result, y_tolerance: float = 15.0):
    """Agrupa detecciones de RapidOCR en filas ordenadas.

    result: lista de [box(4 puntos), texto, confianza]
    Devuelve: list[(y_center, [(x_center, text)])]
    """
    items = []
    for box, text, conf in result:
        if not text or not text.strip():
            continue
        ys = [p[1] for p in box]
        xs = [p[0] for p in box]
        items.append(((min(ys) + max(ys)) / 2, (min(xs) + max(xs)) / 2, text.strip()))
    items.sort(key=lambda t: t[0])
    rows = []
    for y, x, text in items:
        if rows and abs(y - rows[-1][0]) <= y_tolerance:
            rows[-1][1].append((x, text))
        else:
            rows.append((y, [(x, text)]))
    for _, cells in rows:
        cells.sort(key=lambda c: c[0])
    return rows


def _find_row(rows, keyword: str, after: Optional[float] = None):
    """Busca la primera fila cuyo texto contiene keyword (case-insensitive)."""
    kw = keyword.lower()
    for y, cells in rows:
        if after is not None and y < after:
            continue
        joined = " ".join(t for _, t in cells).lower()
        if kw in joined:
            return y, cells
    return None


# ---------------------------------------------------------------------------
# Extracción posicional de cabecera y líneas
# ---------------------------------------------------------------------------
def parse_invoice(ocr_result, all_text: str) -> dict[str, Any]:
    """Extrae cabecera + líneas de tabla a partir del OCR posicional."""
    rows = _rows_from_ocr(ocr_result)
    data: dict[str, Any] = {
        "partner_name": "",
        "vat": "",
        "customer_vat": "",
        "ref": "",
        "invoice_date": "",
        "currency": "EUR",
        "amount_total": 0.0,
        "is_reverse_charge": False,
        "number_of_pages": 1,
        "invoice_line_ids": [],
    }
    lower_all = all_text.lower()

    # --- Reverse charge / exento ---
    for flag in (
        "reverse charge",
        "inversión del sujeto pasivo",
        "inversion del sujeto pasivo",
        "steuerschuldnerschaft",
        "vat exempt",
        "intracomunit",
    ):
        if flag in lower_all:
            data["is_reverse_charge"] = True
            break

    # --- Ref: buscar fila con "invoice no"/"invoiceno"/"factura nº" (pegado o no) ---
    # Normalizar el texto de cada fila (quitar espacios) para tolerar OCR pegado.
    ref_row = None
    for y, cells in rows:
        joined = " ".join(t for _, t in cells)
        compact = re.sub(r"\s+", "", joined).lower()
        if re.search(r"(invoiceno\.?|invoicenumber|facturan[ºo]\.?|facturanumero|factura\s*[:#])", compact):
            ref_row = (y, cells)
            break
    if ref_row:
        y0, cells = ref_row
        joined = " | ".join(t for _, t in cells)
        m = re.search(
            r"\b(?:invoice\s*(?:no\.?|number)|factura\s*(?:nº|n\.?|numero|número)|factura\s*[:#]|no\.?|number|nº|n\.?)\s*[:#]?\s*([A-Z0-9/\-_]{3,30})",
            joined,
            re.IGNORECASE,
        )
        if not m:
            # El valor suele estar en la fila siguiente (header y valor separados)
            for y2, cells2 in rows:
                if y2 <= y0:
                    continue
                if y2 > y0 + 120:
                    break
                joined2 = " ".join(t for _, t in cells2)
                m2 = re.search(r"\b([A-Z0-9/\-_]{3,30})\b", joined2)
                # El candidato debe parecer un ref: contener al menos un dígito
                if m2 and re.search(r"\d", m2.group(1)) and not re.search(
                    r"(date|fecha|total|amount)", joined2, re.IGNORECASE
                ):
                    m = m2
                    break
        if m:
            data["ref"] = m.group(1).strip()

    # --- Fecha: junto a "date" / "fecha" / "data" (o la fila siguiente) ---
    for kw in ("date", "fecha", "data"):
        row = _find_row(rows, kw)
        if row:
            y0, cells = row
            joined = " ".join(t for _, t in cells)
            m = re.search(r"(\d{1,2}[/.]\d{1,2}[/.]\d{2,4}|[A-Z][a-z]{2}\.?\s+\d{1,2},?\s*\d{4})", joined)
            if not m:
                for y2, cells2 in rows:
                    if y2 > y0 + 80:
                        break
                    if y2 <= y0:
                        continue
                    joined2 = " ".join(t for _, t in cells2)
                    m = re.search(r"(\d{1,2}[/.]\d{1,2}[/.]\d{2,4}|[A-Z][a-z]{2}\.?\s+\d{1,2},?\s*\d{4})", joined2)
                    if m:
                        break
            if m:
                data["invoice_date"] = norm_date(m.group(1), day_first=kw in ("fecha", "data"))
                break

    # --- Total: la fila con "total" más cercana al final (excluyendo subtotal) ---
    # Solo filas con importe: el pie legal suele decir "total" sin cifras.
    total_candidates = [
        r
        for r in rows
        if re.search(r"\btotal\b", " ".join(t for _, t in r[1]), re.IGNORECASE)
        and "subtotal" not in " ".join(t for _, t in r[1]).lower()
        and re.search(r"\d", " ".join(t for _, t in r[1]))
    ]
    if total_candidates:
        _, cells = total_candidates[-1]
        joined = " ".join(t for _, t in cells)
        nums = [clean_number(t) for t in re.findall(r"\d[\d.,]*", joined)]
        nums = [n for n in nums if n > 0]
        if nums:
            # el total es el número más grande de la fila
            data["amount_total"] = max(nums)

    # --- Moneda ---
    if "€" in all_text or "eur" in lower_all:
        data["currency"] = "EUR"
    elif "$" in all_text or "usd" in lower_all:
        data["currency"] = "USD"
    elif "£" in all_text or "gbp" in lower_all:
        data["currency"] = "GBP"

    # --- Líneas de tabla: filas entre el header de columnas y subtotal/total ---
    # Header SOLO en la mitad superior (evita falsos positivos en notas del pie)
    max_y = max((r[0] for r in rows), default=0)
    header_row = None
    for kw in ("item", "quantity", "cantidad", "product description", "product", "articulo", "artículo", "descripcion", "descripción"):
        r = _find_row(rows, kw)
        if r and r[0] < max_y * 0.6:
            header_row = r
            break
    end_row = None
    for kw in ("subtotal", "total", "importe total"):
        r = _find_row(rows, kw)
        if r:
            end_row = r
            break
    if header_row and end_row and end_row[0] > header_row[0]:
        for y, cells in header_row[1] if header_row else []:
            pass
        for y, cells in rows:
            if y <= header_row[0] or y >= end_row[0]:
                continue
            joined = " ".join(t for _, t in cells)
            # Solo filas con al menos un número
            if not re.search(r"\d", joined):
                continue
            # Separar SOLO tokens numéricos completos (no códigos incrustados tipo PO02529)
            num_tokens = re.findall(r"(?<![\w])[\d.,]+(?![\w])", joined)
            nums = [clean_number(t) for t in num_tokens]
            nums = [n for n in nums if n > 0]
            # Quitar el texto de la descripción (eliminar tokens numéricos completos)
            desc = re.sub(r"(?<![\w])[\d.,]+(?![\w])", " ", joined).strip()
            desc = re.sub(r"[\$€£]\s*", "", desc).strip()
            desc = re.sub(r"\s{2,}", " ", desc).strip()
            line = {
                "name": desc or "Item",
                "quantity": 1.0,
                "price_unit": 0.0,
                "price_subtotal": 0.0,
                "discount": 0.0,
                "tax_rate": 0.0,
            }
            if nums:
                # Lógica robusta: el ÚLTIMO número es el subtotal de la línea.
                # El precio unitario es el mayor divisor entero del subtotal
                # (descarta el No. de línea, cantidades, etc.).
                total_line = nums[-1]
                price = None
                for cand in sorted(nums[:-1], reverse=True):
                    if cand <= 0:
                        continue
                    if abs(total_line / cand - round(total_line / cand)) < 0.01:
                        price = cand
                        break
                if price is not None:
                    line["price_unit"] = price
                    line["quantity"] = round(total_line / price)
                    line["price_subtotal"] = total_line
                else:
                    # Sin relación clara: usar penúltimo como precio
                    line["price_unit"] = nums[-2] if len(nums) >= 2 else total_line
                    line["price_subtotal"] = total_line
            # Detectar "GRATIS" / "free" / "0.00" en portes
            if "gratis" in joined.lower() or "free" in joined.lower() or line["price_subtotal"] == 0:
                line["quantity"] = 0.0
            if line["price_subtotal"] > 0 or line["price_unit"] > 0:
                data["invoice_line_ids"].append(line)

    # --- Partner: primera fila con nombre (no códigos, no keywords, sin dígitos) ---
    for y, cells in rows[:8]:
        joined = " ".join(t for _, t in cells)
        if len(joined) < 3:
            continue
        # Saltar códigos/refs (empiezan con #, $, dígito) y filas con dígitos (direcciones)
        if re.match(r"^[\s#\$\d\W]", joined) or re.search(r"\d", joined):
            continue
        if re.search(
            r"\b(invoice|factura|date|fecha|page|tel|email|www|bill|due|balance|no|amount|total|subtotal)\b|@",
            joined.lower(),
        ):
            continue
        data["partner_name"] = joined
        break

    # --- VAT: buscar patrón CIF/NIF (excluyendo contextos bancarios) ---
    # Excluir líneas que contengan IFSC/Bank/Account (suelen ser códigos bancarios)
    bank_lines = []
    for y, cells in rows:
        joined = " ".join(t for _, t in cells).lower()
        if "ifsc" in joined or "bank" in joined or "account no" in joined or "iban" in joined:
            bank_lines.append(joined)
    _VAT_RE = r"\b([A-HJ-NP-SUVW]\d{7}[0-9A-J]|\d{8}[A-Z]|[A-Z]{2}[\dA-Z]{6,12}\d|[A-Z]{2}[\d.]{9,14})\b"
    vat_m = re.search(_VAT_RE, all_text)
    if vat_m:
        vat = vat_m.group(1)
        # Si el match cae en una línea bancaria, buscar el siguiente candidato
        for bl in bank_lines:
            if vat.lower() in bl:
                vat = ""
                rest = all_text
                for m2 in re.finditer(_VAT_RE, all_text):
                    cand = m2.group(1)
                    if not any(cand.lower() in bl2 for bl2 in bank_lines):
                        vat = cand
                        break
                break
        if vat:
            data["vat"] = vat

    return data


# ---------------------------------------------------------------------------
# Lógica de negocio (portada del limpiador n8n)
# ---------------------------------------------------------------------------
def apply_business_rules(data: dict[str, Any], raw_text: str = "", company_vats: Optional[list[str]] = None) -> dict[str, Any]:
    """Aplica reglas de negocio: vendors conocidos, validaciones, impuestos."""
    company_vats = company_vats or []
    lower = raw_text.lower()

    # Anti-auto-factura: si el VAT detectado es de NUESTRA empresa, descartar
    vat = (data.get("vat") or "").upper().replace(" ", "")
    if vat in [v.upper().replace(" ", "") for v in company_vats]:
        data["vat"] = ""
        data["partner_name"] = ""

    # Vendor conocido por texto (si la config tiene KNOWN_VENDORS)
    detected = None
    for key, vendor in KNOWN_VENDORS.items():
        if key.lower() in lower:
            detected = vendor
            break
    if detected:
        data["partner_name"] = detected["name"]
        data["vat"] = detected["vat"]

    # Sanity: si no hay partner, marcar pendiente
    if not data.get("partner_name"):
        data["partner_name"] = "PROVEEDOR_PENDIENTE"

    # Líneas: limpiar vacías
    valid = []
    for line in data.get("invoice_line_ids", []):
        if line["price_unit"] == 0 and line["price_subtotal"] == 0 and line["quantity"] == 0:
            continue
        if line["quantity"] == 0 and line["price_subtotal"] > 0:
            line["quantity"] = 1.0
        valid.append(line)
    data["invoice_line_ids"] = valid

    data["amount_untaxed"] = round(sum(l["price_subtotal"] for l in valid), 2)

    # Si no hay líneas pero hay total: crear línea única genérica
    if not valid and data.get("amount_total", 0) > 0:
        data["invoice_line_ids"] = [
            {
                "name": data.get("partner_name", "Item"),
                "quantity": 1.0,
                "price_unit": data["amount_total"],
                "price_subtotal": data["amount_total"],
                "discount": 0.0,
                "tax_rate": 0.0,
            }
        ]
        data["amount_untaxed"] = data["amount_total"]

    return data


# ---------------------------------------------------------------------------
# Bloque fiscal semantico (pipeline.py, capa 2) + validacion (capa 4)
# ---------------------------------------------------------------------------
def _apply_fiscal_block(data: dict[str, Any], all_text: str) -> None:
    """Sustituye las lineas posicionales por el bloque fiscal cuando existe.

    El parser posicional depende de la maquetacion y suma filas que no son
    importes; la capa 2 de pipeline.py lee 'Base: 22,41 - Tipo: 7,00 - IGIC:
    1,57' y devuelve una linea por tipo con su cuota. Solo actua si encuentra
    bloque fiscal (fiscal_found); si no, deja el resultado posicional.

    Despues valida con la capa 4 (NIF, total contable, aritmetica) y deja
    validation_ok/validation_issues y partner_vat: la creacion de factura
    depende de ellas, no de una bandera ausente.
    """
    try:
        import pipeline  # modulo hermano en la misma carpeta de la skill
    except ImportError:
        return
    try:
        fiscal = pipeline.layer2_fiscal(all_text)
    except Exception:
        fiscal = None

    if fiscal and fiscal.get("fiscal_found"):
        mapped = []
        for line in fiscal.get("fiscal_lines") or []:
            subtotal = float(line.get("price_subtotal") or 0)
            if subtotal <= 0:
                continue
            mapped.append(
                {
                    "name": line.get("name") or "Base",
                    "quantity": 1.0,
                    "price_unit": subtotal,
                    "price_subtotal": subtotal,
                    "discount": 0.0,
                    "tax_rate": float(line.get("tax_percentage") or 0),
                }
            )
        if mapped:
            data["invoice_line_ids"] = mapped
            data["amount_untaxed"] = round(sum(x["price_subtotal"] for x in mapped), 2)
        if fiscal.get("amount_tax") is not None:
            data["amount_tax"] = float(fiscal["amount_tax"])
        if not data.get("amount_total") and fiscal.get("amount_total"):
            data["amount_total"] = float(fiscal["amount_total"])
        if not data.get("ref") and fiscal.get("invoice_number"):
            data["ref"] = fiscal["invoice_number"]
        data["fiscal_found"] = True

    # Capa 4: validadores duros (NIF, total, aritmetica) sobre lo leido.
    fiscal_for_validation = dict(fiscal or {})
    fiscal_for_validation.setdefault("fiscal_lines", data.get("invoice_line_ids") or [])
    if fiscal_for_validation.get("amount_total") is None:
        fiscal_for_validation["amount_total"] = data.get("amount_total") or None
    if "amount_tax" not in fiscal_for_validation:
        fiscal_for_validation["amount_tax"] = data.get("amount_tax")
    fiscal_for_validation.setdefault("fiscal_found", bool(data.get("fiscal_found")))
    fiscal_for_validation.setdefault("is_reverse_charge", bool(data.get("is_reverse_charge")))
    header = {
        "partner_name": data.get("partner_name", ""),
        "vat": data.get("vat", ""),
        "customer_vat": data.get("customer_vat", ""),
        "ref": data.get("ref", ""),
        "invoice_date": data.get("invoice_date", ""),
        "currency": data.get("currency", "EUR"),
    }
    try:
        ok, issues, _merged = pipeline.layer4_validate(header, fiscal_for_validation)
    except Exception:
        return
    if hasattr(pipeline, "multi_invoice_issue") and not ok:
        issue, numbers = pipeline.multi_invoice_issue(all_text)
        if issue:
            issues = list(issues) + [issue]
            data["invoice_numbers"] = numbers
    data["validation_ok"] = bool(ok)
    data["validation_issues"] = list(issues)
    data["_ok"] = bool(ok)
    data["_issues"] = list(issues)
    data["partner_vat"] = data.get("vat", "")


# ---------------------------------------------------------------------------
# API principal
# ---------------------------------------------------------------------------
def extract_invoice_rapidocr(
    pdf_data: bytes,
    dpi: int = 170,
    max_pages: int = 10,
    known_vendors: Optional[dict[str, dict[str, str]]] = None,
    company_vats: Optional[list[str]] = None,
) -> dict[str, Any]:
    """Pipeline completo: PDF -> RapidOCR -> parser posicional -> reglas."""
    _load_known_vendors(known_vendors)
    try:
        engine = _get_engine()
    except RuntimeError as exc:
        return {"isError": True, "content": str(exc)}

    pages = _pdf_to_images(pdf_data, dpi=dpi, max_pages=max_pages)
    if pages.get("isError"):
        return pages

    page_dets = []
    page_texts = []
    for image_bytes, image_path in pages["images"]:
        dets = []
        try:
            # El path del tempdir ya no existe al salir de _pdf_to_images:
            # escribir los bytes a un archivo propio con nombre único.
            import uuid

            tmp_img = os.path.join(tempfile.gettempdir(), f"ocr_rapid_{uuid.uuid4().hex}.jpg")
            with open(tmp_img, "wb") as f:
                f.write(image_bytes)
            try:
                dets = _run_engine(engine, tmp_img) or []
            finally:
                if os.path.exists(tmp_img):
                    os.unlink(tmp_img)
        except Exception as exc:
            log(f"RapidOCR error en página: {exc}")
        page_dets.append(list(dets))
        page_texts.append("\n".join(text for _box, text, _conf in dets))

    if not any(t.strip() for t in page_texts):
        return {"isError": True, "content": "RapidOCR no encontró texto en el documento"}

    try:
        import pipeline as _pipeline

        groups = _pipeline.split_invoice_pages(page_texts)
    except ImportError:
        groups = [list(range(len(page_texts)))]

    def build_one(group):
        dets = [d for i in group for d in page_dets[i]]
        text = "\n".join(page_texts[i] for i in group)
        data_one = parse_invoice(dets, text)
        data_one = apply_business_rules(data_one, raw_text=text, company_vats=company_vats)
        _apply_fiscal_block(data_one, text)
        return data_one, text

    built = [build_one(group) for group in groups]
    data, all_text = built[0]
    if len(built) > 1:
        # Cada trozo es una factura con su numero y sus totales: se devuelven
        # todas para que el intake cree una factura por cada una.
        data["invoices"] = [one for one, _text in built]
        data["invoice_count"] = len(built)
    raw_text = "\n".join(text for _data, text in built)

    return {
        "success": True,
        "ocr_engine": "rapidocr",
        "invoice_data": data,
        "raw_text": raw_text,
    }


if __name__ == "__main__":
    # Test manual: python3 rapidocr_extractor.py /path/to/file.pdf
    import sys as _sys

    if len(_sys.argv) < 2:
        print("Uso: rapidocr_extractor.py <pdf> [--vendors vendors.json]")
        _sys.exit(1)
    with open(_sys.argv[1], "rb") as f:
        pdf = f.read()
    res = extract_invoice_rapidocr(pdf)
    print(json.dumps(res, indent=2, ensure_ascii=False)[:3000])
