# Changelog

All notable changes to OdooClaw will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

---

## [Unreleased]

### Added

- Batch programming (NRA-6016): `dev_batch_add` accumulates proposed changes in the session, `dev_batch_apply` applies them as one unit through the ledger's new `/api/batch` endpoint (one apply, one rollback, proof of every change in the answer), and `dev_batch_rollback` reverts the session's last batch idempotently. A module that breaks the registry is remembered in the session (`FailedAttempts`, capped at 10, deduplicated by module) and the next attempt is refused before reaching Odoo unless `retry=true` or `dev_forget_failure` clears it. Session files written before this change load unchanged.
- Batch recovery (NRA-6016 review): a batch that fails is no longer a dead end. `dev_batch_discard` gives up on it — the ledger marks it `discarded` and releases its changes, and the session empties its pending batch so the model can propose again. A change that belongs to a batch can no longer be applied or rolled back on its own (the ledger refuses and the form hides the buttons), so the batch stays the only truth about its members.
- Session close and skill promotion: `session_close` records what was agreed, the ids touched and the procedure followed, and proposes a learned skill in `proposed` status when that procedure is repeatable. An existing slug is patched instead of duplicated. Governed by `tools.skills.self_improvement.promote_on_session_close` (default true).
- `skill_archive`: retires a learned skill without deleting anything — the row, every version and the `skills/learned` mirror stay, and the reason is stored with the skill.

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
