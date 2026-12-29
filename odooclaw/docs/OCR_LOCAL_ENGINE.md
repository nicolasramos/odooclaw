# Local OCR Engine (PP-OCRv6) and Multi-Invoice Documents

The `ocr-invoice` skill reads an invoice attachment on CPU with PP-OCRv6 before
any vision model is involved. Nothing leaves the machine: the text is extracted
locally, the fiscal block is parsed with rules, and the vision model is only a
fallback when the local engine cannot read the document.

## Engine and license

- Engine: [RapidOCR](https://github.com/RapidAI/RapidOCR) running ONNX Runtime on
  CPU (`rapidocr` >= 3, or the legacy `rapidocr_onnxruntime` if present).
- Models: PP-OCRv6 (detection + recognition), Apache-2.0.
- The installer creates the runtime in `~/.odooclaw/venv-ocr`, copies the skill
  into the workspace, registers the `ocr-invoice` MCP server in the gateway
  config (`OCR_MODE=auto`, `OCR_RAPIDOCR_TIER=tiny`, `OCR_MAX_PAGES=10`) and
  warms the tier weights with one drawn word, so the first invoice needs no
  network. RapidOCR fetches weights on the first inference, not on import.

The legacy engine name and result shape are kept: `rapidocr_extractor.py`
accepts both the 3.x tuple (`txts`/`scores`/`boxes`) and the old object.

## Tiers

`OCR_RAPIDOCR_TIER` selects the model size. Default is `tiny`, because the
consumption matters more than the last point of accuracy on a normal invoice.

| Tier | Weights | Speed (per page) | RSS | Dictionary |
|---|---|---|---|---|
| `tiny` (default) | ~6 MB (det 1.74 MB + rec 4.28 MB) | ~0.7 s | ~450 MB | 6,904 chars |
| `small` | ~31 MB (det 9.9 MB + rec 21.2 MB) | 2-3 s | ~680 MB | 18,708 chars |
| `medium` | larger | slower | larger | 18,708 chars |

The character classifier is off (`Global.use_cls=False`): invoice pages are
not rotated, and skipping it removes a false-rotation risk.

Pick another tier only if your invoices start failing to close: set
`OCR_RAPIDOCR_TIER=small` (or `medium`) in the MCP server env.

## Environment variables

| Variable | Default | Meaning |
|---|---|---|
| `OCR_MODE` | `auto` | `auto` tries the text layer, then RapidOCR, then the vision model |
| `OCR_RAPIDOCR_TIER` | `tiny` | `tiny`, `small` or `medium` |
| `OCR_MAX_PAGES` | `10` | pages read from one PDF (a single request may ask up to 20) |
| `OCR_IMAGE_DPI` | `170` | raster density for scanned pages |
| `OCR_TIMEOUT_SECONDS` | engine default | hard timeout of one OCR call |

## Pages and several invoices in one PDF

- Page cap default is **10** (request cap 20). A supplier invoice is normally
  1-3 pages and can reach 10; totals on page 5 still close the arithmetic.
- A document is never split by page count. `pipeline.split_invoice_pages`
  groups pages by the invoice number each page opens (`FACTURA: 202509117`,
  `FACTURA N.: ...`, `INVOICE # ...`, anchored at the start of a line):
  - one invoice on four pages is **one** invoice (continuation pages carry no
    number of their own, and a header repeated on every page repeats the same
    number);
  - four invoices on four pages are **four** invoices.
- Each group runs layers 2-4 on its own and `ocr-create-vendor-bill` books
  **one bill per invoice** with the same hard gates. A rejected invoice goes to
  review on its own without blocking the others; the `invoice_data` of the
  reply is the first invoice that actually became a bill.
- The text-layer path keeps the form feed `pdftotext` puts between pages
  (`extract_pdf_text(..., keep_page_breaks=True)`) so the same rule applies to
  PDFs with a text layer; the RapidOCR path keeps page texts apart as well.
- When a document cannot be split and validation already fails,
  `pipeline.multi_invoice_issue` adds
  `document contains N invoices (a, b): split it before booking`. A column
  heading or a per-row label inside a summary is not counted, and a valid
  invoice is never turned into review.

## Validation gates

A bill is only written when the numbers close:

- `pipeline.layer4_validate` checks that untaxed + tax equals total (tolerance
  of one cent) and that the tax rates match the base lines.
- The fiscal block from `pipeline.layer2_fiscal` overrides the heuristic lines,
  and the result exposes `partner_vat`, `validation_ok` and
  `validation_issues`, so a scanned invoice read by RapidOCR can pass the
  vendor-bill gate instead of being refused for a missing flag.
- No usable total or priced line means no bill: the document goes to review
  instead of writing a 0.00 draft.

## Measured on real invoices

Corpus: 31 supplier invoices (19 scans and 12 PDFs with a text layer; mostly
SSIEPER for Cerrajeria Los Principes).

- `tiny`: **30/31** documents closed; 19 scans in 9.7 s.
- `small`: **29/31**; 19 scans in 26.4 s. One total read as 0.00 (F202508441).
- 16 of 19 scans gave identical fields in both tiers. One reference was read
  better by `small` (R202504876: `202504876` vs `38108`).
- A full `ocr-create-vendor-bill` call took 3.2 s with `tiny` (9.4 s with
  `small`) on the same machine.
- A 10-page PDF with the invoice on page 5: with the old cap of 4 nothing was
  read; with the cap of 10 the reference and total came out in 1.0 s.
- A two-invoice scan (202509116 + 202509117): split into two invoices, the
  bill for 202509117 was created and 202509116 went to review because the OCR
  lost its `Total.` label.

## Verified from scratch

Run on a clean test machine (Linux, Python 3.12, empty HOME, main at `12fa84c`):

```bash
git clone https://github.com/nicolasramos/odooclaw.git
cd odooclaw/odooclaw && HOME=/path/fresh-home bash scripts/setup-local.sh
```

1. llama.cpp built, the three GGUF models downloaded, `venv-ocr` created with
   `rapidocr 3.10.1` + `onnxruntime 1.32.0`, skill copied, config written.
2. The installer warmed the tiny weights (det 1.74 MB + rec 4.28 MB) with one
   drawn word: `PP-OCRv6 weights ready ...`.
3. First extract with the fresh venv: `F202509117.PDF` -> ref 202509117, total
   23.98, `validation_ok` true in 2.3 s; the two-invoice scan split into two
   invoices (202509117 closed at 23.98, 202509116 sent to review for its lost
   total) in 2.6 s.
4. MCP smoke on the installed server: `ocr-invoice-mcp 3.2.0` listing 6 tools
   (`ocr-invoice`, `read_document`, `ocr-create-vendor-bill`,
   `ocr-create-employee-expense`, `ocr-create-mileage-expense`,
   `ocr-contact-proposal`).

Two installer defects showed up and were fixed in the same pass:

- Without `python3-venv` (no `ensurepip`), `python3 -m venv` leaves a pip-less
  shell and the installer died. It now detects a venv without pip, removes it,
  points to `apt install python3-venv`, and finishes the install without the
  local OCR (vision model stays as fallback) instead of aborting.
- The weights were only fetched on the first invoice. The installer now runs
  one inference on a drawn word and reports `PP-OCRv6 weights ready`.

## Limits

- A label the OCR does not see is a field the rules do not get: the document
  goes to review, it is not guessed.
- `tiny` has a 6,904-character dictionary: rare glyphs can be misread; set
  `OCR_RAPIDOCR_TIER=small` if that shows up in your invoices.
- Splitting needs a recognisable invoice number at the start of a line. A
  document with two invoices but no line-anchored numbers stays a single
  unvalidated document and is reported by `multi_invoice_issue`.
- Installing needs network twice: pip for the venv and the weight fetch
  (modelscope.cn). The installer warms them; an offline install leaves the
  first OCR call to fetch them when network is available.
