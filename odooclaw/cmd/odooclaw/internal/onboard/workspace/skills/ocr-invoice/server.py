#!/usr/bin/env python3
import base64
import json
import os
import re
import subprocess
import sys
import tempfile
from datetime import date as date_cls, datetime
from typing import Any

import requests


def log(msg: str) -> None:
    sys.stderr.write(f"[ocr-invoice] {msg}\n")
    sys.stderr.flush()


# Expense category proposal (T7 · NRA-5528). A merchant is mapped to a
# suggested ``hr.expense.category`` by keyword; the suggestion is then looked
# up read-only and only applied when the category actually exists in Odoo, so
# the category is never invented. This is a small, editable hint table — the
# client can extend it to match their own categories.
_EXPENSE_CATEGORY_HINTS = (
    (
        ("taxi", "uber", "cabify", "metro", "bus", "autobus", "autobús", "tren",
         "aerea", "aérea", "gasolina", "gasoleo", "gasoleo", "fuel", "parking",
         "aparcamiento", "peaje", "parking"),
        "Transporte",
    ),
    (
        ("restaurant", "pizzeria", "pizarra", "comida", "comer", "cena",
         "desayuno", "cafe", "café", "bar", "burger", "pizza", "tapa", "menu",
         "menú", "coffee"),
        "Alimentación",
    ),
    (
        ("hotel", "hostal", "noche", "room", "hospedaje", "alojamiento", "motel"),
        "Hospedaje",
    ),
    (
        ("telefon", "teléfono", "movil", "mobile", "internet", "wifi", "cloud",
         "datos"),
         "Telefonía",
    ),
)


# Business card fields (T8 · NRA-5529). A card is matched against existing
# contacts read-only (D6) on exactly these keys, so the dedupe never reaches for
# a field the card did not give.
_CONTACT_LOOKUP_FIELDS = (
    "id",
    "name",
    "email",
    "phone",
    "mobile",
    "website",
    "street",
    "vat",
    "company_type",
)

# Deterministic extractors for the fields that have a stable shape. The vision
# layer is the primary reader; these only backfill a field the model left out, so
# they run against the raw OCR text and never invent a value the card did not show.
_EMAIL_RE = re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}")
_PHONE_RE = re.compile(r"(?<!\d)[\d][\d()\-./\s+]{5,}\d(?!\d)")
_WEB_RE = re.compile(r"(?:https?://)?\b(?:www\.)?[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+(?::\d+)?")


def _clean_phone(value):
    if not value or not re.search(r"\d", str(value)):
        return None
    return str(value).strip()


def _find_phone(text, excluded=None):
    """Best-effort landline backfill from raw OCR text. Prefer a number with a
    phone-like length; skip anything that overlaps the email."""
    for match in _PHONE_RE.finditer(text):
        candidate = match.group(0).strip()
        if excluded and excluded in candidate:
            continue
        digits = re.sub(r"\D", "", candidate)
        if 7 <= len(digits) <= 15:
            return candidate
    return None


def _find_web(text, excluded=None):
    """Best-effort website backfill from raw OCR text, skipping emails and anything
    that is really a date or version number."""
    for match in _WEB_RE.finditer(text):
        candidate = match.group(0)
        start = match.start()
        if start > 0 and text[start - 1] == "@":
            continue
        if excluded and excluded in candidate:
            continue
        if "http" not in candidate and ":" not in candidate:
            candidate = "https://" + candidate
        return candidate
    return None


