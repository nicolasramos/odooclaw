# Changelog

All notable changes to OdooClaw will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

---

## [Unreleased]

### Added

- **TinyASR is the local STT engine** (`whisper-stt`, NRA-6983): voice notes are transcribed locally by a new Rust sidecar, `odooclaw-tinyasr` (`cmd/tinyasr`, statically linked against [tinyasr](https://github.com/dkaraush/tinyasr) at a pinned commit, compiled in a dedicated Dockerfile stage — only the binary reaches the runtime image). It accepts a file or stdin, converts with ffmpeg to 16 kHz mono f32le and transcribes in a fixed language (default `es`, multilingual en/es/it/pt pack) with `--models-dir/--lang/--threads/--format text|json/--check`; models resolve flag > `TINYASR_MODELS_DIR` > `/models/tinyasr` > `/opt/odooclaw/tinyasr` > `~/.odooclaw/models/tinyasr`. The `whisper-stt` skill tries tinyasr before the whisper CLI in local/auto modes (an empty transcript also falls back, logging the concrete reason to stderr) and `whisper-list-methods` reports a `tinyasr` entry. All three installers download the ~35 MB weights into their models dir (`odooclaw/models/tinyasr`, `~/.odooclaw/models/tinyasr`), unpacking the gzip-compressed HF files and verifying the sha256 of the **unpacked** file atomically; `install_doodba.sh --no-stt`, `setup-local.sh --skip-stt` and `install-local-ai.sh --skip-stt` opt out. Config: `TINYASR_MODELS_DIR` is written into the fresh `whisper-stt` env (template + `config.example.json`) and patched into existing configs without ever overwriting an operator-set value. Docker: the obsolete whisper "small" model pre-download is gone (it ran as root into a cache the runtime user could not read) and openai-whisper is now an optional fallback behind `ARG INSTALL_WHISPER_FALLBACK=1`. CI gains a `tinyasr-sidecar` job (26 unit tests + ship-profile build inside `rust:1.99.1`, the minimum toolchain for tinyasr's AVX-512 target features). Attribution: weights Apache-2.0 (TelegramMessenger/TinyASR), trained on YODAS 3 (CC BY 3.0) — see `NOTICE`.

### Changed

- **Local PP-OCRv6 invoice OCR wired into the installer** (`ocr-invoice`, `scripts/setup-local.sh`): the installer creates `~/.odooclaw/venv-ocr` with `rapidocr` + `onnxruntime` (Apache-2.0, CPU only), copies the skill into the workspace and registers the MCP server in the gateway config (`OCR_MODE=auto`). `rapidocr_extractor.py` accepts `rapidocr` >= 3 (`txts`/`scores`/`boxes`), keeps the legacy `rapidocr_onnxruntime` path, and defaults the PP-OCRv6 tier to `tiny` (`OCR_RAPIDOCR_TIER`: ~6 MB, ~0.7 s/page, ~450 MB RSS, vs 31 MB/2-3 s/680 MB for `small`); the positional parser now reads `FACTURA:<number>` headers, day-first `FECHA` dates and totals with leader dots, and the deterministic fiscal block from `pipeline.layer2_fiscal` overrides the heuristic lines. It also runs the layer-4 validators and exposes `partner_vat`/`validation_ok`, so a scanned invoice read by RapidOCR can pass the vendor-bill gate instead of being refused for a missing flag. The Docker image installs the same engine and copies `rapidocr_extractor.py` next to the MCP script.
- **Multi-page invoices are read whole; a PDF holding two invoices names the cause** (`ocr-invoice`):
  the page cap default moves from 4 to 10 (`OCR_MAX_PAGES`, capped at 20) in the MCP server, the
  text-layer reader, the RapidOCR path and the installer config, so an invoice whose totals sit
  past page 4 still closes the arithmetic (an invoice is normally 1-3 pages and can reach 10).
  **A document holding independent invoices is split per invoice**: `pipeline.split_invoice_pages` groups
  pages by the invoice number each page opens (a page with no number of its own stays with the
  invoice it follows), so one invoice over four pages is one invoice and four invoices on four
  pages are four; each group goes through layers 2-4 on its own and `ocr-create-vendor-bill`
  books one bill per invoice with the same hard gates, reporting a rejection per invoice instead
  of blocking the rest. When a document cannot be split and its numbers do not close,
  `pipeline.multi_invoice_issue` adds `document contains N invoices (a, b): split it before
  booking` (line-anchored labels only: a column heading or a per-row label in a summary is not
  counted, and a valid invoice is never turned into review).
- **`whisper-stt` delegates reads with the module token** (`whisper-stt`): `/odooclaw/call_kw_as_user` requires the `X-OdooClaw-Token` header (module `security.authorize()`); the skill sent none, got a 401 and aborted before its direct-read fallback, so voice notes attached in Odoo chat were never transcribed. It now sends the secret from `ODOOCLAW_WEBHOOK_TOKEN`/`ODOOCLAW_REPLY_TOKEN` and treats a failed delegated read as a fallback trigger.

## [1.2.5] - 2026-12-26

### Added

- **OCR invoice intake, end to end**:
  - per-field confidence and a hard NIF validator (letter table fixed for rests 15-22);
  - deterministic document type classifier (T5) and write-back of intake outcomes to the review queue;
  - vendor bill creation gate with refusal paths and pinned criteria tests;
  - draft expense from a ticket with category hint;
  - contact proposal from a business card (dedupe + D4).
- **Skills**: `skill_archive` retires a skill without deleting it; `skill_restore` brings it back (to `active` in auto mode, `proposed` in propose mode); `session_close` writes the close record and promotes a repeatable procedure to a `proposed` skill; an existing `proposed` or `archived` slug is patched, a live one is skipped. Governed by `tools.skills.self_improvement.promote_on_session_close`.
- **Sessions**: inspectable session registry with identity, continuity and compaction; session owner fields; `/odooclaw/cron/jobs` management API; read-only sessions API on the Odoo channel.
- **Dev**: composite module builder, third-party dependency map and session target version; `odoo_get_ar_ap_aging` now requires its fields up front.
- **Artifacts**: artifacts tagged with their turn session and apply proofs recorded (the proof ties apply/rollback truth to the ledger).
- **Odoo channel**: attachment ids structured into the media list.
- **Installers**: non-interactive CLI contract and native Odoo installer, shellcheck harness; Apple Silicon routed to oMLX in `setup-local.sh`.
- **Docs**: channels, command reference and operations guides; measured version matrix.

### Fixed

- Unauthenticated Odoo webhooks fail closed; token-less mode is an explicit opt-in.
- Cron expressions are evaluated in the job's timezone when it names one.
- Session listing shows every user and every workspace by default.
- Claims guard exempts only state citations.
- `dev_view` honours the requested view anchor and requires `currency_field`.
- Onboarding regenerates the embedded skills tree from source; CI checks workspace divergence.
- **Security (`ocr-invoice`)**: attachments are read with the sender's permissions instead of the service session.
- **Skills**: archiving is reversible again and the dedupe no longer rewrites live skills; session-close promotion no longer patches a live skill; `skill_archive` points at `skill_restore`; `skill_restore` honours the skill mode.

## [1.2.4] - 2026-12-04

### Fixed

- Skills steering: `skill_list` every turn, `skill_view` when there are active skills, `skill_write` pinned on a learning request, exact slugs in the prompt index and available slugs on a failed `skill_view`. New `tools.skills.steering` (default true).

## [1.2.3] - 2026-12-04

### Added

- Self-improvement system in the core: `skill_write`, `skill_patch`, `skill_view`, `skill_list` and `skill_rollback` over `skills.sqlite`, with version history, rollback, a readable mirror in `workspace/skills/learned/` and a one-line index in the prompt. Modes `auto` and `propose`.

### Fixed

- Generated modules depend on the module that owns the model, so an automation on `sale.order` no longer poisons the registry.
- `dev_import` emits no `csv`/`os` imports and no `open()`, names the module per content, verifies `rows_found` and treats zero rows as an error.
- `dev_acl` resolves the group against `ir.model.data`; `dev_automation` defaults the trigger coherently.
- Tool selection cleans chatter noise, scores full tool names above fragments, adds Spanish intent boosts and leaves nine candidate slots.
- History is capped at 40 messages without splitting tool call/result pairs.
- The ledger verifies the artifact before answering applied and resyncs changed module files.

## [1.2.2] - 2026-11-30

### Added

- `dev_report`: builds a QWeb PDF report, its action and an optional menu from parameters (model, title, columns, domain, orientation).
- `dev_automation`: builds a module that reacts on create or write with a domain condition and an action (set a field, post a message, create an activity).
- `dev_acl`: grants or restricts model access per group and adds record rules by domain.
- `dev_import`: imports a CSV with a column-to-field mapping as an install hook, in create, update or upsert mode.

### Fixed

- Generated modules are proposed with the payload key the ledger reads, so every module builder can be applied.
- `dev_acl` resolves the group against `ir.model.data` before proposing, and names the groups that do exist when the xmlid does not.
- `dev_import` verifies the rows after the apply, and accepts escaped line breaks in a CSV that arrives from chat.
- The Odoo module exposes `/odooclaw_evolution/api/records` (search and count by domain), which is what lets `dev_acl` and `dev_import` check against Odoo instead of trusting the report.

## [1.2.1] - 2026-11-30

### Added

- `dev_view`: generic inherited view builder (model, view type, columns, domain, order, group_by, menu). The model never writes XML.
- Per-turn tool selection: short list (12 by default) with a fixed core, scored by the message, plus `find_tools` over the full catalog. `tools.selection.mode` (`dynamic` default, `all` as escape) and per-turn telemetry.

### Fixed

- `dev_view` refuses columns the model does not have, with closest-name suggestions, before proposing anything.
- View applies are atomic: the arch is validated against the model (including x2many subviews) and created views are removed if the apply fails.
- Final answers that claim a change was applied are corrected when the run applied nothing, quoting the last tool error.
- Inherited `position` markers are validated against the view's model, not the comodel.

## [1.2.0] - 2026-11-30

### Added
- Business verbs in the Odoo MCP: `odoo_update_by`, `odoo_create_sale_order`, `odoo_create_record`, `odoo_run_action`, `odoo_set_line_quantity`.
- Deterministic dev tools: `dev_add_field_to_view` and `dev_set_view_field_visibility` build the inherited view themselves.
- Proactive quiet hours configurable with `ODOOCLAW_PROACTIVE_QUIET_FROM` and `ODOOCLAW_PROACTIVE_QUIET_TO`.

### Changed
- `tools.mcp` is enabled by default; `odoo_manager` is wired from `ODOO_URL` and `ODOO_DB` when no server is declared.
- Every pipeline prompt carries the business tools rule.

### Fixed
- A prose answer, or an unknown action name, becomes the draft body instead of a failed run.
- A run that hits the job deadline reports its failure instead of staying queued.
- The reply token survives several answers to one conversation.
- The proactive opt-in is persisted and reloaded, so a restart does not ask again.


---

## [1.1.0] - 2026-09-23

### Added
- **RLM-Kernel MCP server** (NRA-1330, PR #75): full MCP server for the RLM kernel — persistent Python kernel with context lake (`rlm_store`/`rlm_search`/`rlm_get`), background subagents via `rlm`/`rlm_result`, and ipython-based state that survives across calls. Includes `SKILL.md`, `kernel.py`, `server.py`, and portable test suite.
- **`odoo_search_read` as MCP tool** (NRA-469, PR #71): expose Odoo `search_read` directly as an MCP tool for external clients.
- **`/system` endpoint** (NRA-493, PR #72): system info endpoint with `MODULES.md` injection into gateway context, security bypass closure for local development.
- **`/webhook/odoo/system` endpoint** (NRA-487, PR #67): webhook for Odoo system events (cache invalidation).
- **CI pytest job for odoo-mcp** (PR #70): automated test runs for the odoo-mcp skill in CI.

### Fixed
- **RLM-Kernel portability** (PR #76): ported fixes F-2, F-4, P-3, F-6, B-2 from rlm-agent to rlm-kernel — memory leak in kernel restart, infinite loop in subagent collection, timeout handling improvements, better error messages.
- **RLM-Kernel test portability** (PR #77): eliminate hardcoded `/tmp` paths from rlm-kernel tests using `tempfile.mkdtemp()`.
- **RetrievalEngine cloud model support** (PR #74): extend RetrievalEngine to work with cloud-based models, not only local.
- **Qwen XML tool-call parser** (PR #77): parse the Qwen XML tool-call dialect emitted as child tags (not attribute-based `<tool_invocation>` format).
- **Test isolation in odoo-mcp** (NRA-597, PR #65): add `conftest.py` for proper test isolation.
- **AppleDouble `._*` files** (PR #68): untrack and `.gitignore` macOS AppleDouble metadata files.

---

## [1.0.0] - 2026-09-22

### Added
- **Model-agnostic 4-layer OCR invoice pipeline** (`ocr-invoice`): vision → fiscal → header → validation. Any OpenAI-compatible vision/LLM endpoint; default GLM-OCR (`odooclaw-vision`) + LFM2.5-1.2B header. Validated 15/31 real invoices (failures go to declared review, never invented). Activated with `OCR_MODE=pipeline`.
- **Structured session memory** (NRA-511): per-session business state (current partner/company/document/module, pending confirmations) + long-term profile (preferences, company). New tools: `memory_set_session_state`, `memory_set_pending_confirmation`, `memory_clear_pending`.
- **Knowledge Base + retrieval engine** (NRA-515): `pkg/knowledge` + `pkg/tools/retrieval.go` — KB store/indexer (tools, aliases, relations, risk levels) with BM25 + metadata retrieval.
- **ToolGuard hardening** (NRA-455/463/464/466): dynamic allowlist from `ir.model`, default denied models, escape hatch via `ir.config_parameter`.
- **Reproducible dataset pipeline** (NRA-512): repo → parser → metadata → JSONL generator + validator + orchestrator (`scripts/dataset_pipeline/`).
- **Local setup installer** (`scripts/setup-local.sh`): auto-detects platform (macOS/Linux), installs deps, builds binary, configures systemd/launchd. Supports both local-AI and cloud modes.
- **Multi-channel webhook server** (NRA-487): `/webhook/odoo/{channel}` — Odoo→OdooClaw entry point with shared HMAC auth + per-channel routing. 6 channels: `odoo`, `email`, `whatsapp`, `telegram`, `signal`, `slack`.
- **Context injection with aliases** (NRA-450): `CONTEXT_INJECTION_ALIASES` env var + `context.aliases` config map; tool name aliases injected into system prompt.
- **Dynamic billing rules** (`account_dynamic_rules`): rule engine for account.move with rules like `round_numbers`, `force_default_payment_method`. 17/17 tests passing. PR: https://github.com/nicolasramos/odoo-addons/pull/9
- **Per-model max_tokens override** (NRA-510): `models.providers.<provider>.defaults.max_tokens` config field; per-model `max_tokens` in `models` array.
- **Context window overflow guard** (NRA-503): rejects requests exceeding 90% of `max_ctx` or provider-specific limit.
- **Conversation persistence** (NRA-528): SQLite-backed chat history with provider/model/context metadata.
- **Session lifecycle management** (NRA-492): 24h timeout, LRU eviction, session metadata (model, channel, provider).
- **Context pruning** (NRA-491): keeps system + last 5 messages, summarizes rest with LLM when over 80% context.
- **Domain-specific agent routing** (NRA-530): Odoo agent for business, RAG agent for knowledge, fallback for general.
- **Tool-level context budgets** (NRA-529): per-tool token limits; Odoo tools capped at 10K tokens.
- **Configurable output token limits** (NRA-527): `output.max_tokens` and per-provider `max_tokens`.
- **Multi-provider context limits** (NRA-526): Anthropic 200K, Google 1M, OpenAI 128K, Ollama 32K.
- **Thread-safe Odoo session** (NRA-597): `threading.Lock` on `json_rpc_call` and `authenticate`.
- **Configurable logging** (`ODOOCLAW_LOG_LEVEL`, `ODOOCLAW_LOG_FORMAT`): env vars + `logging` config section.
- **Claude prompt caching** (NRA-448): 90% cost reduction on Anthropic/Claude.
- **Max tool output control** (`output.max_tool_output_chars`): env var + config.
- **Google Vertex AI support** (NRA-500): full OAuth2 + JSONL credential flow.
- **Hugging Face Inference API** (NRA-499): `hf` provider with Bearer token auth.
- **OpenAI Responses API** (NRA-498): `responses` parameter, output store integration.
- **Anthropic streaming** (NRA-497): SSE with delta accumulation.
- **Claude Code CLI** (NRA-495): `claude` provider for Claude Code.
- **Configurable HTTP timeouts** (NRA-513): per-request `timeout` for slow providers.
- **Odoo tools with MCP skill support** (Excel/CSV workflows)
- **Asynchronous message processing**
- **Per-channel/user context isolation**

### Fixed
- **ToolGuard model validation** (NRA-463): default-deny if model not in `ir.model`.
- **ToolGuard bypass closure** (NRA-466): `ir.config_parameter` escape hatch for locked-down environments.
- **ToolGuard category filtering** (NRA-455): filter by `category_id`.
- **ToolGuard allowlist override** (NRA-464): `config.toolguard.allowlist` overrides dynamic list.
- **SQLite pure-Go** (`modernc.org/sqlite`): CGO_ENABLED=0 compatible builds.
- **Field-sensitive** in `odoo_create` (NRA-425 follow-up).
- **Clickable record URLs** in `odoo_read`/`odoo_search_read` results.

### Security
- HMAC webhook authentication
- Per-channel routing isolation
- ToolGuard dynamic model validation
- Thread-safe session management

---

## [0.x] - 2026-08-01

### Highlights
- Odoo 17/18 support
- JSON-RPC authentication with session reuse
- Secure sandbox environment
- Configurable LLM providers (OpenAI, Anthropic, Ollama, vLLM, etc.)
- Heartbeat for periodic tasks
- CLI agent mode for testing
