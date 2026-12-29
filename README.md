<div align="center">
  <img src="odooclaw/assets/logo_openclaw.png" alt="OdooClaw" width="600">

  <h1>OdooClaw 1.2.5: sessions, routines, artifacts and a 3D tower inside your Odoo</h1>

  <h3>100% Local AI for Odoo · LFM3 Family + Own Trained Models · No Subscriptions · Data Sovereignty</h3>

  <p>
    <img src="https://img.shields.io/badge/release-v1.2.5-brightgreen" alt="Release v1.2.5">
    <img src="https://img.shields.io/badge/Go-1.25+-00ADD8?style=flat&logo=go&logoColor=white" alt="Go">
    <img src="https://img.shields.io/badge/Odoo-16%20%7C%2017%20%7C%2018%20%7C%2019%20%7C%2020-F68B20?style=flat&logo=odoo&logoColor=white" alt="Odoo">
    <img src="https://img.shields.io/badge/license-MIT-green" alt="License">
    <br>
    <a href="https://github.com/nicolasramos/odooclaw"><img src="https://img.shields.io/badge/GitHub-Repository-black?style=flat&logo=github&logoColor=white" alt="GitHub"></a>
    <a href="https://huggingface.co/nicolasramos"><img src="https://img.shields.io/badge/HuggingFace-Models-FFD21E?style=flat&logo=huggingface&logoColor=black" alt="HuggingFace Models"></a>
    <a href="https://github.com/nicolasramos/odooclaw/releases/tag/v1.2.5"><img src="https://img.shields.io/badge/Release-Notes-blue?style=flat" alt="Release Notes"></a>
  </p>

</div>

---

## 🚀 Next Generation: your own AI, on your own hardware

**OdooClaw 1.2 ships with its own trained models, recommends the LFM3 family for local deployments, and remains fully model-agnostic.**

You can run OdooClaw with:
- **LFM3 (recommended base family)**: LFM3-1.7B for chat and native tool calling, LFM3-Omni-2B for multimodal work (text, image, audio), LFM3-VL-2B for vision, LFM3-Audio-2B for speech. 100% local via oMLX (Apple Silicon) or llama.cpp (Linux)
- **Our fine-tunes** (OdooClaw Light 1.2B, Medium 2.6B and Vision, published on HuggingFace): open weights (Apache-2.0 / MIT), free forever, fetched by the one-shot installer
- **Your own models**: any OpenAI-compatible endpoint: local (llama.cpp, oMLX/MLX, Ollama, vLLM) or cloud (OpenAI, Anthropic, DeepSeek, Gemini, Groq, OpenRouter, Moonshot, Qwen, NVIDIA, Zhipu)

> **Your ERP. Your data. Your hardware. No subscriptions. No cloud.**
> Bring your own model, or use ours: the gateway treats both exactly the same.

### 🧠 Recommended base family: LFM3 (Liquid AI)

The gateway is model-agnostic, but for local deployments we recommend the **LFM3 family**: native tool calling, multimodal variants and a format for every runtime (GGUF for llama.cpp, MLX for oMLX on Apple Silicon, ONNX).