class OdooOCRSkill:
    def __init__(self):
        self.odoo_url = os.environ.get("ODOO_URL", "").rstrip("/")
        self.odoo_db = os.environ.get("ODOO_DB", "")
        self.odoo_user = os.environ.get("ODOO_USERNAME", "")
        self.odoo_pwd = os.environ.get("ODOO_PASSWORD", "")

        self.vision_api_base = os.environ.get(
            "VISION_API_BASE", "https://api.openai.com/v1"
        ).rstrip("/")
        self.vision_model = os.environ.get("VISION_MODEL", "gpt-4o-mini")
        self.openai_api_key = os.environ.get("OPENAI_API_KEY", "")

        self.ocr_api_base = os.environ.get("OCR_API_BASE", "").rstrip("/")
        self.ocr_timeout = float(os.environ.get("OCR_TIMEOUT_SECONDS", "240"))
        self.ocr_max_pages = int(os.environ.get("OCR_MAX_PAGES", "10"))
        self.ocr_image_dpi = int(os.environ.get("OCR_IMAGE_DPI", "170"))

        self.session = None
        self.uid = None
        self.runtime_sender_id = None
        self.runtime_rpc_context: dict[str, Any] = {}

    def _odoo_auth(self):
        if self.session and self.uid:
            return None

        if not all([self.odoo_url, self.odoo_db, self.odoo_user, self.odoo_pwd]):
            return {
                "isError": True,
                "content": "Missing Odoo credentials (ODOO_URL, ODOO_DB, ODOO_USERNAME, ODOO_PASSWORD)",
            }

        self.session = requests.Session()
        # The Odoo module guards /odooclaw/* with a shared secret read from the
        # X-OdooClaw-Token header: without it a delegated call is answered with
        # 401 "invalid token" and the bill is never created. The gateway already
        # ships that secret in ODOOCLAW_REPLY_TOKEN (the odoo-mcp server sends it
        # the same way), so this client must send it too.
        shared_token = os.environ.get("ODOOCLAW_REPLY_TOKEN", "").strip()
        if shared_token:
            self.session.headers["X-OdooClaw-Token"] = shared_token
        payload = {
            "jsonrpc": "2.0",
            "method": "call",
            "id": 1,
            "params": {
                "db": self.odoo_db,
                "login": self.odoo_user,
                "password": self.odoo_pwd,
            },
        }

        try:
            r = self.session.post(
                f"{self.odoo_url}/web/session/authenticate", json=payload, timeout=20
            )
            r.raise_for_status()
            data = r.json()
            if data.get("error"):
                return {
                    "isError": True,
                    "content": f"Odoo auth error: {data['error'].get('message', 'unknown')}",
                }

            self.uid = data.get("result", {}).get("uid")
            if not self.uid:
                return {"isError": True, "content": "Odoo authentication failed"}
            return None
        except Exception as exc:
            return {"isError": True, "content": f"Cannot connect to Odoo: {str(exc)}"}

    def _odoo_call(self, model: str, method: str, args=None, kwargs=None):
        args = args or []
        kwargs = kwargs or {}

        err = self._odoo_auth()
        if err:
            return err

        endpoint = "/web/dataset/call_kw"
        if self.runtime_sender_id is not None:
            endpoint = "/odooclaw/call_kw_as_user"
            # This endpoint takes a FLAT payload: the module reads user_id,
            # model, method, args and kwargs from the top level. Wrapping them
            # in a JSON-RPC envelope (`params`) is answered with
            # 400 "Missing user_id, model, or method".
            payload = {
                "user_id": self.runtime_sender_id,
                "model": model,
                "method": method,
                "args": args,
                "kwargs": kwargs,
            }
            if self.runtime_rpc_context:
                payload["context"] = self.runtime_rpc_context
        else:
            payload = {
                "jsonrpc": "2.0",
                "method": "call",
                "id": 2,
                "params": {
                    "model": model,
                    "method": method,
                    "args": args,
                    "kwargs": kwargs,
                },
            }

        try:
            assert self.session is not None
            r = self.session.post(
                f"{self.odoo_url}{endpoint}", json=payload, timeout=60
            )
            r.raise_for_status()
            data = r.json()
            if data.get("error"):
                msg = data["error"].get("data", {}).get("message") or data["error"].get(
                    "message", "unknown"
                )
                return {"isError": True, "content": f"Odoo error: {msg}"}
            # The delegated endpoint answers {"status": "ok", "result": ...};
            # the JSON-RPC one answers {"result": ...}.
            if data.get("status") == "error":
                return {"isError": True, "content": f"Odoo error: {data.get('reason')}"}
            if "result" in data:
                return {"result": data.get("result")}
            return {"result": None}
        except Exception as exc:
            detail = ""
            response = getattr(exc, "response", None)
            if response is not None:
                try:
                    detail = f" ({response.json().get('reason') or response.text[:200]})"
                except Exception:  # noqa: BLE001 — body is not JSON
                    detail = ""
            return {
                "isError": True,
                "content": f"Odoo RPC error ({model}.{method}): {str(exc)}{detail}",
            }

    def _download_attachment(self, attachment_id: int):
        fields = ["id", "name", "mimetype", "datas"]
        res = self._odoo_call(
            "ir.attachment",
            "read",
            [[attachment_id]],
            {"fields": fields},
        )
        # Read as the message sender first so Odoo ACLs and record rules apply.
        # Loose attachments created by message_post (res_model=False) are not
        # visible through the delegated endpoint, so the service session may
        # read them back only when this sender owns them.
        if self.runtime_sender_id is not None and (
            res.get("isError") or not res.get("result")
        ):
            saved_sender = self.runtime_sender_id
            self.runtime_sender_id = None
            try:
                meta_res = self._odoo_call(
                    "ir.attachment",
                    "read",
                    [[attachment_id]],
                    {"fields": ["id", "res_model", "create_uid"]},
                )
                meta_rows = (
                    [] if meta_res.get("isError") else (meta_res.get("result") or [])
                )
                if not meta_rows:
                    return {
                        "isError": True,
                        "content": f"Attachment {attachment_id} not found",
                    }
                meta = meta_rows[0]
                cuid = meta.get("create_uid")
                owner = cuid[0] if isinstance(cuid, (list, tuple)) and cuid else cuid
                if meta.get("res_model") or self._to_int(owner) != saved_sender:
                    return {
                        "isError": True,
                        "content": f"Attachment {attachment_id} not found",
                    }
                res = self._odoo_call(
                    "ir.attachment",
                    "read",
                    [[attachment_id]],
                    {"fields": fields},
                )
            finally:
                self.runtime_sender_id = saved_sender
        if res.get("isError"):
            return res

        rows = res.get("result") or []
        if not rows:
            return {"isError": True, "content": f"Attachment {attachment_id} not found"}

        row = rows[0]
        b64 = row.get("datas")
        if not b64:
            return {
                "isError": True,
                "content": f"Attachment {attachment_id} has no datas",
            }

        try:
            data = base64.b64decode(b64)
        except Exception:
            return {
                "isError": True,
                "content": f"Attachment {attachment_id} datas cannot be decoded",
            }

        return {
            "attachment_id": attachment_id,
            "name": row.get("name") or f"attachment_{attachment_id}",
            "mimetype": (row.get("mimetype") or "application/octet-stream").lower(),
            "data": data,
        }

    def _to_data_url(self, raw: bytes, mimetype: str) -> str:
        return f"data:{mimetype};base64,{base64.b64encode(raw).decode('utf-8')}"

    # ------------------------------------------------------------------
    # read_document: attachment bytes -> text -> structured block
    # ------------------------------------------------------------------
    def _read_timeout(self) -> int:
        try:
            return int(float(os.environ.get("OCR_READ_TIMEOUT_SECONDS", "120")))
        except (TypeError, ValueError):
            return 120

    def _vision_endpoint(self):
        """Resolve the OCR vision endpoint, pipeline env first, chat env second."""
        base = (
            os.environ.get("OCR_PIPELINE_VISION_URL")
            or os.environ.get("VISION_API_BASE")
            or ""
        ).rstrip("/")
        model = (
            os.environ.get("OCR_PIPELINE_VISION_MODEL")
            or os.environ.get("VISION_MODEL")
            or ""
        )
        key = os.environ.get("OCR_PIPELINE_VISION_KEY") or self.openai_api_key or ""
        return base, model, key

    def _vision_ocr_text(self, image_bytes, mimetype="image/png"):
        """Image bytes -> text, through any OpenAI-compatible vision model.

        Kept separate from ``_call_vision``: that one asks a small model for a
        JSON invoice and throws the text away, which is useless when the
        document is not an invoice. Here the text is the product.
        """
        base, model, key = self._vision_endpoint()
        if not base or not model:
            raise RuntimeError(
                "no vision endpoint configured "
                "(OCR_PIPELINE_VISION_URL/OCR_PIPELINE_VISION_MODEL or VISION_API_BASE/VISION_MODEL)"
            )

        from pipeline import VISION_PROMPT

        payload = {
            "model": model,
            "messages": [
                {
                    "role": "user",
                    "content": [
                        {
                            "type": "image_url",
                            "image_url": {"url": self._to_data_url(image_bytes, mimetype)},
                        },
                        {"type": "text", "text": VISION_PROMPT},
                    ],
                }
            ],
            "temperature": 0,
            "max_tokens": 2048,
            "chat_template_kwargs": {"enable_thinking": False},
        }
        headers = {"Content-Type": "application/json"}
        if key:
            headers["Authorization"] = f"Bearer {key}"

        response = requests.post(
            f"{base}/chat/completions",
            json=payload,
            headers=headers,
            timeout=self._read_timeout(),
        )
        response.raise_for_status()
        message = response.json().get("choices", [{}])[0].get("message", {})
        return message.get("content") or message.get("reasoning_content") or ""

    def _pipeline_runner(self):
        """Return ``text -> structured block`` running the 4-layer pipeline.

        Configured from the environment at call time so one container image can
        point at any OpenAI-compatible pair of endpoints.
        """
        timeout = self._read_timeout()

        def run(text):
            from pipeline import OCRConfig, run_pipeline_from_text

            cfg = OCRConfig(
                vision_base_url=os.environ.get(
                    "OCR_PIPELINE_VISION_URL", "http://127.0.0.1:8093/v1"
                ),
                vision_model=os.environ.get("OCR_PIPELINE_VISION_MODEL", "odooclaw-vision"),
                vision_api_key=os.environ.get("OCR_PIPELINE_VISION_KEY", ""),
                llm_base_url=os.environ.get("OCR_PIPELINE_LLM_URL", "http://127.0.0.1:8000/v1"),
                llm_model=os.environ.get(
                    "OCR_PIPELINE_LLM_MODEL", "LFM2.5-1.2B-Instruct-MLX-4bit"
                ),
                llm_api_key=os.environ.get("OCR_PIPELINE_LLM_KEY", ""),
                ocr_timeout=timeout,
                llm_timeout=timeout,
            )
            return run_pipeline_from_text(text, cfg)

        return run

    def read_document(
        self,
        attachment_id: int,
        sender_id=None,
        max_pages=None,
        include_text: bool = True,
        company_id=None,
        allowed_company_ids=None,
    ):
        """Download an attachment and return its text plus invoice fields.

        The whole sequence the caller used to script by hand, in one call:
        decode ``ir.attachment.datas``, write a scratch file, read the PDF text
        layer (or OCR the rendered pages), run the 4-layer pipeline, delete the
        scratch file. The numeric fields come from the deterministic parser;
        the model only interprets the header.
        """
        self.runtime_sender_id = self._to_int(sender_id)
        self.runtime_rpc_context = self._build_rpc_context(
            company_id=company_id, allowed_company_ids=allowed_company_ids
        )

        attachment = self._download_attachment(attachment_id)
        if attachment.get("isError"):
            return attachment

        try:
            from document_reader import DocumentReaderError, read_document_bytes
        except ImportError as exc:  # pragma: no cover - deployment guard
            return {
                "isError": True,
                "content": f"document_reader.py must sit next to the MCP server: {exc}",
            }

        max_pages_value = self.ocr_max_pages
        if max_pages is not None:
            requested = self._to_int(max_pages)
            if requested and 1 <= requested <= 20:
                max_pages_value = requested

        workdir = os.environ.get("OCR_READ_WORKDIR") or None
        if workdir and not os.path.isdir(workdir):
            workdir = None

        try:
            payload = read_document_bytes(
                attachment["data"],
                filename=attachment["name"],
                mimetype=attachment["mimetype"],
                attachment_id=attachment_id,
                max_pages=max_pages_value,
                dpi=self.ocr_image_dpi,
                ocr_image=self._vision_ocr_text,
                pipeline_runner=self._pipeline_runner(),
                timeout=self._read_timeout(),
                workdir=workdir,
            )
        except DocumentReaderError as exc:
            return {"isError": True, "content": str(exc)}

        if not include_text:
            payload.pop("text", None)
            payload.pop("text_truncated", None)

        return {"content": json.dumps(payload, ensure_ascii=False)}

    def _extract_first_json(self, text: str):
        if not text:
            raise ValueError("Empty model response")

        cleaned = text.replace("```json", "").replace("```", "").strip()
        try:
            return json.loads(cleaned)
        except Exception:
            pass

        m = re.search(r"\{.*\}", cleaned, re.DOTALL)
        if m:
            candidate = m.group(0)
            for end in range(len(candidate), 0, -1):
                if candidate[end - 1] not in ("}", "]"):
                    continue
                try:
                    return json.loads(candidate[:end])
                except Exception:
                    continue

        raise ValueError("No valid JSON found in model response")

    def _pdf_to_images(self, pdf_data: bytes):
        out = []
        with tempfile.TemporaryDirectory(prefix="ocr_invoice_") as workdir:
            pdf_path = os.path.join(workdir, "invoice.pdf")
            with open(pdf_path, "wb") as f:
                f.write(pdf_data)

            prefix = os.path.join(workdir, "page")
            bin_path = (
                "/opt/homebrew/bin/pdftoppm"
                if os.path.exists("/opt/homebrew/bin/pdftoppm")
                else "pdftoppm"
            )
            cmd = [bin_path, "-jpeg", "-r", str(self.ocr_image_dpi), pdf_path, prefix]

            try:
                subprocess.run(
                    cmd, check=True, capture_output=True, text=True, timeout=120
                )
            except FileNotFoundError:
                return {
                    "isError": True,
                    "content": "PDF OCR requires pdftoppm (poppler). Install poppler or configure OCR_API_BASE.",
                }
            except subprocess.CalledProcessError as exc:
                return {
                    "isError": True,
                    "content": f"PDF conversion failed: {exc.stderr}",
                }

            names = sorted(
                [
                    n
                    for n in os.listdir(workdir)
                    if n.startswith("page-") and n.endswith(".jpg")
                ]
            )
            for name in names[: self.ocr_max_pages]:
                p = os.path.join(workdir, name)
                with open(p, "rb") as imgf:
                    out.append((imgf.read(), "image/jpeg"))

        if not out:
            return {"isError": True, "content": "No pages extracted from PDF"}
        return {"images": out}

    def _call_external_ocr(self, attachment):
        if not self.ocr_api_base:
            return None

        url = f"{self.ocr_api_base}/v1/ocr/invoice"
        headers = {}
        if self.openai_api_key:
            headers["Authorization"] = f"Bearer {self.openai_api_key}"

        try:
            r = requests.post(
                url,
                headers=headers,
                files={
                    "file": (
                        attachment["name"],
                        attachment["data"],
                        attachment["mimetype"],
                    )
                },
                timeout=self.ocr_timeout,
            )
            r.raise_for_status()
            body = r.json()
            if (
                isinstance(body, dict)
                and "invoice_data" in body
                and isinstance(body["invoice_data"], dict)
            ):
                return body["invoice_data"]
            if isinstance(body, dict):
                return body
            return {"isError": True, "content": "Invalid JSON from OCR_API_BASE"}
        except Exception as exc:
            return {"isError": True, "content": f"External OCR call failed: {str(exc)}"}

    def _call_vision(self, attachment):
        # IMPORTANTE: para modelos locales pequeños (450M), el prompt NO puede
        # incluir el schema JSON inline — el modelo regurgita la plantilla vacia.
        # El normalizador (_normalize_invoice) mapea los campos alternativos.
        prompt = (
            "Extract invoice data as JSON only. "
            "Return JSON with vendor_name, invoice_number, date, total, tax."
        )

        content: list[dict[str, Any]] = []

        mime = attachment["mimetype"]
        if "pdf" in mime or attachment["name"].lower().endswith(".pdf"):
            pages = self._pdf_to_images(attachment["data"])
            if pages.get("isError"):
                return pages
            for image_bytes, image_mime in pages["images"]:
                content.append(
                    {
                        "type": "image_url",
                        "image_url": {
                            "url": self._to_data_url(image_bytes, image_mime)
                        },
                    }
                )
        else:
            content.append(
                {
                    "type": "image_url",
                    "image_url": {"url": self._to_data_url(attachment["data"], mime)},
                }
            )

        # IMPORTANTE: la imagen SIEMPRE primero; el texto de instrucciones al final.
        # Verificado en N100 (2026-08-07): con texto primero el 450M regurgita basura.
        content.append({"type": "text", "text": prompt})

        payload = {
            "model": self.vision_model,
            "messages": [
                {
                    "role": "system",
                    "content": "You are a strict OCR extractor. Return only valid JSON.",
                },
                {"role": "user", "content": content},
            ],
            "temperature": 0,
            "max_tokens": 150,
        }

        headers = {"Content-Type": "application/json"}
        if self.openai_api_key:
            headers["Authorization"] = f"Bearer {self.openai_api_key}"

        # El 450M es no-determinista en CPU: a veces entra en bucle de repeticion.
        # 3 intentos con el mismo prompt (temp 0.0) resuelve la mayoria.
        last_exc = None
        for _attempt in range(3):
          try:
            r = requests.post(
                f"{self.vision_api_base}/chat/completions",
                json=payload,
                headers=headers,
                timeout=self.ocr_timeout,
            )
            r.raise_for_status()
            body = r.json()
            text = body.get("choices", [{}])[0].get("message", {}).get("content", "")
            parsed = self._extract_first_json(text)
            if parsed is not None:
                return {"parsed": parsed, "raw_text": text}
            last_exc = ValueError("No valid JSON found in model response")
          except Exception as exc:
            last_exc = exc
        return {"isError": True, "content": f"Vision extraction failed: {last_exc}"}

    def _norm_date(self, value, default=""):
        import re as _re
        if not value:
            return default
        value = str(value).strip()
        # ya ISO
        if _re.match(r"\d{4}-\d{2}-\d{2}", value):
            return value[:10]
        m = _re.match(r"(\d{1,2})[/.](\d{1,2})[/.](\d{2,4})", value)
        if m:
            a, b, y = m.groups()
            y = "20" + y if len(y) == 2 else y
            # Heuristica: si el primero >12 -> dia/mes (europeo); si el segundo >12 -> mes/dia (US)
            if int(a) > 12:
                d, mo = int(a), int(b)
            elif int(b) > 12:
                mo, d = int(a), int(b)
            else:
                # ambiguo (ambos <=12): asumir mes/dia (US, comun en facturas inglesas)
                mo, d = int(a), int(b)
            return f"{int(y):04d}-{mo:02d}-{d:02d}"
        # formato largo "May 7th, 2025" etc -> best effort
        from datetime import datetime
        for fmt in ("%b %d, %Y", "%B %d, %Y", "%d %b %Y", "%d %B %Y"):
            try:
                return datetime.strptime(value, fmt).strftime("%Y-%m-%d")
            except Exception:
                continue
        return default

    def _num(self, value, default=0.0):
        try:
            if isinstance(value, str):
                # limpiar simbolos de moneda y separadores europeos (1.234,56 -> 1234.56)
                value = (
                    value.replace("€", "").replace("EUR", "")
                    .replace("$", "").replace("GBP", "").replace("USD", "")
                    .replace(" ", "").replace("\u00a0", "")
                )
                if "," in value and "." in value:
                    # formato europeo 1.234,56
                    if value.rfind(",") > value.rfind("."):
                        value = value.replace(".", "").replace(",", ".")
                elif "," in value:
                    value = value.replace(",", ".")
            return float(value)
        except Exception:
            return float(default)

    def _to_int(self, value):
        try:
            return int(value)
        except Exception:
            return None

    def _build_rpc_context(self, company_id=None, allowed_company_ids=None):
        out = {}
        cid = self._to_int(company_id)
        if cid is not None:
            out["company_id"] = cid

        allowed = allowed_company_ids
        if isinstance(allowed, str):
            try:
                allowed = json.loads(allowed)
            except Exception:
                allowed = [x.strip() for x in allowed.split(",") if x.strip()]

        if isinstance(allowed, list):
            clean = []
            for item in allowed:
                iv = self._to_int(item)
                if iv is not None:
                    clean.append(iv)
            if clean:
                out["allowed_company_ids"] = clean

        return out

    def _normalize_invoice(self, data):
        lines = data.get("invoice_line_ids") or data.get("lines") or []
        normalized_lines = []
        for line in lines:
            if not isinstance(line, dict):
                continue
            normalized_lines.append(
                {
                    "name": str(
                        line.get("name") or line.get("description") or "Item"
                    ).strip()
                    or "Item",
                    "quantity": self._num(line.get("quantity"), 1),
                    "price_unit": self._num(
                        line.get("price_unit") or line.get("unit_price"), 0
                    ),
                    "tax_percentage": self._num(
                        line.get("tax_percentage") or line.get("tax_rate"), 0
                    ),
                }
            )

        if not normalized_lines:
            normalized_lines = [
                {"name": "Item", "quantity": 1, "price_unit": 0, "tax_percentage": 0}
            ]

        result = {
            "partner_name": str(
                data.get("partner_name") or data.get("vendor_name") or ""
            ).strip(),
            "partner_vat": str(
                data.get("partner_vat") or data.get("vendor_vat") or ""
            ).strip(),
            "customer_name": str(data.get("customer_name") or "").strip(),
            "customer_vat": str(data.get("customer_vat") or "").strip(),
            "invoice_date": self._norm_date(data.get("invoice_date") or data.get("date") or ""),
            "invoice_date_due": self._norm_date(
                data.get("invoice_date_due") or data.get("due_date") or ""
            ),
            "ref": str(data.get("ref") or data.get("invoice_number") or "").strip(),
            "currency": str(data.get("currency") or "EUR").strip() or "EUR",
            "amount_untaxed": self._num(
                data.get("amount_untaxed") or data.get("subtotal"), 0
            ),
            "amount_tax": self._num(
                data.get("amount_tax") or data.get("tax_amount")
                or data.get("tax"), 0
            ),
            "amount_total": self._num(
                data.get("amount_total") or data.get("total_amount")
                or data.get("total"), 0
            ),
            "notes": str(data.get("notes") or "").strip(),
            "invoice_line_ids": normalized_lines,
            "validation_ok": bool(data.get("validation_ok", False)),
            "validation_issues": data.get("validation_issues") or [],
        }
        # An unread field is absent, not an empty string: keep the same contract
        # as the read_document block so every tool agrees on "not read".
        return {k: v for k, v in result.items() if v not in (None, "")}

    def _find_currency_id(self, currency_name):
        if not currency_name:
            return None
        res = self._odoo_call(
            "res.currency",
            "search_read",
            [[["name", "ilike", currency_name]]],
            {"fields": ["id", "name"], "limit": 1},
        )
        if res.get("isError"):
            return None
        rows = res.get("result") or []
        return rows[0]["id"] if rows else None

    def _find_or_create_partner(self, partner_name, vat):
        if vat:
            res = self._odoo_call(
                "res.partner",
                "search_read",
                [[["vat", "=", vat]]],
                {"fields": ["id"], "limit": 1},
            )
            if not res.get("isError") and res.get("result"):
                return {"partner_id": res["result"][0]["id"]}

        if partner_name:
            res = self._odoo_call(
                "res.partner",
                "search_read",
                [[["name", "ilike", partner_name]]],
                {"fields": ["id"], "limit": 1},
            )
            if not res.get("isError") and res.get("result"):
                return {"partner_id": res["result"][0]["id"]}

        create_res = self._odoo_call(
            "res.partner",
            "create",
            [
                {
                    "name": partner_name or "Proveedor OCR",
                    "is_company": True,
                    "company_type": "company",
                    "supplier_rank": 1,
                    "vat": vat or False,
                }
            ],
            {},
        )
        if create_res.get("isError"):
            return create_res
        return {"partner_id": create_res.get("result")}

    def _get_default_expense_account(self):
        for domain in (
            [["account_type", "in", ["expense", "expense_direct_cost"]]],
            [["code", "=like", "6%"]],
        ):
            res = self._odoo_call(
                "account.account",
                "search_read",
                [domain],
                {"fields": ["id"], "limit": 1},
            )
            if not res.get("isError") and res.get("result"):
                return res["result"][0]["id"]
        return None

    def _find_purchase_tax(self, pct):
        if pct is None:
            return None
        res = self._odoo_call(
            "account.tax",
            "search_read",
            [[["type_tax_use", "=", "purchase"], ["amount", "=", float(pct)]]],
            {"fields": ["id"], "limit": 1},
        )
        if not res.get("isError") and res.get("result"):
            return res["result"][0]["id"]
        return None

    def _attach_original_file(self, record_model, record_id, attachment):
        datas_b64 = base64.b64encode(attachment["data"]).decode("utf-8")
        name = attachment["name"] or f"attachment_{record_id}.pdf"
        create_res = self._odoo_call(
            "ir.attachment",
            "create",
            [
                {
                    "name": name,
                    "type": "binary",
                    "datas": datas_b64,
                    "res_model": record_model,
                    "res_id": record_id,
                    "mimetype": attachment.get("mimetype")
                    or "application/octet-stream",
                }
            ],
            {},
        )
        if create_res.get("isError"):
            return create_res

        attach_id = create_res.get("result")
        if attach_id:
            post_res = self._odoo_call(
                record_model,
                "message_post",
                [[record_id]],
                {
                    "body": "Original document attached by OCR.",
                    "attachment_ids": [[4, attach_id]],
                    "message_type": "comment",
                },
            )
            if post_res.get("isError"):
                log(
                    f"Warning: attachment created but chatter post failed: {post_res.get('content')}"
                )

        return create_res

    @staticmethod
    def _has_usable_amounts(invoice_data):
        """True when the extraction carries a number a human could book.

        ``_normalize_invoice`` fabricates a single 0.00 line when it has none so
        the RPC never receives an empty list; that placeholder must not be read
        as real content, hence the check on the amounts as well as the lines.
        """
        if invoice_data.get("amount_total") or invoice_data.get("amount_untaxed"):
            return True
        for line in invoice_data.get("invoice_line_ids") or []:
            if line.get("price_unit") or line.get("price_subtotal"):
                return True
        return False

    def _create_vendor_bill(self, invoice_data, attachment):
        partner_res = self._find_or_create_partner(
            invoice_data.get("partner_name"), invoice_data.get("partner_vat")
        )
        if partner_res.get("isError"):
            return partner_res
        partner_id = partner_res["partner_id"]
        account_id = self._get_default_expense_account()

        line_cmds = []
        for line in invoice_data.get("invoice_line_ids", []):
            line_vals = {
                "name": line.get("name") or "Item",
                "quantity": self._num(line.get("quantity"), 1),
                "price_unit": self._num(line.get("price_unit"), 0),
            }
            if account_id:
                line_vals["account_id"] = account_id
            tax_id = self._find_purchase_tax(line.get("tax_percentage"))
            if tax_id:
                line_vals["tax_ids"] = [[6, 0, [tax_id]]]
            line_cmds.append([0, 0, line_vals])

        if not line_cmds:
            line_cmds = [[0, 0, {"name": "Item", "quantity": 1, "price_unit": 0}]]

        move_vals = {
            "move_type": "in_invoice",
            "partner_id": partner_id,
            "invoice_date": invoice_data.get("invoice_date")
            or datetime.utcnow().strftime("%Y-%m-%d"),
            "invoice_date_due": invoice_data.get("invoice_date_due") or False,
            "ref": invoice_data.get("ref") or "OCR",
            "invoice_line_ids": line_cmds,
        }

        currency_id = self._find_currency_id(invoice_data.get("currency"))
        if currency_id:
            move_vals["currency_id"] = currency_id

        create_res = self._odoo_call("account.move", "create", [move_vals], {})
        if create_res.get("isError"):
            return create_res

        move_id = create_res.get("result")
        attach_res = self._attach_original_file("account.move", move_id, attachment)
        if attach_res.get("isError"):
            return {
                "isError": True,
                "content": (
                    f"Vendor bill {move_id} was created, but attaching the original document failed: "
                    f"{attach_res.get('content')}"
                ),
            }

        return {
            "move_id": move_id,
            "partner_id": partner_id,
            "attachment_linked": not attach_res.get("isError"),
        }

    def _report_intake_outcome(
        self,
        attachment_id,
        *,
        created_model=None,
        created_res_id=None,
        reason=None,
    ):
        """Record where the document went in the document-intake queue (T6).

        The intake model (``odooclaw.document.intake``, T3) declares each
        arriving document and exposes a write-back door (``mark_created`` /
        ``mark_review``). Reporting here is what makes criterion 2 true end to
        end: a refused document waits in the review queue with the reason, and a
        created bill points at the ``account.move``. Without it the queue stays
        empty and the document's fate is only ever the chat reply.

        It runs as admin (the queue is infrastructure, not a user action) and
        never fails the operation: if the intake row is absent (the addon not
        installed, or the document was never declared) the outcome is already
        delivered to the user, so a silent no-op is the right behaviour.
        """
        saved_sender = self.runtime_sender_id
        saved_context = self.runtime_rpc_context
        self.runtime_sender_id = None
        self.runtime_rpc_context = None
        try:
            res = self._odoo_call(
                "odooclaw.document.intake",
                "search_read",
                [[["attachment_id", "=", int(attachment_id)]]],
                {},
            )
            if res.get("isError"):
                return
            records = res.get("result") or []
            if not records:
                return
            # Respect the gate (D7): a document the customer switched off never
            # enters the pipeline, so it must not be reported as created.
            if records[0].get("state") == "disabled":
                return
            intake_id = records[0].get("id")
            if created_model:
                self._odoo_call(
                    "odooclaw.document.intake",
                    "mark_created",
                    [intake_id],
                    {
                        "created_model": created_model,
                        "created_res_id": int(created_res_id),
                    },
                )
            elif reason:
                self._odoo_call(
                    "odooclaw.document.intake",
                    "mark_review",
                    [intake_id],
                    {"reason": reason},
                )
        except Exception:  # noqa: BLE001 — the outcome is already delivered
            pass
        finally:
            self.runtime_sender_id = saved_sender
            self.runtime_rpc_context = saved_context

    # ------------------------------------------------------------------ #
    # Business card -> contact proposal (T8 · NRA-5529)
    #
    # D4: a card never creates or overwrites a contact. The tool extracts the
    # fields really read, matches them read-only against existing contacts, and
    # returns a PROPOSAL (create new, or enrich the matched one). The intake
    # queue is still told where the document went (review, awaiting confirmation).
    # ------------------------------------------------------------------ #

    def _call_vision_contact(self, attachment):
        """Vision extractor for a business card (image or PDF). Same small-model
        discipline as ``_call_vision``: image first, prompt last, temp 0, a few
        retries. The prompt lists the field names only — the normalizer maps the
        model's wording, so the model never has to emit a JSON schema inline."""
        prompt = (
            "You are a strict business card extractor. Return ONLY valid JSON, no "
            "markdown, no explanations. Extract only the fields actually present on "
            "the card: name, company, position, email, phone, mobile, web, address, "
            "vat. Omit any field you cannot read."
        )

        content: list[dict[str, Any]] = []
        mime = attachment["mimetype"]
        if "pdf" in mime or attachment["name"].lower().endswith(".pdf"):
            pages = self._pdf_to_images(attachment["data"])
            if pages.get("isError"):
                return pages
            for image_bytes, image_mime in pages["images"]:
                content.append(
                    {
                        "type": "image_url",
                        "image_url": {
                            "url": self._to_data_url(image_bytes, image_mime)
                        },
                    }
                )
        else:
            content.append(
                {
                    "type": "image_url",
                    "image_url": {"url": self._to_data_url(attachment["data"], mime)},
                }
            )

        # Image first, instructions last (N100 finding: text-first regurgitates).
        content.append({"type": "text", "text": prompt})

        payload = {
            "model": self.vision_model,
            "messages": [
                {
                    "role": "system",
                    "content": "You are a strict OCR extractor. Return only valid JSON.",
                },
                {"role": "user", "content": content},
            ],
            "temperature": 0,
            "max_tokens": 300,
        }

        headers = {"Content-Type": "application/json"}
        if self.openai_api_key:
            headers["Authorization"] = f"Bearer {self.openai_api_key}"

        last_exc = None
        for _attempt in range(3):
            try:
                r = requests.post(
                    f"{self.vision_api_base}/chat/completions",
                    json=payload,
                    headers=headers,
                    timeout=self.ocr_timeout,
                )
                r.raise_for_status()
                body = r.json()
                text = body.get("choices", [{}])[0].get("message", {}).get("content", "")
                parsed = self._extract_first_json(text)
                if parsed is not None:
                    return {"parsed": parsed, "raw_text": text}
                last_exc = ValueError("No valid JSON found in model response")
            except Exception as exc:
                last_exc = exc
        return {"isError": True, "content": f"Card extraction failed: {last_exc}"}

    def _normalize_contact(self, raw, raw_text=None):
        """Raw model output -> the fields actually read, cleaned and validated.

        Follows the same 'an unread field is absent, not empty' contract as
        ``_normalize_invoice`` (T4): a field the card did not give never appears,
        so every tool agrees on what was and was not read. Email/phone/web are
        backfilled from the raw OCR text when the model left them out, then
        validated so a stray token is never mistaken for a real value.
        """
        text = raw_text or ""
        fields: dict[str, str] = {}

        def pick(*keys):
            for key in keys:
                value = raw.get(key)
                if value and str(value).strip():
                    return str(value).strip()
            return None

        name = pick("name", "full_name", "contact_name", "person", "fullname")
        if name:
            fields["name"] = name
        company = pick("company", "company_name", "organization", "business", "department")
        if company:
            fields["company"] = company
        position = pick("position", "title", "role", "job_title", "job")
        if position:
            fields["position"] = position

        email = (pick("email") or "").strip().lower()
        if not email and _EMAIL_RE.search(text):
            email = _EMAIL_RE.search(text).group(0).lower()
        if email and _EMAIL_RE.fullmatch(email):
            fields["email"] = email

        phone = _clean_phone(pick("phone", "telephone", "fixed", "office"))
        if not phone and text:
            phone = _find_phone(text, excluded=email)
        if phone:
            fields["phone"] = phone

        mobile = _clean_phone(pick("mobile", "cell", "movil", "cellphone", "cell_phone"))
        if mobile:
            fields["mobile"] = mobile

        web = pick("web", "website", "url", "homepage")
        if not web and text:
            web = _find_web(text, excluded=email)
        if web:
            fields["web"] = web

        address = pick("address", "addr", "address1", "address_line", "city")
        if address:
            fields["address"] = address

        vat = pick("vat", "nif", "cif", "tax_id")
        if vat:
            fields["vat"] = re.sub(r"\s+", "", vat).upper()

        return fields

    def _dedupe_contact(self, normalized):
        """Match a parsed card against existing contacts, read-only (D6), in the
        mandated order: NIF, then email, then name + company. Returns the matching
        partner record, or None. Never creates anything."""
        domain_fields = {"fields": list(_CONTACT_LOOKUP_FIELDS), "limit": 1}

        vat = normalized.get("vat")
        if vat:
            res = self._odoo_call(
                "res.partner",
                "search_read",
                [[["vat", "=", vat]]],
                domain_fields,
            )
            if not res.get("isError") and res.get("result"):
                return res["result"][0]

        email = normalized.get("email")
        if email:
            res = self._odoo_call(
                "res.partner",
                "search_read",
                [[["email", "=", email]]],
                domain_fields,
            )
            if not res.get("isError") and res.get("result"):
                return res["result"][0]

        name = normalized.get("name")
        company = normalized.get("company")
        if name and company:
            res = self._odoo_call(
                "res.partner",
                "search_read",
                [[["name", "ilike", name], "and", ["company", "ilike", company]]],
                domain_fields,
            )
            if not res.get("isError") and res.get("result"):
                return res["result"][0]
        elif name:
            res = self._odoo_call(
                "res.partner",
                "search_read",
                [[["name", "ilike", name]]],
                domain_fields,
            )
            if not res.get("isError") and res.get("result"):
                return res["result"][0]

        return None

    def _fields_missing_on(self, normalized, match):
        """Of the fields the card read, which does the existing contact lack? A
        hint for the human, not a write."""
        mapping = {
            "name": "name",
            "company": "name",
            "position": "job",
            "email": "email",
            "phone": "phone",
            "mobile": "mobile",
            "web": "website",
            "address": "street",
            "vat": "vat",
        }
        missing: dict[str, str] = {}
        for field, partner_field in mapping.items():
            if field in normalized and not match.get(partner_field):
                missing[field] = normalized[field]
        return missing

    def _build_contact_proposal(self, normalized, match):
        """Shape the outcome the chat can show: create a new contact, or enrich the
        one that already matches. Nothing is written either way (D4)."""
        if match:
            fields_to_add = self._fields_missing_on(normalized, match)
            added = ", ".join(sorted(fields_to_add)) if fields_to_add else "no new field"
            message = (
                f"Business card for '{normalized.get('name') or 'unknown'}' matches an "
                f"existing contact (partner {match.get('id')}: '{match.get('name')}'). "
                f"Per D4 no duplicate is created. Proposal to ENRICH that contact with "
                f"{added}."
            )
            return {
                "status": "enrich_existing",
                "existing_partner_id": match.get("id"),
                "existing_name": match.get("name"),
                "fields_to_add": fields_to_add,
                "contact": normalized,
                "message": message,
            }

        read_fields = ", ".join(sorted(normalized)) or "none"
        message = (
            f"No existing contact matched the card for "
            f"'{normalized.get('name') or 'unknown'}'. Per D4 nothing is created. "
            f"Proposal to CREATE a new contact with these fields: {read_fields}."
        )
        return {
            "status": "create_new",
            "existing_partner_id": None,
            "existing_name": None,
            "fields_to_add": None,
            "contact": normalized,
            "message": message,
        }

    def extract_and_propose_contact(
        self,
        attachment_id: int,
        dry_run: bool = False,
        sender_id=None,
        company_id=None,
        allowed_company_ids=None,
    ):
        """Extract a business card and return a proposal (T8).

        The only thing this tool touches in Odoo is a read-only dedupe against
        existing contacts (D6) and the intake write-back. It never creates or
        writes a contact: a matched card proposes to enrich, an unmatched card
        proposes to create, and an unreadable card waits in review with the reason
        (the same fail-closed gate T6/T7 apply to the other documents).
        """
        self.runtime_sender_id = self._to_int(sender_id)
        self.runtime_rpc_context = self._build_rpc_context(
            company_id=company_id, allowed_company_ids=allowed_company_ids
        )
        attachment = self._download_attachment(attachment_id)
        if attachment.get("isError"):
            # A document that never arrived still has a known fate: it waits in
            # review with the reason instead of vanishing from the queue.
            self._report_intake_outcome(
                attachment_id,
                reason=f"Original file could not be downloaded: {attachment.get('content')}",
            )
            return attachment

        vision_res = self._call_vision_contact(attachment)
        if vision_res.get("isError"):
            self._report_intake_outcome(
                attachment_id,
                reason=f"Business card could not be read: {vision_res.get('content')}",
            )
            return vision_res

        raw = vision_res.get("parsed") or {}
        contact = self._normalize_contact(raw, vision_res.get("raw_text") or "")

        # Hard gate: a card with nothing readable is not a contact we can propose.
        if not contact:
            self._report_intake_outcome(
                attachment_id,
                reason="No readable fields could be extracted from the business card",
            )
            return {
                "isError": True,
                "content": (
                    "The business card gave no readable fields (name, email, phone, ...). "
                    f"Nothing was proposed (ref={attachment_id}). Send a clearer photo and retry."
                ),
            }

        match = self._dedupe_contact(contact)
        proposal = self._build_contact_proposal(contact, match)
        proposal = {"success": True, "dry_run": dry_run, **proposal}

        if not dry_run:
            # The document became a proposal awaiting human confirmation (D4): it
            # waits in the review queue, truthful, instead of a fabricated create.
            self._report_intake_outcome(attachment_id, reason=proposal["message"])

        return {"content": json.dumps(proposal, ensure_ascii=False)}

    def _normalize_expense(self, data):
        return {
            "merchant": str(data.get("merchant") or "").strip(),
            "description": str(data.get("description") or "").strip(),
            "expense_date": str(data.get("expense_date") or "").strip(),
            "total_amount": self._num(data.get("total_amount"), 0),
            "currency": str(data.get("currency") or "EUR").strip() or "EUR",
            "notes": str(data.get("notes") or "").strip(),
        }

    def _expense_data_from_intake(self, invoice_data):
        """Project the pipeline's invoice-oriented intake output onto the fields
        an expense actually needs: merchant, date, total and currency."""
        return {
            "merchant": str(invoice_data.get("partner_name") or "").strip(),
            "description": str(invoice_data.get("notes") or "").strip(),
            "expense_date": str(invoice_data.get("invoice_date") or "").strip(),
            "total_amount": self._num(invoice_data.get("amount_total"), 0),
            "currency": str(invoice_data.get("currency") or "EUR").strip() or "EUR",
            "notes": str(invoice_data.get("notes") or "").strip(),
        }

    def _propose_category_name(self, merchant):
        """Map a merchant to a suggested expense category by keyword."""
        merchant = (merchant or "").lower()
        for keywords, category in _EXPENSE_CATEGORY_HINTS:
            if any(keyword in merchant for keyword in keywords):
                return category
        return None

    def _resolve_proposed_category(self, merchant):
        """Propose an ``hr.expense.category`` from the merchant and resolve it
        read-only (D6).

        Returns the category id when a keyword of the merchant maps to a
        category that actually exists in Odoo, otherwise None. The category is
        never invented: if the merchant was not read, no keyword matches, or the
        mapped category does not exist, the field is left empty for a human to
        assign. A document the total gate already accepted is legible, so a
        keyword match on its merchant is a trustworthy proposal.
        """
        proposed = self._propose_category_name(merchant or "")
        if not proposed:
            return None
        res = self._odoo_call(
            "hr.expense.category",
            "search_read",
            [[["name", "=", proposed]]],
            {"fields": ["id"], "limit": 1},
        )
        if res.get("isError"):
            return None
        rows = res.get("result") or []
        return rows[0].get("id") if rows else None

    def _resolve_employee_for_expense(self, sender_id, explicit_employee_id=None):
        if explicit_employee_id:
            return explicit_employee_id
        if not sender_id:
            return None

        res = self._odoo_call(
            "hr.employee",
            "search_read",
            [[[("user_id", "=", int(sender_id))]]],
            {"fields": ["id"], "limit": 1},
        )
        if res.get("isError"):
            return None
        rows = res.get("result") or []
        if not rows:
            return None
        return rows[0].get("id")

    def _find_default_expense_product(self):
        for domain in (
            [[("can_be_expensed", "=", True)]],
            [[]],
        ):
            res = self._odoo_call(
                "product.product",
                "search_read",
                domain,
                {"fields": ["id", "name"], "limit": 1},
            )
            if not res.get("isError") and res.get("result"):
                return res["result"][0].get("id")
        return None

    def _create_employee_expense(
        self,
        expense_data,
        attachment,
        sender_id=None,
        employee_id=None,
        product_id=None,
        quantity=None,
        unit_amount=None,
        name_override=None,
        category_id=None,
    ):
        fields_res = self._odoo_call("hr.expense", "fields_get", [], {})
        if fields_res.get("isError"):
            return {
                "isError": True,
                "content": "Model hr.expense is not available or not accessible for this user",
            }

        fields = fields_res.get("result") or {}
        resolved_employee_id = self._resolve_employee_for_expense(
            sender_id, employee_id
        )
        if "employee_id" in fields and not resolved_employee_id:
            return {
                "isError": True,
                "content": "Could not resolve employee_id for expense creation",
            }

        resolved_product_id = product_id
        if "product_id" in fields and not resolved_product_id:
            resolved_product_id = self._find_default_expense_product()

        if "product_id" in fields and not resolved_product_id:
            return {
                "isError": True,
                "content": "Could not resolve product_id for hr.expense creation",
            }

        description = name_override or (
            expense_data.get("description")
            or expense_data.get("merchant")
            or "OCR Expense"
        )
        resolved_quantity = self._num(quantity, 1.0) if quantity is not None else 1.0
        resolved_unit_amount = (
            self._num(unit_amount, 0.0)
            if unit_amount is not None
            else self._num(expense_data.get("total_amount"), 0)
        )
        total_amount = self._num(expense_data.get("total_amount"), 0)
        if total_amount <= 0:
            total_amount = round(resolved_quantity * resolved_unit_amount, 2)
        expense_date = expense_data.get("expense_date") or date_cls.today().isoformat()

        vals = {}
        if "name" in fields:
            vals["name"] = description
        if "employee_id" in fields and resolved_employee_id:
            vals["employee_id"] = resolved_employee_id
        if "product_id" in fields and resolved_product_id:
            vals["product_id"] = resolved_product_id
        if "date" in fields:
            vals["date"] = expense_date
        if "quantity" in fields:
            vals["quantity"] = resolved_quantity
        if "unit_amount" in fields:
            vals["unit_amount"] = resolved_unit_amount
        if "total_amount" in fields:
            vals["total_amount"] = total_amount
        if "payment_mode" in fields:
            selection = fields.get("payment_mode", {}).get("selection") or []
            allowed = [code for code, _label in selection]
            if "own_account" in allowed:
                vals["payment_mode"] = "own_account"
        if "description" in fields and expense_data.get("notes"):
            vals["description"] = expense_data.get("notes")

        currency_id = self._find_currency_id(expense_data.get("currency"))
        if currency_id and "currency_id" in fields:
            vals["currency_id"] = currency_id

        # The category is a proposal, not an invention: it is only set when the
        # caller resolved an existing ``hr.expense.category`` read-only (D6). A
        # missing category_id leaves the field to Odoo's default (or a human).
        if category_id and "category_id" in fields:
            vals["category_id"] = category_id

        create_res = self._odoo_call("hr.expense", "create", [vals], {})
        if create_res.get("isError"):
            return create_res

        expense_id = create_res.get("result")
        attach_res = self._attach_original_file("hr.expense", expense_id, attachment)
        if attach_res.get("isError"):
            return {
                "isError": True,
                "content": (
                    f"Expense {expense_id} was created, but attaching the original document failed: "
                    f"{attach_res.get('content')}"
                ),
            }

        return {
            "expense_id": expense_id,
            "employee_id": resolved_employee_id,
            "product_id": resolved_product_id,
            "category_id": category_id,
            "attachment_linked": not attach_res.get("isError"),
        }

    def _call_vision_mileage(self, attachment):
        prompt = (
            "You are an OCR extractor for mileage expense documents. "
            "Return ONLY valid JSON, no markdown, no explanations.\n\n"
            "JSON schema:\n"
            "{\n"
            '  "description": "",\n'
            '  "trip_date": "",\n'
            '  "origin": "",\n'
            '  "destination": "",\n'
            '  "distance_km": 0,\n'
            '  "rate_per_km": 0,\n'
            '  "total_amount": 0,\n'
            '  "currency": "EUR",\n'
            '  "notes": ""\n'
            "}\n\n"
            "Rules: trip_date must be YYYY-MM-DD, numbers must be numeric."
        )

        content: list[dict[str, Any]] = [{"type": "text", "text": prompt}]
        mime = attachment["mimetype"]
        if "pdf" in mime or attachment["name"].lower().endswith(".pdf"):
            pages = self._pdf_to_images(attachment["data"])
            if pages.get("isError"):
                return pages
            for image_bytes, image_mime in pages["images"]:
                content.append(
                    {
                        "type": "image_url",
                        "image_url": {
                            "url": self._to_data_url(image_bytes, image_mime)
                        },
                    }
                )
        else:
            content.append(
                {
                    "type": "image_url",
                    "image_url": {"url": self._to_data_url(attachment["data"], mime)},
                }
            )

        # IMPORTANTE: la imagen SIEMPRE primero; el texto de instrucciones al final.
        # Verificado en N100 (2026-08-07): con texto primero el 450M regurgita basura.
        content.append({"type": "text", "text": prompt})

        payload = {
            "model": self.vision_model,
            "messages": [
                {
                    "role": "system",
                    "content": "You are a strict OCR extractor. Return only valid JSON.",
                },
                {"role": "user", "content": content},
            ],
            "temperature": 0,
            "max_tokens": 150,
        }

        headers = {"Content-Type": "application/json"}
        if self.openai_api_key:
            headers["Authorization"] = f"Bearer {self.openai_api_key}"

        try:
            r = requests.post(
                f"{self.vision_api_base}/chat/completions",
                json=payload,
                headers=headers,
                timeout=self.ocr_timeout,
            )
            r.raise_for_status()
            body = r.json()
            text = body.get("choices", [{}])[0].get("message", {}).get("content", "")
            parsed = self._extract_first_json(text)
            return {"parsed": parsed, "raw_text": text}
        except Exception as exc:
            return {
                "isError": True,
                "content": f"Vision extraction for mileage failed: {str(exc)}",
            }

    def _normalize_mileage(self, data):
        distance_km = self._num(data.get("distance_km"), 0)
        rate_per_km = self._num(data.get("rate_per_km"), 0)
        total_amount = self._num(data.get("total_amount"), 0)
        if total_amount <= 0 and distance_km > 0 and rate_per_km > 0:
            total_amount = round(distance_km * rate_per_km, 2)

        return {
            "description": str(data.get("description") or "Mileage").strip()
            or "Mileage",
            "trip_date": str(
                data.get("trip_date") or data.get("expense_date") or ""
            ).strip(),
            "origin": str(data.get("origin") or "").strip(),
            "destination": str(data.get("destination") or "").strip(),
            "distance_km": distance_km,
            "rate_per_km": rate_per_km,
            "total_amount": total_amount,
            "currency": str(data.get("currency") or "EUR").strip() or "EUR",
            "notes": str(data.get("notes") or "").strip(),
        }

    def _create_mileage_employee_expense(
        self,
        mileage_data,
        attachment,
        sender_id=None,
        employee_id=None,
        product_id=None,
    ):
        distance_km = self._num(mileage_data.get("distance_km"), 0)
        rate_per_km = self._num(mileage_data.get("rate_per_km"), 0)
        total_amount = self._num(mileage_data.get("total_amount"), 0)

        quantity = distance_km if distance_km > 0 else 1.0
        unit_amount = rate_per_km if rate_per_km > 0 else total_amount
        if unit_amount <= 0:
            unit_amount = total_amount
        if unit_amount <= 0:
            unit_amount = 0.0

        route_parts = [
            part
            for part in [mileage_data.get("origin"), mileage_data.get("destination")]
            if part
        ]
        route_text = " -> ".join(route_parts)
        base_name = mileage_data.get("description") or "Mileage"
        name = f"{base_name}: {route_text}" if route_text else str(base_name)

        expense_payload = {
            "description": name,
            "merchant": "Mileage",
            "expense_date": mileage_data.get("trip_date"),
            "total_amount": total_amount
            if total_amount > 0
            else quantity * unit_amount,
            "currency": mileage_data.get("currency") or "EUR",
            "notes": mileage_data.get("notes") or "",
        }

        return self._create_employee_expense(
            expense_data=expense_payload,
            attachment=attachment,
            sender_id=sender_id,
            employee_id=employee_id,
            product_id=product_id,
            quantity=quantity,
            unit_amount=unit_amount,
            name_override=name,
        )

    def _call_rapidocr(self, attachment):
        """Extracción con RapidOCR local (100% CPU): texto + coordenadas +
        parser posicional + lógica de negocio. No necesita modelo de visión."""
        try:
            from rapidocr_extractor import extract_invoice_rapidocr
        except ImportError:
            return {
                "isError": True,
                "content": "rapidocr_extractor no disponible (pip install rapidocr onnxruntime)",
            }
        pdf_data = attachment.get("data")
        if not pdf_data:
            return {"isError": True, "content": "Attachment sin datos binarios"}
        mime = attachment.get("mimetype", "")
        if "pdf" not in mime and not attachment.get("name", "").lower().endswith(".pdf"):
            return {"isError": True, "content": "RapidOCR solo procesa PDFs"}
        res = extract_invoice_rapidocr(
            pdf_data,
            dpi=self.ocr_image_dpi,
            max_pages=self.ocr_max_pages,
            known_vendors=None,
            company_vats=os.environ.get("COMPANY_VATS", "").split(",") if os.environ.get("COMPANY_VATS") else None,
        )
        return res

    def _call_pipeline(self, attachment):
        """4-layer model-agnostic pipeline (vision -> fiscal -> header -> validate).

        Config via env (any OpenAI-compatible endpoint):
          OCR_PIPELINE_VISION_URL   default http://127.0.0.1:8093/v1 (odooclaw-vision)
          OCR_PIPELINE_VISION_MODEL default odooclaw-vision
          OCR_PIPELINE_VISION_KEY   optional
          OCR_PIPELINE_LLM_URL      default http://127.0.0.1:8000/v1 (LFM2.5-1.2B base)
          OCR_PIPELINE_LLM_MODEL    default LFM2.5-1.2B-Instruct-MLX-4bit
          OCR_PIPELINE_LLM_KEY      optional
        """
        try:
            from pipeline import OCRConfig, run_pipeline
        except ImportError:
            return {"isError": True, "content": "pipeline.py not available in ocr-invoice workspace"}

        cfg = OCRConfig(
            vision_base_url=os.environ.get(
                "OCR_PIPELINE_VISION_URL", "http://127.0.0.1:8093/v1"
            ),
            vision_model=os.environ.get("OCR_PIPELINE_VISION_MODEL", "odooclaw-vision"),
            vision_api_key=os.environ.get("OCR_PIPELINE_VISION_KEY", ""),
            llm_base_url=os.environ.get(
                "OCR_PIPELINE_LLM_URL", "http://127.0.0.1:8000/v1"
            ),
            llm_model=os.environ.get(
                "OCR_PIPELINE_LLM_MODEL", "LFM2.5-1.2B-Instruct-MLX-4bit"
            ),
            llm_api_key=os.environ.get("OCR_PIPELINE_LLM_KEY", ""),
        )
        pdf_data = attachment.get("data")
        if not pdf_data:
            return {"isError": True, "content": "Attachment sin datos binarios"}
        mime = attachment.get("mimetype", "")
        if "pdf" not in mime and not attachment.get("name", "").lower().endswith(".pdf"):
            return {"isError": True, "content": "Pipeline solo procesa PDFs"}
        try:
            import tempfile as _tf
            with _tf.TemporaryDirectory(prefix="ocr_pipeline_") as _workdir:
                _pdf = os.path.join(_workdir, "invoice.pdf")
                with open(_pdf, "wb") as _f:
                    _f.write(pdf_data)
                data = run_pipeline(_pdf, cfg)
        except Exception as e:  # noqa: BLE001
            return {"isError": True, "content": f"Pipeline failed: {e}"}

        # Normalize pipeline output to the canonical invoice schema
        invoice_data = {
            "vendor_name": (data.get("partner_name") or "").strip(),
            "vendor_vat": (data.get("vat") or "").strip(),
            "invoice_number": (data.get("ref") or "").strip(),
            "invoice_date": (data.get("invoice_date") or "").strip(),
            "amount_total": data.get("amount_total"),
            "subtotal": data.get("amount_total"),
            "amount_tax": data.get("amount_tax"),
            "currency": (data.get("currency") or "EUR").strip(),
            "lines": data.get("invoice_line_ids") or [],
            "fiscal_found": data.get("fiscal_found", False),
            "is_reverse_charge": data.get("is_reverse_charge", False),
            "validation_ok": data.get("_ok", False),
            "validation_issues": data.get("_issues", []),
        }
        return {"invoice_data": invoice_data, "raw_text": data.get("_raw_text", "")}

    def _call_document_reader(self, attachment):
        """Read the document the way the ``read_document`` tool does.

        One implementation, two entry points: the text comes from the PDF text
        layer via ``pdftotext -layout`` and the numbers from the deterministic
        fiscal parser, so the chat path and the tool path cannot disagree.

        The vision engine is deliberately NOT injected here. A page with no text
        layer raises ``DocumentReaderError`` and the caller falls through to the
        existing engines (RapidOCR, an external OCR, vision last), which is what
        keeps a deployment without a vision model from answering with an empty
        invoice.
        """
        try:
            from document_reader import DocumentReaderError, read_document_bytes
        except ImportError as exc:  # pragma: no cover - deployment guard
            return {
                "isError": True,
                "content": f"document_reader.py must sit next to the MCP server: {exc}",
            }

        workdir = os.environ.get("OCR_READ_WORKDIR") or None
        if workdir and not os.path.isdir(workdir):
            workdir = None

        try:
            payload = read_document_bytes(
                attachment["data"],
                filename=attachment.get("name") or "",
                mimetype=attachment.get("mimetype") or "",
                attachment_id=attachment.get("attachment_id"),
                max_pages=self.ocr_max_pages,
                dpi=self.ocr_image_dpi,
                ocr_image=None,
                pipeline_runner=self._pipeline_runner(),
                timeout=self._read_timeout(),
                workdir=workdir,
            )
        except DocumentReaderError as exc:
            return {"isError": True, "content": str(exc)}

        # A header without a total is not an invoice we can book: let the other
        # engines try before handing the parser's half-answer to the caller.
        if payload.get("amount_total") is None:
            return {
                "isError": True,
                "content": (
                    "the text layer carried no total "
                    f"(text_source={payload.get('text_source')}, "
                    f"issues={payload.get('issues')})"
                ),
            }

        result = {
            "invoice_data": {
                "partner_name": payload.get("partner_name") or "",
                "vendor_name": payload.get("partner_name") or "",
                "vendor_vat": payload.get("vat") or "",
                "invoice_number": payload.get("invoice_number") or "",
                "invoice_date": payload.get("invoice_date") or "",
                "amount_total": payload.get("amount_total"),
                "subtotal": payload.get("amount_untaxed"),
                "amount_untaxed": payload.get("amount_untaxed"),
                "amount_tax": payload.get("amount_tax"),
                "currency": payload.get("currency") or "EUR",
                "invoice_line_ids": payload.get("lines") or [],
                "fiscal_found": payload.get("fiscal_found", False),
                "is_reverse_charge": payload.get("is_reverse_charge", False),
                "validation_ok": payload.get("validation_ok", False),
                "validation_issues": payload.get("issues", []),
            },
            "raw_text": payload.get("text"),
            "text_source": payload.get("text_source"),
        }
        if isinstance(payload.get("invoices"), list) and len(payload["invoices"]) > 1:
            result["invoices"] = [
                {
                    "partner_name": one.get("partner_name") or "",
                    "vendor_name": one.get("partner_name") or "",
                    "vendor_vat": one.get("vat") or "",
                    "invoice_number": one.get("invoice_number") or "",
                    "invoice_date": one.get("invoice_date") or "",
                    "amount_total": one.get("amount_total"),
                    "subtotal": one.get("amount_untaxed"),
                    "amount_untaxed": one.get("amount_untaxed"),
                    "amount_tax": one.get("amount_tax"),
                    "currency": one.get("currency") or "EUR",
                    "invoice_line_ids": one.get("lines") or [],
                    "fiscal_found": one.get("fiscal_found", False),
                    "is_reverse_charge": one.get("is_reverse_charge", False),
                    "validation_ok": one.get("validation_ok", False),
                    "validation_issues": one.get("issues", []),
                }
                for one in payload["invoices"]
            ]
        return result

    def extract_invoice(
        self,
        attachment_id: int,
        sender_id=None,
        company_id=None,
        allowed_company_ids=None,
    ):
        self.runtime_sender_id = self._to_int(sender_id)
        self.runtime_rpc_context = self._build_rpc_context(
            company_id=company_id, allowed_company_ids=allowed_company_ids
        )

        attachment = self._download_attachment(attachment_id)
        if attachment.get("isError"):
            return attachment

        extracted = None
        raw_text = None

        # 0) Capa de texto del PDF + parser determinista: lo mismo que ya hace
        # la tool read_document. Va ANTES de cualquier modelo porque los importes
        # salen del parser fiscal, no de una opinión. Un escaneo sin capa de
        # texto no entra aquí y cae a los motores de abajo, con la visión última.
        doc_res = self._call_document_reader(attachment)
        if not doc_res.get("isError"):
            extracted = doc_res.get("invoice_data") or {}
            if isinstance(doc_res.get("invoices"), list) and len(doc_res["invoices"]) > 1:
                extracted["invoices"] = doc_res["invoices"]
            raw_text = doc_res.get("raw_text")
            log(
                f"text-layer path used for attachment {attachment_id} "
                f"(source={doc_res.get('text_source')})"
            )

        # -1) Camino rápido: texto OCR extraído EN EL NAVEGADOR (runonweb/ocr,
        # NRA-3968). Si el cliente ya puso runonweb_ocr_text en el attachment,
        # se saltan las capas de visión/OCR del servidor: la imagen nunca
        # necesita salir hacia un modelo de terceros. Best-effort: si el addon
        # mail_bot_odooclaw no está instalado (el campo no existe) o la lectura
        # falla, seguimos con el flujo normal.
        client_text = None
        client_conf = 0.0
        if extracted is None:
            try:
                client_res = self._odoo_call(
                    "ir.attachment",
                    "read",
                    [[attachment_id]],
                    {"fields": ["id", "runonweb_ocr_text", "runonweb_ocr_confidence"]},
                )
                if not client_res.get("isError"):
                    client_rows = client_res.get("result") or []
                    if client_rows:
                        client_text = (client_rows[0].get("runonweb_ocr_text") or "").strip()
                        try:
                            client_conf = float(
                                client_rows[0].get("runonweb_ocr_confidence") or 0.0
                            )
                        except (TypeError, ValueError):
                            client_conf = 0.0
            except Exception:  # noqa: BLE001 — field absent / older addon: ignore
                client_text = None
                client_conf = 0.0

        # Confidence gate: a low-confidence client OCR is treated as "no client
        # text" so the server engines (vision/RapidOCR) get a chance instead of
        # returning an invoice with no amounts. Tunable via env.
        try:
            min_conf = float(os.environ.get("OCR_CLIENT_MIN_CONFIDENCE", "0.5"))
        except (TypeError, ValueError):
            min_conf = 0.5

        if client_text and client_conf < min_conf:
            log(
                f"client OCR confidence {client_conf:.2f} below threshold "
                f"{min_conf:.2f} for attachment {attachment_id}; using server engines"
            )
            client_text = None

        if client_text:
            try:
                from pipeline import OCRConfig, run_pipeline_from_text
                cfg = OCRConfig(
                    vision_base_url=os.environ.get(
                        "OCR_PIPELINE_VISION_URL", "http://127.0.0.1:8093/v1"
                    ),
                    vision_model=os.environ.get("OCR_PIPELINE_VISION_MODEL", "odooclaw-vision"),
                    vision_api_key=os.environ.get("OCR_PIPELINE_VISION_KEY", ""),
                    llm_base_url=os.environ.get(
                        "OCR_PIPELINE_LLM_URL", "http://127.0.0.1:8000/v1"
                    ),
                    llm_model=os.environ.get(
                        "OCR_PIPELINE_LLM_MODEL", "LFM2.5-1.2B-Instruct-MLX-4bit"
                    ),
                    llm_api_key=os.environ.get("OCR_PIPELINE_LLM_KEY", ""),
                )
                data = run_pipeline_from_text(client_text, cfg)
                # Retry guard: if the client text produced no usable invoice
                # (validation failed or no total), do NOT return an empty
                # structure — fall through to the server engines (vision /
                # RapidOCR), which may read the image better than the
                # browser model did.
                if not data.get("_ok") or data.get("amount_total") is None:
                    log(
                        f"client-ocr fast path failed validation for attachment "
                        f"{attachment_id} (_ok={data.get('_ok')}, "
                        f"total={data.get('amount_total')}); retrying with server engines"
                    )
                    extracted = None
                else:
                    extracted = {
                        "vendor_name": (data.get("partner_name") or "").strip(),
                        "vendor_vat": (data.get("vat") or "").strip(),
                        "invoice_number": (data.get("ref") or "").strip(),
                        "invoice_date": (data.get("invoice_date") or "").strip(),
                        "amount_total": data.get("amount_total"),
                        "subtotal": data.get("amount_total"),
                        "amount_tax": data.get("amount_tax"),
                        "currency": (data.get("currency") or "EUR").strip(),
                        "lines": data.get("invoice_line_ids") or [],
                        "fiscal_found": data.get("fiscal_found", False),
                        "is_reverse_charge": data.get("is_reverse_charge", False),
                        "validation_ok": data.get("_ok", False),
                        "validation_issues": data.get("_issues", []),
                    }
                    raw_text = data.get("_raw_text", "")
                    log(f"client-ocr fast path used for attachment {attachment_id}")
            except Exception as e:  # noqa: BLE001 — fall through to server engines
                log(f"client-ocr fast path failed ({e}); falling back to server OCR")
                extracted = None

        # 0) Motor preferente (si se pide explícitamente): pipeline 4 capas agnóstico
        ocr_mode = os.environ.get("OCR_MODE", "auto").strip().lower()
        if ocr_mode == "pipeline" and not extracted:
            pipe_res = self._call_pipeline(attachment)
            if isinstance(pipe_res, dict) and not pipe_res.get("isError"):
                extracted = pipe_res.get("invoice_data") or {}
                raw_text = pipe_res.get("raw_text")
            else:
                return pipe_res

        # 1) Motor preferente: RapidOCR local (100% CPU, extrae líneas y cabecera)
        if not extracted and ocr_mode in ("rapidocr", "auto"):
            rapid_res = self._call_rapidocr(attachment)
            if isinstance(rapid_res, dict) and not rapid_res.get("isError"):
                extracted = rapid_res.get("invoice_data") or {}
                raw_text = rapid_res.get("raw_text")
            elif ocr_mode == "rapidocr":
                return rapid_res

        # 2) Fallback: OCR externo (si está configurado) y visión VL
        if not extracted:
            ext_res = self._call_external_ocr(attachment)
            if isinstance(ext_res, dict) and not ext_res.get("isError"):
                extracted = ext_res
            else:
                vision_res = self._call_vision(attachment)
                if vision_res.get("isError"):
                    if isinstance(ext_res, dict) and ext_res.get("isError"):
                        return {
                            "isError": True,
                            "content": f"External OCR failed: {ext_res.get('content')} | Vision fallback failed: {vision_res.get('content')}",
                        }
                    return vision_res
                extracted = vision_res.get("parsed")
                raw_text = vision_res.get("raw_text")

        invoice_data = self._normalize_invoice(extracted or {})
        payload_out = {
            "success": True,
            "attachment_id": attachment_id,
            "invoice_data": invoice_data,
            "raw_response": raw_text,
        }
        extra = (extracted or {}).get("invoices") if isinstance(extracted, dict) else None
        if isinstance(extra, list) and len(extra) > 1:
            # Independent invoices in one attachment: each one is its own
            # document, so the caller can create one bill per invoice.
            payload_out["invoices"] = [self._normalize_invoice(one) for one in extra]
            payload_out["invoice_count"] = len(extra)
        return {"content": json.dumps(payload_out, ensure_ascii=False)}

    def _book_invoice(self, invoice_data, attachment, attachment_id, report=True):
        """Run the creation gates for ONE invoice and write its bill.

        Shared by the single-invoice path and by each invoice of a document
        that holds several independent ones, so the gates (amounts, validation,
        NIF control digit) cannot differ between the two.
        """

        def report_outcome(*args, **kwargs):
            if report:
                self._report_intake_outcome(*args, **kwargs)

        # A bill with no amounts is worse than no bill: it looks booked, it
        # reaches the accountant, and the original document is already attached
        # to it. When every engine failed to read a number, say so and create
        # nothing instead of writing a 0.00 draft.
        if not self._has_usable_amounts(invoice_data):
            report_outcome(
                attachment_id,
                reason="No total or priced line could be read from the document",
            )
            return {
                "isError": True,
                "content": (
                    "Refusing to create a vendor bill with no amounts: the document gave "
                    f"no total and no priced line (ref={invoice_data.get('ref') or ''!r}, "
                    f"partner={invoice_data.get('partner_name') or ''!r}, "
                    f"attachment={attachment_id}). Nothing was created. Send a PDF with a "
                    "text layer and retry, or configure an OCR engine for scans."
                ),
            }

        # Hard validators (NIF control digit, bookable total) decide, not the
        # model: a field the pipeline flagged fails review and the bill is not
        # created, so a model's 0.99 confidence cannot book a bad fiscal id.
        if not invoice_data.get("validation_ok"):
            issues = invoice_data.get("validation_issues") or []
            report_outcome(
                attachment_id,
                reason=", ".join(str(i) for i in issues) or "Declared for human review",
            )
            return {
                "isError": True,
                "content": (
                    "Refusing to create the vendor bill: validation failed "
                    f"({', '.join(str(i) for i in issues) or 'declared for review'}). "
                    f"The document is sent to human review instead of being booked. "
                    f"attachment={attachment_id}."
                ),
            }

        # Hard field gate at the creation boundary: NIF and total. The pipeline
        # already refuses an invalid control digit, but an ABSENT NIF passes its
        # validation (there is nothing to invalidate) — and a booked supplier
        # invoice without a fiscal id is exactly what the gate exists to stop.
        # Re-checking validity here keeps the boundary self-contained: whatever
        # engine produced invoice_data, no bill is written without a NIF that
        # passes the deterministic control-digit check.
        partner_vat = str(invoice_data.get("partner_vat") or "").strip()
        if not partner_vat:
            report_outcome(
                attachment_id,
                reason="NIF could not be read from the document: hard field gate",
            )
            return {
                "isError": True,
                "content": (
                    "Refusing to create the vendor bill: no NIF was read from the "
                    "document. NIF and total are the hard fields — without them "
                    "there is no bill. The document is sent to human review. "
                    f"attachment={attachment_id}."
                ),
            }
        try:
            from pipeline import validate_nif

            if not validate_nif(partner_vat):
                report_outcome(
                    attachment_id,
                    reason=f"vat: NIF/CIF with invalid control digit ({partner_vat})",
                )
                return {
                    "isError": True,
                    "content": (
                        f"Refusing to create the vendor bill: the NIF {partner_vat} "
                        "fails the control-digit check. The document is sent to "
                        f"human review. attachment={attachment_id}."
                    ),
                }
        except ImportError:  # pragma: no cover — pipeline sits next to server.py
            pass

        create_res = self._create_vendor_bill(invoice_data, attachment)
        if create_res.get("isError"):
            # The document passed every gate but the write failed (permissions,
            # accounting config). It must not vanish from the queue: review
            # holds it with the reason until a human can retry.
            report_outcome(
                attachment_id,
                reason=f"Bill creation failed: {create_res.get('content')}",
            )
            return create_res

        # Record the destination in the intake queue so the review queue stays
        # truthful: this document became an account.move (criterion 1).
        report_outcome(
            attachment_id,
            created_model="account.move",
            created_res_id=create_res["move_id"],
        )

        return {
            "content": json.dumps(
                {
                    "success": True,
                    "move_id": create_res["move_id"],
                    "partner_id": create_res["partner_id"],
                    "attachment_linked": create_res["attachment_linked"],
                    "invoice_data": invoice_data,
                },
                ensure_ascii=False,
            )
        }

    def extract_and_create_vendor_bill(
        self,
        attachment_id: int,
        dry_run: bool = False,
        sender_id=None,
        company_id=None,
        allowed_company_ids=None,
    ):
        self.runtime_sender_id = self._to_int(sender_id)
        self.runtime_rpc_context = self._build_rpc_context(
            company_id=company_id, allowed_company_ids=allowed_company_ids
        )

        attachment = self._download_attachment(attachment_id)
        if attachment.get("isError"):
            # A document that never arrived still has a known fate: it waits in
            # review with the reason instead of vanishing from the queue.
            self._report_intake_outcome(
                attachment_id,
                reason=f"Original file could not be downloaded: {attachment.get('content')}",
            )
            return attachment

        ext_res = self.extract_invoice(
            attachment_id,
            sender_id=sender_id,
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
        )
        if ext_res.get("isError"):
            # Criterion (b): an illegible document (no text layer, OCR/vision
            # failed) creates nothing and waits in review with the reason.
            # Without this write-back the queue stays empty and the refusal is
            # only ever a chat message.
            self._report_intake_outcome(
                attachment_id,
                reason=f"Document could not be read: {ext_res.get('content')}",
            )
            return ext_res

        payload = json.loads(str(ext_res.get("content", "{}")))
        invoice_data = payload.get("invoice_data", {})
        invoices = payload.get("invoices")
        if not isinstance(invoices, list) or len(invoices) < 2:
            invoices = None

        if dry_run:
            out = {"success": True, "dry_run": True, "invoice_data": invoice_data}
            if invoices:
                out["invoices"] = invoices
            return {"content": json.dumps(out, ensure_ascii=False)}

        if not invoices:
            return self._book_invoice(invoice_data, attachment, attachment_id)

        # One attachment holding independent invoices (each page opens its own
        # invoice number): one bill per invoice, with the same hard gates per
        # invoice. A single invoice spread over several pages never lands
        # here: it is one invoice with one number.
        results = []
        for one in invoices:
            res_one = self._book_invoice(one, attachment, attachment_id, report=False)
            parsed = {}
            try:
                parsed = json.loads(str(res_one.get("content", "{}")))
            except Exception:  # noqa: BLE001 - an error carries plain text
                parsed = {}
            results.append(
                {
                    "ok": not res_one.get("isError"),
                    "move_id": parsed.get("move_id"),
                    "invoice_data": parsed.get("invoice_data") or one,
                    "error": res_one.get("content") if res_one.get("isError") else None,
                }
            )
        created = [row for row in results if row["ok"]]
        failed = [row for row in results if not row["ok"]]
        if not created:
            self._report_intake_outcome(
                attachment_id,
                reason=(
                    f"None of the {len(invoices)} invoices in the document passed "
                    "validation: sent to human review"
                ),
            )
            return {
                "isError": True,
                "content": json.dumps(
                    {"success": False, "invoices": results}, ensure_ascii=False
                ),
            }
        self._report_intake_outcome(
            attachment_id,
            created_model="account.move",
            created_res_id=created[0]["move_id"],
            reason=(
                f"{len(created)} bills created from {len(invoices)} invoices in one document"
                + (f"; {len(failed)} failed validation" if failed else "")
            ),
        )
        return {
            "content": json.dumps(
                {
                    "success": True,
                    "move_ids": [row["move_id"] for row in created],
                    "invoices": results,
                    # The headline invoice is one that actually became a bill, so
                    # a chat summary cannot describe a rejected one as booked.
                    "invoice_data": created[0]["invoice_data"],
                },
                ensure_ascii=False,
            )
        }

    def extract_and_create_employee_expense(
        self,
        attachment_id: int,
        dry_run: bool = False,
        sender_id=None,
        company_id=None,
        allowed_company_ids=None,
        employee_id=None,
        product_id=None,
    ):
        self.runtime_sender_id = self._to_int(sender_id)
        self.runtime_rpc_context = self._build_rpc_context(
            company_id=company_id, allowed_company_ids=allowed_company_ids
        )

        attachment = self._download_attachment(attachment_id)
        if attachment.get("isError"):
            # A document that never arrived still has a known fate: it waits in
            # review with the reason instead of vanishing from the queue.
            self._report_intake_outcome(
                attachment_id,
                reason=f"Original file could not be downloaded: {attachment.get('content')}",
            )
            return attachment

        ext_res = self.extract_invoice(
            attachment_id,
            sender_id=sender_id,
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
        )
        if ext_res.get("isError"):
            # Criterion (b): an illegible document (no text layer, OCR/vision
            # failed) creates nothing and waits in review with the reason.
            # Without this write-back the queue stays empty and the refusal is
            # only ever a chat message.
            self._report_intake_outcome(
                attachment_id,
                reason=f"Document could not be read: {ext_res.get('content')}",
            )
            return ext_res

        payload = json.loads(str(ext_res.get("content", "{}")))
        invoice_data = payload.get("invoice_data", {})

        if dry_run:
            return {
                "content": json.dumps(
                    {"success": True, "dry_run": True, "expense_data": invoice_data},
                    ensure_ascii=False,
                )
            }

        # Hard gate at the creation boundary: a receipt with no total is worse
        # than no expense — it looks booked but carries no number a human could
        # book. When every engine failed to read a number, say so and create
        # nothing instead of writing a 0.00 draft (the same gate T6 applies to
        # the invoice total).
        if not self._has_usable_amounts(invoice_data):
            self._report_intake_outcome(
                attachment_id,
                reason="No total could be read from the document",
            )
            return {
                "isError": True,
                "content": (
                    "Refusing to create the expense with no total: the document gave "
                    f"no total (ref={invoice_data.get('ref') or ''!r}, "
                    f"merchant={invoice_data.get('partner_name') or ''!r}, "
                    f"attachment={attachment_id}). Nothing was created. Send a legible "
                    "ticket and retry."
                ),
            }

        # The category is a proposal, not an invention: look an existing
        # hr.expense.category up read-only (D6) from the merchant. When nothing
        # matches (or the merchant was not read) the field stays empty so a human
        # can assign it.
        category_id = self._resolve_proposed_category(
            invoice_data.get("partner_name")
        )

        expense_data = self._expense_data_from_intake(invoice_data)

        create_res = self._create_employee_expense(
            expense_data,
            attachment,
            sender_id=self.runtime_sender_id,
            employee_id=self._to_int(employee_id),
            product_id=self._to_int(product_id),
            category_id=category_id,
        )
        if create_res.get("isError"):
            # The document passed every gate but the write failed (permissions,
            # expense config). It must not vanish from the queue: review holds
            # it with the reason until a human can retry.
            self._report_intake_outcome(
                attachment_id,
                reason=f"Expense creation failed: {create_res.get('content')}",
            )
            return create_res

        # Record the destination in the intake queue so the review queue stays
        # truthful: this document became an hr.expense (criterion 1).
        self._report_intake_outcome(
            attachment_id,
            created_model="hr.expense",
            created_res_id=create_res["expense_id"],
        )

        return {
            "content": json.dumps(
                {
                    "success": True,
                    "expense_id": create_res["expense_id"],
                    "employee_id": create_res["employee_id"],
                    "product_id": create_res["product_id"],
                    "category_id": create_res.get("category_id"),
                    "attachment_linked": create_res["attachment_linked"],
                    "expense_data": expense_data,
                },
                ensure_ascii=False,
            )
        }

    def extract_and_create_mileage_expense(
        self,
        attachment_id: int,
        dry_run: bool = False,
        sender_id=None,
        company_id=None,
        allowed_company_ids=None,
        employee_id=None,
        product_id=None,
    ):
        self.runtime_sender_id = self._to_int(sender_id)
        self.runtime_rpc_context = self._build_rpc_context(
            company_id=company_id, allowed_company_ids=allowed_company_ids
        )

        attachment = self._download_attachment(attachment_id)
        if attachment.get("isError"):
            return attachment

        vision_res = self._call_vision_mileage(attachment)
        if vision_res.get("isError"):
            return vision_res

        mileage_data = self._normalize_mileage(vision_res.get("parsed") or {})

        if dry_run:
            return {
                "content": json.dumps(
                    {"success": True, "dry_run": True, "mileage_data": mileage_data},
                    ensure_ascii=False,
                )
            }

        create_res = self._create_mileage_employee_expense(
            mileage_data,
            attachment,
            sender_id=self.runtime_sender_id,
            employee_id=self._to_int(employee_id),
            product_id=self._to_int(product_id),
        )
        if create_res.get("isError"):
            return create_res

        return {
            "content": json.dumps(
                {
                    "success": True,
                    "expense_id": create_res["expense_id"],
                    "employee_id": create_res["employee_id"],
                    "product_id": create_res["product_id"],
                    "attachment_linked": create_res["attachment_linked"],
                    "mileage_data": mileage_data,
                },
                ensure_ascii=False,
            )
        }