| Model | Role | Formats |
|---|---|---|
| **[LFM3-1.7B](https://huggingface.co/LiquidAI/LFM3-1.7B)** | Chat + native tool calling (the agent brain) | GGUF · MLX · ONNX |
| **[LFM3-Omni-2B](https://huggingface.co/LiquidAI/LFM3-Omni-2B)** | Multimodal any-to-any: text + image + audio. Powers the reference gateway setup for attachments (invoices, voice notes) | GGUF · MLX |
| **[LFM3-VL-2B](https://huggingface.co/LiquidAI/LFM3-VL-2B)** | Vision: document and invoice understanding | GGUF · MLX · ONNX |
| **[LFM3-Audio-2B](https://huggingface.co/LiquidAI/LFM3-Audio-2B)** | Speech: audio in, text out | ONNX · MLX |

- Measured on Apple Silicon (oMLX, MLX 4-bit, Mac Mini M4): LFM3-1.7B decodes at **91.5 tok/s** with native tool calls (205 tok/s prefill).
- oMLX note: LFM3 reasons by default and can answer with empty content on short prompts. For latency-sensitive chat, send `chat_template_kwargs: {"enable_thinking": false}`.
- LFM3 models are published by Liquid AI under the **LFM 1.0 license**.

### 🧠 Our trained models (published on HuggingFace)

| Model | Format | What it does |
|---|---|---|
| **[OdooClaw Light 1.2B](https://huggingface.co/nicolasramos/odooclaw-light-1.2b-ft)** | GGUF (llama.cpp) + MLX + Ollama | The fastest member, for hardware-constrained deployments (mini-PCs, low-end VPS, small Macs). Fine-tuned LFM2.5-1.2B-Instruct that **survives real multi-turn conversations**: **96.2% on the 990-case conversation battery**, 42.4% business / 41.1% invoices (v18, 1000-case batteries). 628MB in 4-bit. |
| **[OdooClaw Medium 2.6B](https://huggingface.co/nicolasramos/odooclaw-medium-2.6b-ft)** | GGUF + MLX + Ollama | Higher accuracy on business/finance: **94.2% conversation / 99.5% creation** (1000-case batteries). 2-4x slower and twice the memory of Light. |
| **[OdooClaw Vision](https://huggingface.co/nicolasramos/odooclaw-vision)** | GGUF + mmproj + MLX | Invoice/document extraction straight from PDF, no cloud. **794/800 fields correct** in benchmark. |

MLX mirrors for Apple Silicon: [Light](https://huggingface.co/nicolasramos/odooclaw-light-1.2b-ft-mlx) · [Medium](https://huggingface.co/nicolasramos/odooclaw-medium-2.6b-ft-mlx) · [Vision](https://huggingface.co/nicolasramos/odooclaw-vision-mlx). On Mac, always MLX, never llama.cpp.

**Benchmarks (real hardware, OdooClaw Light 1.2B):** VPS 1 vCPU 20 tok/s · N100 72 · Mac Mini M1 146 · Strix Halo 221 · RTX 5070 Ti 620 · M1 Ultra **643 tok/s**. Less than 1GB of models.

### 📦 One-shot local install

```bash
# Linux (llama.cpp) or Apple Silicon (oMLX/MLX, never llama.cpp on Mac):
# the installer detects the OS and picks the right runtime and model format
curl -sL https://odooclaw.dev/install.sh | bash
```

On Linux the installer builds llama.cpp and downloads the GGUF fine-tunes; on
Apple Silicon it downloads the MLX fine-tunes and points the gateway at oMLX
(install oMLX from https://github.com/jundot/omlx/releases first). It writes
the gateway config for **your hardware** (`127.0.0.1:8082` chat; `:8093` vision
on Linux, both models on `:8082` under oMLX).
Zero API keys. Or deploy the full stack with the [Doodba template v18.0.0](https://github.com/nicolasramos/odooclaw-doodba)
(local AI runtime option included).

### 🔄 Bring Your Own Model (BYOM)

Don't want our models? **No problem — OdooClaw works with any model you already use.**
The gateway is OpenAI-compatible and supports every major provider:

| Local | Cloud |
|---|---|
| llama.cpp · oMLX/MLX · Ollama · vLLM | OpenAI · Anthropic · DeepSeek · Gemini · Groq · OpenRouter · Moonshot · Qwen · NVIDIA · Zhipu |

Just point the gateway at your endpoint (see [Providers & Model Configuration](#providers--model-configuration)):

```json
{
  "agents": { "defaults": { "model_name": "gpt-4o-mini" } },
  "model_list": [
    {
      "model_name": "gpt-4o-mini",
      "model": "openai/gpt-4o-mini",
      "api_base": "https://api.openai.com/v1",
      "api_key": "${OPENAI_API_KEY}"
    }
  ]
}
```

For local deployments we recommend the **LFM3 family** (above). Our fine-tunes
(96.2% conversation, 99.5% creation, 794/800 vision) are the lightweight defaults
the installer fetches. None of them is ever a requirement: any OpenAI-compatible
endpoint works.

### 🧪 Tested before release

- **`go test ./...` green** (51 packages) · Odoo module CI green on branches 16.0/17.0/18.0/19.0/20.0 · cross-repo contract probe (`cmd/e2e-dispatch`) against a live Odoo 18 schema
- CI gate on every branch/PR (GitHub Actions)
- History clean: no secrets, no build artifacts, no junk

---

## ✨ Key Features

- 🪶 **Ultra-Lightweight**: Under 10MB of RAM footprint. It can run on the exact same server as Odoo without impacting performance!
- 🤝 **Odoo Discuss Integration**: Talk to the AI directly from your Odoo chat.
- 🗂️ **Sessions inside Odoo (v1.2.5)**: every conversation has an inspectable session registry (identity, continuity, compaction, transcript) exposed read-only in **Discuss > Sessions**, with a read-only API on the Odoo channel.
- ⏰ **Routines inside Odoo (v1.2.5)**: scheduled tasks owned by an Odoo user, with a management API at `/odooclaw/cron/jobs` and a native **Discuss > Scheduled Tasks** screen to create, pause, resume and delete them.
- 📦 **Artifacts inside Odoo (v1.2.5)**: what the assistant produces (documents, changes, checks, proofs) is stored as an Odoo record tied to its session, with type, role, state and a proof ledger.
- 🏢 **OdooClaw Tower (v1.2.5)**: a 3D office building embedded in Discuss, built from the client's own database, one office per domain or installed app, with live counters, pending lights and chat with the bot from the room. See [TOWER.md](odooclaw/docs/TOWER.md).
- 🔐 **Native Permission Inheritance**: Secure by default. The AI dynamically assumes Odoo user permissions, preventing any bypass of native Security Rights or Record Rules.
- 🧠 **Intelligent ORM Bridge**: High-precision tool execution. The `odoo-mcp` bridge provides modular tools with strict validation, denylist/allowlist controls, and safer mappings for real Odoo ORM operations.
- 🧠 **Dual-Layer Memory (HOT + COLD)**: Keeps current prompt memory behavior while adding scoped historical memory, temporal facts, timeline recall, retrieval explainability, and optional historical markdown import.
- 🧠 **Structured Session Memory (NRA-511)**: Per-session business state (current partner/company/document/module, pending confirmations) + long-term profile (preferences, company) — tools `memory_set_session_state`, `memory_set_pending_confirmation`, `memory_clear_pending`.
- 📚 **Knowledge Base + Tool Retrieval (NRA-515, wired in NRA-3845)**: Persistent SQLite FTS5 KB (`<workspace>/knowledge/kb.sqlite`) with Odoo domain knowledge + retrieval engine that injects only the top 3-5 compact tool schemas (~245 tokens vs ~3,800 full) instead of all 100+. Fed by dropped markdown (`<workspace>/knowledge/**/*.md`, NFC-normalized, incremental), the `knowledge_add` core tool, and the `odooclaw knowledge add|index|search|list` CLI.
- 🏭 **Reproducible Dataset Pipeline (NRA-512)**: repo → parser → metadata → JSONL generator + validator + orchestrator; change a tool → regenerate the dataset.
- 🧾 **4-Layer OCR Pipeline with a Local PP-OCRv6 Engine**: scanned invoices are read on CPU by PP-OCRv6 through RapidOCR (Apache-2.0, `tiny` tier by default: ~6 MB, ~0.7 s/page, ~450 MB RSS) before any vision model, then fiscal block, header and validation with any OpenAI-compatible model as fallback. Up to 10 pages per document, and a PDF holding independent invoices is split by the invoice number each page opens into one bill per invoice (never by page count). Validated 30/31 real supplier invoices with `tiny` (29/31 with `small`); anything that does not close goes to declared review, never invented. See [OCR Local Engine](odooclaw/docs/OCR_LOCAL_ENGINE.md).
- 🧾 **Dynamic Billing Rules (account_dynamic_rules)**: our module amplified with `tax_ids` + `fiscal_position_id` (PR #9 merged in odoo-addons): the tax and fiscal position are decided by Odoo from the OCR invoice JSON, **zero hardcoded taxes**, purely configurable mechanism, backported for Odoo 16.0/17.0/18.0/19.0.
- 🧬 **Self-Improving Skills (v1.2.3+)**: the agent turns what it learned into procedures: `skill_write`, `skill_patch`, `skill_view`, `skill_list`, `skill_rollback` over a versioned SQLite store (`workspace/memory/skills.sqlite`), with a readable mirror in `workspace/skills/learned/`, a one-line index in the prompt and `auto`/`propose` modes. `session_close` can promote a repeatable procedure to a proposed skill; `skill_archive` retires without deleting. See [SELF_IMPROVEMENT.md](odooclaw/docs/SELF_IMPROVEMENT.md).
- 🏗️ **Deterministic Dev Tools (OdooClaw Evolution)**: `dev_view`, `dev_add_field_to_view`, `dev_set_view_field_visibility`, `dev_report`, `dev_automation`, `dev_acl` and `dev_import` build views, QWeb reports, automations, ACLs and CSV imports as generated modules, applied through the `odooclaw_evolution` Odoo module with a ledger-verified apply/rollback.
- 🎯 **Per-Turn Tool Selection**: every message gets a dynamic shortlist (12 tools by default plus a fixed core) scored against the request, with `find_tools` over the full catalog (`tools.selection.mode`).
- 💼 **Business Verbs in `odoo-mcp`**: `odoo_update_by`, `odoo_create_sale_order`, `odoo_create_record`, `odoo_run_action` and `odoo_set_line_quantity` for high-precision writes.
- 📎 **Document Intake**: attachments on Odoo records become vendor bills, contact suggestions or employee expenses, with OCR, classification and validation before anything is written.
- 🔌 **Standalone MCP Server**: [odooclaw-mcp](https://github.com/nicolasramos/odooclaw-mcp) (PyPI: `odooclaw-mcp`) exposes Odoo 18 tools over stdio for any MCP client; the `odooclaw_mcp` Odoo module ships in `odoo-addons` on 16.0/17.0/18.0/19.0.
- 🛠️ **ToolGuard**: tool-call validation wrapper — schema validation + destructive-operation gating, dynamic allowlist from `ir.model` + denied models + escape hatch.
- 💾 **One-Shot Local Installer**: `scripts/setup-local.sh` — llama.cpp (Linux) / oMLX (Apple) + HuggingFace model download + gateway config. Apple Silicon always uses MLX.
- ⚡ **n-gram Speculative Decoding**: `--spec-ngram-mod-n-max 16` — benchmarked +49% tok/s on Linux (NRA-541).
- 🔁 **RLM Acceleration (Context-Rot Resistant)**: For large Odoo datasets, OdooClaw decomposes analysis into recursive Map-Reduce steps (`rlm_partition` -> sub-agents -> `rlm_aggregate`) to keep context clean, improve accuracy, and reduce long-context cost.
- 📄 **Smart OCR & Action Generation**: Automatically scans PDF invoices, extracts data, and creates vendor bills or purchase orders intelligently.
- 💼 **Workforce Ops Tools**: Native tools for attendance, check-in/check-out, task-centric timesheets, daily summaries, missing-timesheet detection, and expense report lifecycle.
- 🧾 **Accounting Ops Tools**: Native tools for bank reconciliation workflows, AR/AP aging, period-close checks, journal entry creation/posting, tax summary, and duplicate bill risk checks.
- 🚗 **OCR Expense Flows**: Attachment-to-expense creation for employee receipts and mileage (`ocr-create-employee-expense`, `ocr-create-mileage-expense`) with dry-run support.
- 🎤 **Voice Messages**: Send and receive voice notes! Supports transcription (STT) and speech synthesis (TTS).
- ⚡ **Asynchronous & Non-Blocking**: Odoo ↔ OdooClaw communication relies on Webhooks ("Fire & Forget"), releasing Odoo workers instantly.
- 🧠 **Segregated Context**: AI memory is independent per channel/user. It doesn't mix private information.
- 🤖 **Integrated MCP Server**: Uses the industry standard Model Context Protocol (MCP) via embedded Python servers, providing `odoo-mcp` (granular Odoo tools with permission-aware execution), `ocr-invoice` (invoice/PO parsing), `whisper-stt` (voice transcription), and `edge-tts` (text-to-speech).
- 🧷 **Reliable Odoo Chat Identity Context**: Odoo Discuss sender context now consistently propagates to `odoo-mcp` calls (including `odoo-mcp` server alias), ensuring correct `sender_id`/company scope in tool execution.
- 🔒 **Private Odoo Reply Routing**: Group mentions can be safely handled with private 1:1 reply targets and user-scoped sessions, preventing cross-user context leakage in shared channels.
- 🧩 **Gemma4 Tool-Calling Compatibility**: Supports Gemma4/OpenAI-compatible endpoints that emit pseudo tool-call content (`<|tool_call>call:...{...}`), including normalization of tool names, nested argument parsing, and automatic conversion to executable tool calls.
- 🛡️ **Secure by Design**: Pre-configured personality (`AGENTS.md`) designed to query, ask for confirmation, and *never* perform critical modifications without explicit permission.

---

## 🚀 Integration Architecture

The integration consists of two parts:
1. **The OdooClaw container**: Acts as the AI Gateway.
2. **The Odoo module (`mail_bot_odooclaw`)**: Intercepts messages in Odoo and sends them to OdooClaw.

### The Communication Flow (Via Webhook)

1. **User writes to OdooClaw**: In Odoo, a user sends a Direct Message (default mode) or, if enabled, mentions `@OdooClaw` in a channel. The module overrides `_message_post` to detect this intent.
2. **Odoo sends an Asynchronous Webhook**: Instead of blocking while waiting for the AI, Odoo sends an HTTP POST JSON payload in the background to the OdooClaw API (`http://odooclaw:18790/webhook/odoo`).
3. **OdooClaw processes it**: The agent evaluates the intent and contacts the LLM provider (OpenAI, Anthropic, vLLM, etc.). The LLM invokes `odoo-mcp` tools from our **internal MCP server** (Python), executing permission-aware Odoo operations (search, read, create, write, safe actions) for the requesting user context.
4. **OdooClaw replies to Odoo**: Once the response is ready, OdooClaw makes an HTTP POST back to the Odoo endpoint (`/odooclaw/reply`), which injects the message into Discuss, impersonating the bot.

### Multi-Database Routing (Important)

If your Odoo instance contains more than one database, configure an explicit target DB for Odoo channel replies:

```env
ODOO_DB=devel
ODOO_DBFILTER=^devel$
ODOOCLAW_CHANNELS_ODOO_TARGET_DB=devel
```

- `ODOOCLAW_CHANNELS_ODOO_TARGET_DB` forces deterministic routing for `/odooclaw/reply` requests.
- `ODOO_DBFILTER` prevents ambiguous DB resolution on the Odoo HTTP side.
- Without these settings in multi-DB setups, Odoo replies may fail with `404`.

---

## 🎤 Voice Messages (STT & TTS)

OdooClaw supports **voice notes** in both directions:

### Receiving Voice Messages (Speech-to-Text)

When a user sends a voice note in Odoo Discuss:
1. The webhook automatically detects the voice attachment
2. OdooClaw uses the `whisper-stt` skill to transcribe the audio
3. The LLM processes the transcribed text and responds

**Transcription Methods:**
- **Faster Whisper** (local): No API key needed, runs on CPU
- **Whisper API** (OpenAI): More accurate, requires `OPENAI_API_KEY`

### Sending Voice Responses (Text-to-Speech)

When the user asks for voice output (e.g., "read this aloud", "voice response"):
1. OdooClaw uses the `edge-tts` skill to generate audio
2. Audio is uploaded to Odoo as an attachment
3. Voice metadata is created for proper playback in Discuss
4. Bot responds with a playable voice note

**Available Voices:**
- Spanish: `es-ES-ElenaNeural`, `es-MX-DaliaNeural`, `es-AR-TomasNeural`
- English: `en-US-JennyNeural`, `en-US-GuyNeural`, `en-GB-SoniaNeural`
- And many more (French, German, Italian, Portuguese, Chinese, Japanese)

### Environment Variables for Voice

```yaml
# For STT (Speech-to-Text)
- OPENAI_API_KEY=${OPENAI_API_KEY}  # Optional, for Whisper API fallback

# For TTS (Text-to-Speech) - No additional config needed
# Edge TTS is free and included by default
```

See [Voice Features Documentation](odooclaw/docs/VOICE_FEATURES.md) for detailed configuration.

---

## 📦 Odoo Modules (`mail_bot_odooclaw`, `odooclaw_tower`, `odooclaw_mcp`, `odooclaw_evolution`, `account_dynamic_rules`)

Both modules live in the dedicated repository: [`github.com/nicolasramos/odoo-addons`](https://github.com/nicolasramos/odoo-addons)  
Each Odoo version lives on its own branch: [`16.0`](https://github.com/nicolasramos/odoo-addons/tree/16.0), [`17.0`](https://github.com/nicolasramos/odoo-addons/tree/17.0), [`18.0`](https://github.com/nicolasramos/odoo-addons/tree/18.0), [`19.0`](https://github.com/nicolasramos/odoo-addons/tree/19.0), [`20.0`](https://github.com/nicolasramos/odoo-addons/tree/20.0).

### `mail_bot_odooclaw` — OdooClaw chat integration

| Version | Repository path | Channel Model |
|---------|-----------------|---------------|
| **Odoo 20** | `odoo-addons` branch [`20.0`](https://github.com/nicolasramos/odoo-addons/tree/20.0/mail_bot_odooclaw) → `mail_bot_odooclaw/` | `discuss.channel` |
| **Odoo 19** | `odoo-addons` branch [`19.0`](https://github.com/nicolasramos/odoo-addons/tree/19.0/mail_bot_odooclaw) → `mail_bot_odooclaw/` | `discuss.channel` |
| **Odoo 18** | `odoo-addons` branch [`18.0`](https://github.com/nicolasramos/odoo-addons/tree/18.0/mail_bot_odooclaw) → `mail_bot_odooclaw/` | `discuss.channel` |
| **Odoo 17** | `odoo-addons` branch [`17.0`](https://github.com/nicolasramos/odoo-addons/tree/17.0/mail_bot_odooclaw) → `mail_bot_odooclaw/` | `mail.channel` |
| **Odoo 16** | `odoo-addons` branch [`16.0`](https://github.com/nicolasramos/odoo-addons/tree/16.0/mail_bot_odooclaw) → `mail_bot_odooclaw/` | `mail.channel` |

> **Note**: Odoo 18 renamed `mail.channel` to `discuss.channel` and changed the member relationship structure; Odoo 19 and 20 keep `discuss.channel`. Each version's module handles these differences automatically.

Inside Odoo, `mail_bot_odooclaw` adds four screens under **Discuss**: **Sessions** (read-only session mirror), **Scheduled Tasks** (routines mirror), **Artifacts** and **La Torre** (with `odooclaw_tower`).

### `odooclaw_tower` - the 3D tower in Discuss (v1.2.5)

The building from the release: one office per domain and per installed app, live counters from the database, pending lights and rings, HUD filters, chat with the bot from the room, and configurable alerts and «Ir a ...» shortcuts per room in Settings. Available on branches 16.0, 17.0, 18.0, 19.0 and 20.0. Read [`odooclaw_tower/README.md`](https://github.com/nicolasramos/odoo-addons/blob/18.0/odooclaw_tower/README.md).

### `account_dynamic_rules` — dynamic billing rules (Next Generation)

The billing module that powers the **Next Generation OCR flow** (Odoo 16.0/17.0/18.0/19.0):

- **Amplified with `tax_ids` + `fiscal_position_id`** ([PR #9](https://github.com/nicolasramos/odoo-addons/pull/9), merged on branch `18.0`)
- The tax and **fiscal position are decided by Odoo from the OCR invoice JSON**, **zero hardcoded taxes**, purely configurable mechanism
- Backported for Odoo 16.0/17.0/18.0/19.0, same behavior on every version
- Lives at `odoo-addons` branch [`18.0`](https://github.com/nicolasramos/odoo-addons/tree/18.0/account_dynamic_rules) → `account_dynamic_rules/`

### `odooclaw_evolution` + `odooclaw_mcp`

The gateway's dev tools (`dev_view`, `dev_report`, `dev_automation`, `dev_acl`, `dev_import`) apply generated modules through **`odooclaw_evolution`**, which keeps an apply/rollback ledger. **`odooclaw_mcp`** is the Odoo-side MCP support module (a dependency of `mail_bot_odooclaw` from 19.0 on). Both ship in `odoo-addons` on branches 16.0/17.0/18.0/19.0/20.0.

### Proactive assistance (`mail_bot_odooclaw_*`)

The bot can open a private chat when a user lands on a screen where it has
something useful to say — for example "you have 12 draft invoices, want me to
show you how to post them in bulk?".

**It is off by default.** An assistant that starts talking unasked should be an
explicit decision, not something a deploy switches on by accident.

> **Deep dive:** `odooclaw/docs/PROACTIVE-ASSISTANCE.md` explains the design in
> full — why the trigger is deterministic rather than a RAG lookup, the reply
> token, the audience rule, and every bug the verification found. This section is
> the practical guide: how to feed it and how to extend it.

#### How it works

Three separate problems, and only the third involves the model:

| # | Problem | Question | Where it lives |
|---|---------|----------|----------------|
| 1 | **Trigger** | *When* does it speak? | Counted in Odoo — deterministic |
| 2 | **Knowledge** | *What* does it know? | Playbooks in the FTS5 knowledge base |
| 3 | **Delivery** | *How*, with permission? | Private chat + anti-nuisance policy |

The model does **not** decide when to speak; it phrases the message. With small
local models, "you decide when to interrupt" produces an assistant that speaks
when it should not and stays silent when it should.

The flow, end to end:

1. A user opens a screen. Odoo resolves which **area** that screen belongs to
   (`mail.odooclaw.area`, matched on action → view → model).
2. Odoo counts the records matching that area's **counters** (plain Odoo
   domains, e.g. "draft customer invoices").
3. Odoo asks the engine: `POST /odooclaw/signal` with the counters and the user.
4. The engine answers `speak` + `reason` + `message`. It applies the audience
   check, the invitation rule and the anti-nuisance policy.
5. If the answer is `speak`, **Odoo posts the message itself**, inside the
   request scope of the user who triggered it.

Step 5 matters: the engine never delivers. There is no window where a suggestion
arrives after the user has logged out, and the route cannot write to a business
record — only to the bot's own private chat with that user.

#### Who receives it

**Any internal user.** Not a chosen group. Portal users, the public user and
archived users are excluded. In Odoo that boundary is the standard `share`
field (`share = False` and `active = True`).

The classification **fails closed**: a user the payload does not classify is
treated as NOT eligible. A missing field silences the feature rather than
exposing figures to the wrong person.

#### Modules

The base module depends only on `mail`; the functional knowledge ships in
per-area modules you install as needed:

| Module | Depends on | Ships |
|--------|-----------|-------|
| `mail_bot_odooclaw` | `mail` | Engine: area model, routes, audience |
| `mail_bot_odooclaw_account` | `+ account` | Accounting |
| `mail_bot_odooclaw_sale` | `+ sale_management` | Sales |
| `mail_bot_odooclaw_crm` | `+ crm` | CRM |
| `mail_bot_odooclaw_purchase` | `+ purchase` | Purchase |
| `mail_bot_odooclaw_stock` | `+ stock` | Inventory |
| `mail_bot_odooclaw_hr` | `+ hr_holidays` | Human resources |
| `mail_bot_odooclaw_expense` | `+ hr_expense` | Expenses |
| `mail_bot_odooclaw_project` | `+ project` | Projects |
| `mail_bot_odooclaw_fleet` | `+ fleet` | Fleet |

This split is deliberate: a generic Discuss integration must not carry
Accounting knowledge, and an area whose module is absent simply stays silent.

Installing one area gives you that area's counters *and* its tests, so a module
you do not use costs you nothing. CRM is separate from Sales on purpose: the
model is different (`crm.lead`, not `sale.order`) and the person who lives in
the pipeline is not the person who lives in quotations. `sale_management` does
not depend on `crm`, so bundling them would force CRM on every sales install.

#### Configuration

```bash
ODOOCLAW_ODOO_PROACTIVE_ENABLED=true          # mount the signal endpoint
ODOOCLAW_ODOO_PROACTIVE_STORE_PATH=...        # default: <workspace>/proactive.db
```

The store is the anti-nuisance state (who was already invited, cooldowns, daily
counts). It **must** be on persistent storage: on a tmpfs a restart would
re-invite every user, including those who already declined.

#### Adding a new area — it is data, not code

No Go, no Python, no release of the engine. Create a `mail.odooclaw.area` row
(or add one to your own module) with two things:

- `model_name` — the model whose screen belongs to this area, e.g. `sale.order`.
- `signal_definition` — a JSON object mapping a signal key to the counter:

```json
{"draft_quotations": {"model": "sale.order",
                      "domain": [["state", "=", "draft"]]}}
```

Then add the playbook, which is what the assistant actually says. Two options:

- **In the knowledge base** (recommended, no code): add an entry to the FTS5 KB
  with `area` metadata matching the area key. This is the supported path and
  survives upgrades.
- **In the engine** — `pkg/proactive/playbooks.go`, for defaults you want to
  ship with the binary. Each playbook declares `SignalKey` (must match the
  counter key), `MinCount` (threshold) and `Template` (the sentence, with `{n}`
  for the count).

The counter key is the contract between the two halves: the key in
`signal_definition` must match a `SignalKey` in the engine, or the signal can
**never** fire. A Go test (`TestEveryShippedAreaCounterHasAPlaybook`) pins this
per area and names the orphan counter when it breaks.

##### Dates that must not rot: `$today`

An overdue counter needs "before today", and a literal date only reads
correctly on the day you write it:

```json
{"overdue_tasks": {"model": "project.task",
                   "domain": [["date_deadline", "<", "$today"]]}}
```

`$today` is replaced with today's date at count time, anywhere in the domain.
Use it for anything that means "already passed" — a hardcoded date silently
turns an overdue counter into a wrong one, and a wrong count is not an error.

> **Pitfalls, all silent.** Every one of these produces *no* error message; the
> counter just returns 0 or a number nobody can trust.
>
> 1. The text of `signal_definition` is parsed by the application code with
>    **`json.loads`**, so inside it you write JSON literals — `true`/`false`,
>    not `True`/`False`. (The `__manifest__.py` is the opposite: Python
>    `literal_eval`, so there you use `True`/`False`.)
> 2. `signal_definition` sits inside XML, so `<` must be escaped as `&lt;`.
> 3. A domain naming a field, a state or a module that does not exist returns
>    **0 forever**: the user is simply never told, with no error anywhere.
> 4. A field that is `store=False` is generally **not searchable**, and a domain
>    using one raises or matches nothing. Three that bite, all measured on real
>    Odoo 18: `project.project.task_count`, `fleet.vehicle` odometer, and
>    `hr.expense.is_editable`. The occasional exception proves the rule:
>    `crm.lead.activity_date_deadline` is `store=False` but searchable, because
>    it is computed from the related activities.
> 5. Fields you assume exist often do not. `project.project` has **no `state`**
>    (it uses `stage_id`, and "closed" is `stage_id.fold = true`);
>    `project.task.user_id` does **not** exist (it is `user_ids`). Both raise on
>    search, but a wrong *value* — a state that no longer exists — matches
>    nothing and returns 0 in silence.
>
> Always verify a new counter in both directions — a record that must match
> moves it, and one that must not leaves it unchanged. A domain that returns 0
> is not proof of anything; it is what a broken domain looks like too.

#### Testing a new area

Each area module ships tests asserting its counters in both directions. Run
them with:

```bash
odoo -d <db> -i <module> \
     --test-enable --test-tags /<module> --stop-after-init --without-demo=all
```

`--without-demo=all` matters: it is the closest thing to a real database. And
check the run actually reports a **non-zero** number of tests — a filter that
matches nothing exits 0 and looks green.

> **Sharing a test base class: set `allow_inherited_tests_method = True`.**
> Odoo's loader reads `test_case_class.__dict__`, so test methods a class
> *inherits* are invisible. If your area modules share a base class, without
> this flag the whole suite reports `0 tests, 0 failed` and exits 0 — a green
> that proves nothing, because nothing ran.

> **Docker on macOS with Colima: check the bind mount is not empty.** Colima only
> mounts the directories declared in `~/.colima/default/colima.yaml`, and a path
> outside that list is mounted as an **empty directory with no error**. Odoo then
> reports `invalid module names, ignored: <module>` and exits 0 with `0 tests`,
> which reads exactly like a passing run. Before trusting a result, assert the
> mount is non-empty (for example `ls` the addon inside the container).

> **The disk can fill and kill the database mid-run.** On Colima, Docker's data
> root lives on its own small device (here `/dev/vdb1`, 20G) *separate from the
> VM's root*, so `df /` looks healthy while Postgres dies with
> `could not create directory "base/...": No space left on device`. The symptom
> is a connection error, not a disk error. Check the right filesystem
> (`colima ssh -- df -h /var/lib/docker`) and reclaim with `docker rmi` on images
> no container uses — it refuses to delete anything in use, so it is safe.

Because two unrelated faults — the empty mount and the mis-matched test filter —
both present as `0 tests, 0 failed, exit 0`, do not read that summary by eye.
A wrapper that asserts the mount is non-empty *and* `tests > 0`, and fails loudly
otherwise, turns a silent pass into a real one:

```bash
# run_area_tests.sh — refuses to report success on a vacuous run
count=$(docker run --rm -v "$BASE/$MODULE:/probe:ro" --entrypoint bash "$IMAGE" \
        -c 'ls /probe 2>/dev/null | wc -l')
[ "${count:-0}" -ge 3 ] || { echo "mount vacio"; exit 1; }
# ... run, then:
grep -qiE "invalid module" "$LOG" && { echo "modulo ignorado"; exit 1; }
tests=$(grep -oE 'of [0-9]+ tests' "$LOG" | tail -1 | grep -oE '[0-9]+')
[ "${tests:-0}" -gt 0 ] || { echo "verde vacuo"; exit 1; }
```

Two habits make this cheap. Run one module per container: back-to-back
`docker run` calls hit a mount race and report `invalid module names` even when
the module is fine. And verify a counter by **mutation** — break the domain on
purpose and confirm the test goes red; a test that stays green when the code is
wrong is not a test.

### Installation in Odoo

Two automated routes, both in [`scripts/`](scripts/) and fully documented in
the **[Installation Guide](odooclaw/docs/INSTALL_GUIDE.md)** (env vars,
troubleshooting, uninstall):

**Route A — existing Doodba stack** (run from the Doodba project root):

```bash
bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_doodba.sh) \
  --yes --odoo-version 18.0
```

**Route B — existing native Odoo** (non-Doodba; patches `addons_path` with a
timestamped backup, generates the gateway compose file, never restarts your
Odoo, and is reversible with `--uninstall`):

```bash
bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_native.sh) \
  --yes --odoo-version 18.0 --odoo-conf /etc/odoo/odoo.conf
```

Both scripts support `--help`, `--version`, `--dry-run` and `--yes`, and
target Odoo **16.0 / 17.0 / 18.0 / 19.0** (they clone the matching
`odoo-addons` branch). Measured on fresh dedicated databases (2026-12-13):
16.0 ✅, 17.0 ✅, 18.0 ✅ and 19.0 ✅ install cleanly. 18.0 needed an upstream
fix in `odooclaw_mcp@18.0` (declared dependencies, tracked as NRA-6302 and
fixed in `odoo-addons#101`); the fresh-database install was re-measured after
that fix. The exact measured matrix lives in the
[Installation Guide](odooclaw/docs/INSTALL_GUIDE.md).

Manual route (no script):

1. Spin up your Odoo environment (for instance, using Doodba).
2. Get the `mail_bot_odooclaw` module:
   - Clone `https://github.com/nicolasramos/odoo-addons.git` (branch `16.0`, `17.0`, `18.0` or `19.0`) and add it to your addons path.
3. Enable **Developer Mode** in Odoo (Settings -> Activate the developer mode).
4. Go to **Apps**, click on "Update Apps List".
5. Search for `OdooClaw` and install the **OdooClaw AI Bot** module.
6. **Additional Configuration:** Go to Settings > Technical > System Parameters and verify/create the key `odooclaw.webhook_url` with the value `http://odooclaw:18790/webhook/odoo`.

---

## 🐳 Deployment with Doodba (Docker Compose)

You can easily integrate OdooClaw into your Doodba stack. Here is an example of how to set up your `docker-compose.yml` (or `prod.yaml` / `devel.yaml`):

```yaml
version: "2.4"

services:
  odoo:
    # Your normal Odoo Doodba configuration...
    depends_on:
      - db
    networks:
      default:

  odooclaw:
    build:
      context: ./odooclaw # Path to OdooClaw source code
      dockerfile: docker/Dockerfile # Required for Doodba integration
    env_file:
      - .docker/odooclaw.env # Dedicated least-privilege Odoo technical user
    restart: unless-stopped
    environment:
      # Credentials for Odoo XML-RPC connection
      - ODOO_URL=http://odoo:8069
      - ODOO_DB=${POSTGRES_DB:-devel}
      
      # LLM Configuration
      - ODOOCLAW_AGENTS_DEFAULTS_PROVIDER=openai
      - ODOOCLAW_AGENTS_DEFAULTS_MODEL=gpt-4o
      - ODOOCLAW_PROVIDERS_OPENAI_API_KEY=${OPENAI_API_KEY}
      - ODOOCLAW_PROVIDERS_OPENAI_API_BASE=${OPENAI_API_BASE:-https://api.openai.com/v1}
      
      # Odoo Channel Configuration (Gateway)
      - ODOOCLAW_CHANNELS_ODOO_ENABLED=true
      - ODOOCLAW_CHANNELS_ODOO_WEBHOOK_HOST=0.0.0.0
      - ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PORT=18790
      - ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PATH=/webhook/odoo
      - ODOOCLAW_CHANNELS_ODOO_TARGET_DB=${POSTGRES_DB:-devel}
      - ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS=false # Recommended default: DM-only
    volumes:
      # Persistent volume for memory, configs, and OdooClaw local DB
      - odooclaw_data:/home/odooclaw/.odooclaw
    depends_on:
      - odoo
    networks:
      - default

volumes:
  odooclaw_data:
```

### Credentials Management (`.env`)

It is imperative to use environment variables (e.g., in `.docker/odoo.env`) to inject your keys securely:

```env
OPENAI_API_KEY="sk-your-api-key"
# Optional, if using LMStudio, vLLM or other OpenAI-compatible APIs:
# OPENAI_API_BASE="http://your-local-llm:1234/v1"

# Dedicated internal user with only the OdooClaw Delegated RPC group:
ODOO_USERNAME="odooclaw_service"
ODOO_PASSWORD="your-strong-password-or-odoo-api-key"
```

Never configure OdooClaw with a general-purpose administrator. See
[Odoo Technical User for Delegated MCP Access](odooclaw/docs/ODOO_TECHNICAL_USER.md).

### Doodba 18 Dev/Test (Practical Local Flow)

If your local Doodba project is in a path like `/Users/nramos/DEV/doodba-18`, this is the recommended open-source friendly flow:

1. Keep OdooClaw source in your Doodba workspace so Compose can build it.
2. Add `odooclaw` service to `devel.yaml` (or `prod.yaml`) with internal URL `ODOO_URL=http://odoo:8069`.
3. Store secrets in `.docker/odoo.env` (never commit API keys).
4. Set Odoo system parameter `odooclaw.webhook_url` to `http://odooclaw:18790/webhook/odoo`.
5. Rebuild only changed services:

```bash
docker compose build odoo odooclaw
docker compose up -d odoo odooclaw
docker compose logs -f odooclaw
```

For complete Doodba setup guides:
- English: `odooclaw/docs/GUIDE_DOODBA_SETUP_EN.md`
- Spanish: `odooclaw/docs/GUIA_DOODBA_PUESTA_EN_MARCHA_ES.md`

## 🔗 Related Projects

- 🦐 **[OdooClaw](https://github.com/nicolasramos/odooclaw)**: this repository (AI gateway + agent)
- 📱 **[OdooClaw App](https://github.com/nicolasramos/odooclaw-app)**: Flutter mobile client (chat, artifacts, jobs, embedded Odoo)
- 🔌 **[OdooClaw MCP](https://github.com/nicolasramos/odooclaw-mcp)**: standalone MCP server for Odoo 18 over stdio (PyPI: `odooclaw-mcp`)
- 📦 **[OdooClaw Doodba Template](https://github.com/nicolasramos/odooclaw-doodba)**: stable deployment (v18.0.0) with **Local AI runtime option**
- 🧩 **[Odoo Addons](https://github.com/nicolasramos/odoo-addons)**: `mail_bot_odooclaw` + area modules, `account_dynamic_rules`, `odooclaw_evolution`, `odooclaw_mcp` (Odoo 16.0/17.0/18.0/19.0)
- 🤗 **[HuggingFace Models](https://huggingface.co/nicolasramos)**: OdooClaw Light 1.2B (GGUF/MLX/Ollama) + Medium 2.6B (GGUF/MLX/Ollama) + OdooClaw Vision (GGUF/MLX)
- 🌐 **[odooclaw.dev](https://odooclaw.dev)**: project website · **[nramos.dev](https://nramos.dev)**: blog and documentation

### Odoo Privacy Modes (Recommended)

- **DM-only (default and recommended):**
  - `ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS=false`
  - Group mentions are ignored; only direct messages trigger the assistant.

- **Group mentions enabled (advanced mode):**
  - `ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS=true`
  - Group mentions are accepted.
  - Odoo module provides private reply targets so responses can still be posted in a user↔bot private chat.
  - Session scope is isolated per requesting user for those interactions.

### Browser Copilot in Doodba (Phase 1 MVP)

Browser extension availability:

- Firefox Add-ons: [OdooClaw Browser Copilot](https://addons.mozilla.org/addon/odooclaw-browser-copilot/)
- Chrome Web Store: [OdooClaw Browser Copilot](https://chromewebstore.google.com/detail/odooclaw-browser-copilot/lnmdgafmodbhnaijnllfcoabfofdffkc)

To enable the new browser-copilot module in the same dev/test stack:

1. Start backend from project root:

```bash
docker compose -f "odooclaw/browser_copilot/docker-compose.browser-copilot.yml" up --build
```

2. Configure extension popup:
    - Backend URL: `http://127.0.0.1:8765`
    - Token: same value as `BROWSER_COPILOT_TOKEN`

   Browser support currently documented for:
   - Firefox Add-ons (public listing)
   - Chrome Web Store (public listing)
   - Firefox local development (load temporary add-on)

   See `browser_extension/README.md` for browser-specific install steps.

3. Keep secure defaults in phase 1:
   - `BROWSER_COPILOT_READ_ONLY=true`
   - allowlisted domains only
   - explicit user confirmation before action execution

4. Validate end-to-end:

```bash
./odooclaw/browser_copilot/scripts/smoke_test.sh
```

See full backend and extension documentation:
- `odooclaw/browser_copilot/README.md`
- `browser_extension/README.md`
- `odooclaw/docs/BROWSER_COPILOT_DOODBA_SETUP.md`
- `odooclaw/docs/BROWSER_EXTENSION_DISTRIBUTION.md`
- `odooclaw/docs/DOODBA_MINIMAL_STACK_EXAMPLE.md`

Copy/paste-ready baseline files for Doodba are available in:

- `examples/doodba/prod.odooclaw-browser-copilot.redis.yaml`
- `examples/doodba/odoo-env-odooclaw-browser-copilot.example`
- `examples/doodba/config.odooclaw.minimal.example.json`

### 3. Configuration Files

To facilitate its use in different environments (Docker/Doodba or local binaries), OdooClaw offers two ways to configure it:

1. **`odooclaw/.env.example`** (Recommended for Doodba / Docker Compose):
   - Shows how to inject settings directly via **environment variables** (e.g.: `OPENAI_API_KEY`).
   - In a Doodba environment, simply copy the contents of `.env.example` into your `.docker/odoo.env` file or your main server's environment file.
   - It is the safest approach to keep passwords (like the Odoo API Key and your LLM provider key) secure and portable.

2. **`odooclaw/config/config.example.json`** (Local Deployments / Binaries):
   - It is the structured template with **all the complete configuration** for OdooClaw.
   - Defines providers, sandbox rules, chat channels (Discord, Telegram, Odoo), web search, and scheduled tasks (`cron`).
   - When you run OdooClaw without Docker, it reads from `~/.odooclaw/config.json` by default. You should copy this example file to that path and edit it with your keys.
   - *Note: Docker environment variables will always take precedence over the `config.json` file.*

---

## 💻 Usage Modes

### 1. Server/Gateway (Recommended)
The container starts by default in gateway mode (`odooclaw gateway`). It listens on port `18790` waiting for webhooks from the Odoo chat.

### 2. CLI "One-Shot" Mode (Quick Testing)
Since you are running OdooClaw as a container within a `docker-compose` environment (like Doodba), you can execute queries directly in the terminal by attaching to the running container and using the agent mode:

```bash
# Test the Odoo skill from the terminal
docker compose exec odooclaw odooclaw agent -m "Tell me what Odoo version is running and verify the connection"

# Enter interactive terminal mode
docker compose exec odooclaw odooclaw agent
```

<img src="odooclaw/assets/screenshots/odooclaw_termina.png" alt="OdooClaw Terminal" width="800">

---

## ⚙️ Configuration Deep Dive

While the `.env.example` provides a quick way to configure OdooClaw for Docker, the core engine relies on a rich configuration system inherited and adapted from PicoClaw.

### Workspace Layout

OdooClaw stores its data in the configured workspace (default inside Docker: `/home/odooclaw/.odooclaw/workspace`):

```text
.odooclaw/workspace/
├── sessions/          # Conversation sessions and history for Odoo users
├── memory/            # Long-term vector memory 
├── state/             # Persistent state (last channel, etc.)
├── skills/            # Custom skills (like odoo-mcp)
├── AGENTS.md          # AI personality and strict Odoo directives
├── HEARTBEAT.md       # Periodic task prompts (checked every 30 min)
├── IDENTITY.md        # Agent identity (Odoo Assistant)
├── SOUL.md            # Agent soul and values
└── USER.md            # User preferences and expectations
```

### Heartbeat (Periodic Tasks)

OdooClaw supports periodic background tasks via `HEARTBEAT.md`. Disabled by default
to avoid unnecessary token consumption. Enable with:

```env
ODOOCLAW_HEARTBEAT_ENABLED=true
ODOOCLAW_HEARTBEAT_INTERVAL=30  # minutes, minimum 5
```

### 🔒 Security Sandbox

Because OdooClaw can execute terminal commands and write files, it runs in a sandboxed environment by default to ensure it doesn't accidentally mess with your host system files. 

- **Protected Tools**: Tools like `read_file`, `write_file`, and `list_dir` are restricted to the workspace folder.
- **Exec Protection**: Even if you disable the sandbox, the `exec` tool proactively blocks dangerous patterns like `rm -rf`, formatting commands, system shutdown commands, or fork bombs.

### Providers & Model Configuration

OdooClaw uses a **model-centric** configuration approach (`model_list` in `config.json`). You simply specify the `vendor/model` format to add new providers—**zero code changes required!**

This allows incredible flexibility for your ERP, such as using lightweight local models for easy queries to save costs, and falling back to massive models for complex data analysis.

**All Supported Protocol Prefixes** (the `model` field is `protocol/model-id`):
`openai/` (default), `anthropic/`, `litellm/`, `openrouter/`, `groq/`, `zhipu/`, `gemini/`, `nvidia/`, `ollama/` (Local), `moonshot/`, `shengsuanyun/`, `deepseek/`, `cerebras/`, `volcengine/`, `qwen/`, `vllm/` (Local), `mistral/`. CLI-protocol providers: `claude-cli/`, `codex-cli/`, `github-copilot/`, `antigravity/`.

#### Example: Local Ollama Model
If you want to use a 100% free and local model hosted on your server alongside Odoo, you can easily point OdooClaw to it:

```json
{
  "model_list": [
    {
      "model_name": "llama3.1",
      "model": "ollama/llama3.1",
      "api_base": "http://host.docker.internal:11434/v1"
    }
  ],
  "agents": {
    "defaults": {
      "model_name": "llama3.1"
    }
  }
}
```

#### Load Balancing
If you manage a huge Odoo instance with hundreds of users querying the AI, you can configure multiple API keys/endpoints for the same model name, and OdooClaw will automatically **round-robin** between them to prevent rate-limiting!

### Engram Internal Memory

OdooClaw can use Engram as an internal strategic-memory backend for durable knowledge such as architecture decisions, bug fixes, discoveries, conventions, and stable preferences.

Engram should be configured as an **internal MCP server**: connected through `engram mcp`, but excluded from global MCP tool registration. This keeps raw `mem_*` tools away from the LLM and exposes only OdooClaw's controlled `memory_save_strategic` path.

See `odooclaw/docs/tools_configuration.md` for the full configuration example.

For Docker/Doodba deployments, install a pinned Engram release binary inside the OdooClaw image and enable it explicitly with `ODOOCLAW_ENGRAM_ENABLED=true`. See [Engram Internal Memory in Docker/Doodba](odooclaw/docs/ENGRAM_DOCKER_DOODBA.md).

---

## 🛠️ MCP Server and Skills

One of the most advanced features of OdooClaw is its use of the [Model Context Protocol (MCP)](https://modelcontextprotocol.io/). We include MCP servers that expose vital tools to the AI:

### Core Skills

| Skill | Description |
|-------|-------------|
| `odoo-mcp` | Modular Odoo tools (`odoo_search`, `odoo_read`, `odoo_create`, `odoo_write`, safe actions) with strict permission context and denylist/allowlist security |
| `ocr-invoice` | Parse and extract structured data from PDF/Image documents |
| `rlm-utils` | Partition and aggregate large datasets for recursive long-context analysis |

### Voice Skills

| Skill | Description |
|-------|-------------|
| `whisper-stt` | Transcribe voice messages (Faster Whisper local + Whisper API fallback) |
| `edge-tts` | Generate voice responses using Microsoft Edge TTS |

By relying on the MCP standard, these servers run isolated and dynamically inject their capabilities into the LLM on every interaction.

### Why RLM in OdooClaw?

RLM (Recursive Language Models) is used as a practical inference strategy for ERP workloads where a single prompt can include hundreds of records or large attachments. Instead of pushing everything into one giant context, OdooClaw applies context-centric decomposition:

1. **Decompose**: Fetch data, split into chunks with `rlm_partition`.
2. **Map**: Process each chunk in parallel with sub-agents (`spawn` / `subagent`).
3. **Reduce**: Merge outputs using `rlm_aggregate` and produce a final answer.

Benefits in production:

- Better robustness against context rot on long conversations.
- Lower token pressure and more predictable latency/cost.
- Higher precision for analytical tasks (invoices, journals, stock moves, large order lists).

Recommended chunk sizing (starting point):

| Workload | Typical records | Suggested `chunk_size` | Why |
|---|---:|---:|---|
| Invoice/PO quick checks | 50-300 | 20-40 | Fast map phase with low overhead |
| Accounting analysis | 300-2,000 | 50-100 | Good cost/latency balance |
| Very large audits | 2,000+ | 100-200 | Fewer sub-calls while preserving context hygiene |

### Reproducible benchmark: single-pass vs RLM

Use `odooclaw/scripts/benchmark_rlm.py` to compare:

- **Latency** (`mean_latency_s`)
- **Cost proxy** (`mean_total_tokens`, `mean_cost_usd`)
- **Quality** (`exact_match_rate`, `mean_abs_error`)

Example:

```bash
python3 odooclaw/scripts/benchmark_rlm.py \
  --api-base "https://api.openai.com/v1" \
  --api-key "$OPENAI_API_KEY" \
  --model "gpt-4o-mini" \
  --sizes 100 500 2000 \
  --repeats 3 \
  --chunk-size 100 \
  --input-cost-per-1m 0.15 \
  --output-cost-per-1m 0.60
```

The script prints JSON summary per mode/size so you can track if RLM improves robustness as context grows.

---

## 🧠 Behavior Configuration (Workspace)

OdooClaw extracts its personality and rules from the `workspace/` folder. The files have been adjusted to suit an ERP environment:

- **`AGENTS.md` (Strict Directives)**: Instructed to **NEVER delete or critically modify** an Odoo record without first showing a summary and demanding an explicit "Yes" from the user.
- **`USER.md` (User Profile)**: Assumes it is talking to employees/operators of an ERP. Formats its results in clean Markdown and gets straight to the point.
- **`SOUL.md` (Alignment)**: Has a cautious personality; prefers to admit it can't find a piece of data rather than making it up (zero hallucinations).

If you need to "reset" the brain or wipe a user's vector memory, simply delete or purge the `odooclaw_data` volume.

---

## 📚 Additional Documentation

Deeper configuration (alternative providers like Anthropic, Ollama, etc., troubleshooting, and advanced setups) can be found in the `/odooclaw/docs/` directory:

- [Main Documentation](odooclaw/docs/README.md)
- [General Configuration (JSON)](odooclaw/docs/CONFIGURATION.md)
- [Voice Features (STT/TTS)](odooclaw/docs/VOICE_FEATURES.md)
- [SQLite + Historical Memory](odooclaw/docs/SQLITE_MEMORY.md)
- [Odoo Chat Memory QA Guide](odooclaw/docs/ODOO_CHAT_MEMORY_QA.md)
- [Changelog](odooclaw/docs/CHANGELOG.md)
- [General Troubleshooting](odooclaw/docs/troubleshooting.md)
- [Antigravity Auth and Usage](odooclaw/docs/ANTIGRAVITY_USAGE.md)

Furthermore, OdooClaw can integrate with **Telegram, Discord, Slack, WhatsApp and WeCom** alongside Odoo. See [Channels](odooclaw/docs/CHANNELS.md) for the credentials, the `allow_from` allowlist and the group-chat trigger rules.

---

## 🛠️ Architecture and Technical Documentation

OdooClaw shares the ultra-lightweight architectural principles of its predecessor PicoClaw, but extends them significantly for the ERP ecosystem:

- **Core Engine**: Written in Go (1.25+), compiling to a single standalone binary.
- **Event Bus**: An internal `bus` package decouples the Odoo webhooks from the LLM execution, allowing true asynchronous background processing.
- **Routing & Memory**: Channels route conversations seamlessly. Each user/thread gets isolated context to avoid data contamination between different Odoo records. Memory uses a HOT operational layer plus a scoped COLD historical layer with temporal facts and explainability tools.
- **Skills Framework (MCP)**: Native support for the *Model Context Protocol*, allowing you to plug any external Python/Node script securely.

For an in-depth look at the architecture, please refer to the [Design Documentation](odooclaw/docs/design/ARCHITECTURE.md).

---

## 📚 Documentation

Guides for running and extending OdooClaw locally:

- **[Local Setup](odooclaw/docs/LOCAL_SETUP.md)** — one-shot installer: llama.cpp (Linux) / oMLX (Apple), model download from HuggingFace, gateway config, n-gram speculative flags.
- **[Installation Guide](odooclaw/docs/INSTALL_GUIDE.md)** — Odoo module installers (`install_doodba.sh` / `install_native.sh`): measured 16–19 support matrix, env vars, dry-run, uninstall, troubleshooting.
- **[Channels](odooclaw/docs/CHANNELS.md)** — Telegram, Discord, Slack, WhatsApp, WeCom, Feishu, DingTalk, LINE, QQ, OneBot and the Odoo channel: credentials, `allow_from`, group triggers.
- **[Command Reference](odooclaw/docs/COMMANDS.md)** — every subcommand and flag: gateway, agent, cron, knowledge, skills, session, auth, onboard, migrate.
- **[Operations](odooclaw/docs/OPERATIONS.md)** — start, stop, systemd, Docker, health endpoints, safe update and backup.
- **[Memory System](odooclaw/docs/MEMORY.md)** — layered memory: HOT/COLD (SQLite), structured session memory (NRA-511), long-term profile, memory tools.
- **[Sessions](odooclaw/docs/SESSIONS.md)**: session registry, identity and compaction, read-only sessions API and the Odoo Sessions screen.
- **[Routines](odooclaw/docs/CRON_JOBS.md)**: scheduled tasks, the CLI, the `/odooclaw/cron/jobs` management API and the Odoo Scheduled Tasks screen.
- **[Artifacts](odooclaw/docs/ARTIFACTS.md)**: artifact types, roles, lifecycle, proofs, retention and API.
- **[OdooClaw Tower](odooclaw/docs/TOWER.md)**: the 3D tower in Discuss: rooms, HUD, chat, alerts and shortcuts.
- **[Knowledge Base & Tool Retrieval](odooclaw/docs/KNOWLEDGE_RETRIEVAL.md)** — KB + retrieval engine (NRA-515): top-3-5 compact tool schemas, synonym rewriter, Odoo domain knowledge.
- **[Models](odooclaw/docs/MODELS.md)**: canonical models, LFM3 recommendation, how to change/swap models, HF publishing convention (GGUF + MLX + Ollama), acceleration.
- **[ToolGuard](odooclaw/docs/toolguard.md)** — tool-call validation wrapper: schema checks + destructive-operation gating.
- **[Dataset Pipeline](scripts/dataset_pipeline/README.md)** — reproducible training dataset generation (NRA-512).
- **[OCR Invoice Pipeline](odooclaw/workspace/skills/ocr-invoice/README.md)** — 4-layer invoice extraction (local PP-OCRv6 → fiscal → header → validation).
- **[OCR Local Engine](odooclaw/docs/OCR_LOCAL_ENGINE.md)** — PP-OCRv6 on CPU, tiers, page cap, multi-invoice splitting and its measured results.
- **[Self-Improving Skills](odooclaw/docs/SELF_IMPROVEMENT.md)**: skill_write/skill_patch/skill_rollback, versioned `skills.sqlite`, learned mirror, auto/propose modes.
- **[LFM Tool Calling](odooclaw/docs/LFM_TOOL_CALLING.md)**: native tool-calling contract for LFM2.5 models and the JSON wrapper fallback.
- **[Official Update Script](odooclaw/docs/ODOOCLAW_OFFICIAL_UPDATE.md)**: safe updater for repository-managed deployments.
- **[Changelog](odooclaw/docs/CHANGELOG.md)**: release history up to v1.2.5.

---


> **Fork Notice**: This project is a fork of [PicoClaw](https://github.com/sipeed/picoclaw) created by [Sipeed](https://github.com/sipeed). We have deeply modified and adapted it to integrate natively with **Odoo ERP** using asynchronous webhooks and a dedicated communication channel. The PicoClaw legacy gives OdooClaw its ultra-lightweight Go engine: under 10MB of RAM, boots in under 1 second, runs on x86/ARM/RISC-V — so it fits inside any Odoo deployment without cannibalizing ERP resources.

## ⚖️ License and Credits

This project is distributed under the **MIT** license.

- **OdooClaw** and its Odoo native integration have been developed by **Nicolás Ramos** and the OdooClaw contributors.
- It is a deeply adapted **fork** of [PicoClaw](https://github.com/sipeed/picoclaw) by Sipeed.
- In turn, PicoClaw is heavily inspired by [nanobot](https://github.com/HKUDS/nanobot) by HKUDS.
- Strategic memory integration is powered by [Engram](https://github.com/Gentleman-Programming/engram.git), created by **Gentleman Programming**.

### Forking and Attribution

We strongly encourage the open-source community to fork, modify, and improve OdooClaw! If you fork this project or use its core components in your own work, we kindly request that you:

1. Maintain the attribution to the original creators (Nicolás Ramos / OdooClaw, Sipeed, and HKUDS).
2. Keep the `LICENSE` file intact.
3. Include a visible "Fork Notice" in your project's `README.md` pointing back to this repository, similar to the one at the top of this document.