ocr = OdooOCRSkill()


def build_tools():
    return [
        {
            "name": "read_document",
            "description": (
                "Read an attached document from Odoo and return its text. For an invoice it "
                "also returns the structured fields (partner_name, invoice_number, "
                "amount_total, lines) plus validation issues. Downloads the attachment, "
                "writes a scratch file, reads the PDF text layer or OCRs the pages, runs the "
                "4-layer pipeline and cleans up. Use it before answering about an attached "
                "document; never guess its content."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "attachment_id": {
                        "type": "integer",
                        "description": "ir.attachment ID of the document",
                    },
                    "max_pages": {
                        "type": "integer",
                        "description": "PDF pages to read (default 4, capped at 20)",
                    },
                    "include_text": {
                        "type": "boolean",
                        "description": "Include the extracted text in the answer (default true)",
                    },
                    "sender_id": {
                        "type": "integer",
                        "description": "res.users ID of the message author (for permission/company inheritance)",
                    },
                    "company_id": {
                        "type": "integer",
                        "description": "Active company ID from Odoo context",
                    },
                    "allowed_company_ids": {
                        "type": "array",
                        "items": {"type": "integer"},
                        "description": "Allowed company IDs from Odoo context",
                    },
                },
                "required": ["attachment_id"],
            },
        },
        {
            "name": "ocr-invoice",
            "description": "Extract structured invoice data from an Odoo attachment (PDF/image).",
            "inputSchema": {
                "type": "object",
                "properties": {
                    "attachment_id": {
                        "type": "integer",
                        "description": "ir.attachment ID of invoice PDF/image",
                    },
                    "sender_id": {
                        "type": "integer",
                        "description": "res.users ID of the message author (for permission/company inheritance)",
                    },
                    "company_id": {
                        "type": "integer",
                        "description": "Active company ID from Odoo context",
                    },
                    "allowed_company_ids": {
                        "type": "array",
                        "items": {"type": "integer"},
                        "description": "Allowed company IDs from Odoo context",
                    },
                },
                "required": ["attachment_id"],
            },
        },
        {
            "name": "ocr-create-vendor-bill",
            "description": "Extract invoice data from attachment and create vendor bill in Odoo (account.move in_invoice).",
            "inputSchema": {
                "type": "object",
                "properties": {
                    "attachment_id": {
                        "type": "integer",
                        "description": "ir.attachment ID of invoice PDF/image",
                    },
                    "dry_run": {
                        "type": "boolean",
                        "description": "If true, only extract and normalize data without creating bill",
                    },
                    "sender_id": {
                        "type": "integer",
                        "description": "res.users ID of the message author (for permission/company inheritance)",
                    },
                    "company_id": {
                        "type": "integer",
                        "description": "Active company ID from Odoo context",
                    },
                    "allowed_company_ids": {
                        "type": "array",
                        "items": {"type": "integer"},
                        "description": "Allowed company IDs from Odoo context",
                    },
                },
                "required": ["attachment_id"],
            },
        },
        {
            "name": "ocr-create-employee-expense",
            "description": "Extract expense receipt data from attachment and create an employee expense in Odoo (hr.expense).",
            "inputSchema": {
                "type": "object",
                "properties": {
                    "attachment_id": {
                        "type": "integer",
                        "description": "ir.attachment ID of expense receipt PDF/image",
                    },
                    "dry_run": {
                        "type": "boolean",
                        "description": "If true, only extract and normalize data without creating expense",
                    },
                    "sender_id": {
                        "type": "integer",
                        "description": "res.users ID of the message author (for permission/company inheritance)",
                    },
                    "company_id": {
                        "type": "integer",
                        "description": "Active company ID from Odoo context",
                    },
                    "allowed_company_ids": {
                        "type": "array",
                        "items": {"type": "integer"},
                        "description": "Allowed company IDs from Odoo context",
                    },
                    "employee_id": {
                        "type": "integer",
                        "description": "Optional employee ID override",
                    },
                    "product_id": {
                        "type": "integer",
                        "description": "Optional product ID override for hr.expense",
                    },
                },
                "required": ["attachment_id"],
            },
        },
        {
            "name": "ocr-create-mileage-expense",
            "description": "Extract mileage data from attachment and create a mileage expense in Odoo (hr.expense).",
            "inputSchema": {
                "type": "object",
                "properties": {
                    "attachment_id": {
                        "type": "integer",
                        "description": "ir.attachment ID of mileage receipt/trip document",
                    },
                    "dry_run": {
                        "type": "boolean",
                        "description": "If true, only extract and normalize mileage data without creating expense",
                    },
                    "sender_id": {
                        "type": "integer",
                        "description": "res.users ID of the message author (for permission/company inheritance)",
                    },
                    "company_id": {
                        "type": "integer",
                        "description": "Active company ID from Odoo context",
                    },
                    "allowed_company_ids": {
                        "type": "array",
                        "items": {"type": "integer"},
                        "description": "Allowed company IDs from Odoo context",
                    },
                    "employee_id": {
                        "type": "integer",
                        "description": "Optional employee ID override",
                    },
                    "product_id": {
                        "type": "integer",
                        "description": "Optional product ID override for hr.expense",
                    },
                },
                "required": ["attachment_id"],
            },
        },
        {
            "name": "ocr-contact-proposal",
            "description": "Extract a business card from an attachment and return a PROPOSAL to create or enrich a contact (res.partner). Never creates or modifies a contact (D4): returns only the fields actually read and, when the email/NIF already exists, a proposal to enrich the existing contact instead of duplicating it.",
            "inputSchema": {
                "type": "object",
                "properties": {
                    "attachment_id": {
                        "type": "integer",
                        "description": "ir.attachment ID of the business card image/PDF",
                    },
                    "dry_run": {
                        "type": "boolean",
                        "description": "If true, only return the proposal without reporting it to the intake queue",
                    },
                    "sender_id": {
                        "type": "integer",
                        "description": "res.users ID of the message author (for permission/company inheritance)",
                    },
                    "company_id": {
                        "type": "integer",
                        "description": "Active company ID from Odoo context",
                    },
                    "allowed_company_ids": {
                        "type": "array",
                        "items": {"type": "integer"},
                        "description": "Allowed company IDs from Odoo context",
                    },
                },
                "required": ["attachment_id"],
            },
        },
    ]


def handle_request(request):
    method = request.get("method")
    req_id = request.get("id")

    if method == "initialize":
        return {
            "jsonrpc": "2.0",
            "id": req_id,
            "result": {
                "protocolVersion": "2024-11-05",
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "ocr-invoice-mcp", "version": "3.2.0"},
            },
        }

    if method == "tools/list":
        return {"jsonrpc": "2.0", "id": req_id, "result": {"tools": build_tools()}}

    if method == "notifications/initialized":
        return None

    if method != "tools/call":
        return {
            "jsonrpc": "2.0",
            "id": req_id,
            "error": {"code": -32601, "message": f"Unknown method: {method}"},
        }

    params = request.get("params", {})
    name = params.get("name")
    arguments = params.get("arguments", {}) or {}

    attachment_id_raw = arguments.get("attachment_id")
    sender_id_raw = arguments.get("sender_id")
    company_id_raw = arguments.get("company_id")
    allowed_company_ids = arguments.get("allowed_company_ids")
    employee_id_raw = arguments.get("employee_id")
    product_id_raw = arguments.get("product_id")
    attachment_id = None
    sender_id = None
    company_id = None
    employee_id = None
    product_id = None
    try:
        if attachment_id_raw is not None:
            attachment_id = int(attachment_id_raw)
    except Exception:
        attachment_id = None

    try:
        if sender_id_raw is not None:
            sender_id = int(sender_id_raw)
    except Exception:
        sender_id = None

    try:
        if company_id_raw is not None:
            company_id = int(company_id_raw)
    except Exception:
        company_id = None

    try:
        if employee_id_raw is not None:
            employee_id = int(employee_id_raw)
    except Exception:
        employee_id = None

    try:
        if product_id_raw is not None:
            product_id = int(product_id_raw)
    except Exception:
        product_id = None

    if not attachment_id:
        res = {
            "isError": True,
            "content": "'attachment_id' is required and must be integer",
        }
    elif name == "read_document":
        include_text = arguments.get("include_text", True)
        if isinstance(include_text, str):
            include_text = include_text.strip().lower() not in ("false", "0", "no", "")
        res = ocr.read_document(
            attachment_id,
            sender_id=sender_id,
            max_pages=arguments.get("max_pages"),
            include_text=bool(include_text),
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
        )
    elif name == "ocr-invoice":
        res = ocr.extract_invoice(
            attachment_id,
            sender_id=sender_id,
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
        )
    elif name == "ocr-create-vendor-bill":
        dry_run = bool(arguments.get("dry_run", False))
        res = ocr.extract_and_create_vendor_bill(
            attachment_id,
            dry_run=dry_run,
            sender_id=sender_id,
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
        )
    elif name == "ocr-create-employee-expense":
        dry_run = bool(arguments.get("dry_run", False))
        res = ocr.extract_and_create_employee_expense(
            attachment_id,
            dry_run=dry_run,
            sender_id=sender_id,
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
            employee_id=employee_id,
            product_id=product_id,
        )
    elif name == "ocr-create-mileage-expense":
        dry_run = bool(arguments.get("dry_run", False))
        res = ocr.extract_and_create_mileage_expense(
            attachment_id,
            dry_run=dry_run,
            sender_id=sender_id,
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
            employee_id=employee_id,
            product_id=product_id,
        )
    elif name == "ocr-contact-proposal":
        dry_run = bool(arguments.get("dry_run", False))
        res = ocr.extract_and_propose_contact(
            attachment_id,
            dry_run=dry_run,
            sender_id=sender_id,
            company_id=company_id,
            allowed_company_ids=allowed_company_ids,
        )
    else:
        return {
            "jsonrpc": "2.0",
            "id": req_id,
            "error": {"code": -32601, "message": f"Unknown tool: {name}"},
        }

    return {
        "jsonrpc": "2.0",
        "id": req_id,
        "result": {
            "content": [{"type": "text", "text": res.get("content", "")}],
            "isError": bool(res.get("isError", False)),
        },
    }


def main():
    log("OCR Invoice MCP server v3.2 started")
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
            resp = handle_request(req)
            if resp is not None:
                sys.stdout.write(json.dumps(resp) + "\n")
                sys.stdout.flush()
        except Exception as exc:
            log(f"Unhandled error: {str(exc)}")


if __name__ == "__main__":
    main()
