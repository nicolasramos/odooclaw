# OdooClaw 1.2.3

## Added

- Self-improvement system in the core: the agent writes and versions its own skills.
  - `skill_write`, `skill_patch`, `skill_view`, `skill_list` and `skill_rollback`.
  - `skills.sqlite` with `skills` and `skill_versions`; every change keeps the previous body and rollback restores it as a new version.
  - Readable mirror at `workspace/skills/learned/<slug>/SKILL.md`.
  - One-line index per active skill in the prompt; the body loads on demand.
  - `tools.skills.self_improvement` with `auto` (default) and `propose` modes.
- `docs/SELF_IMPROVEMENT.md` describing the system and its Hermes logic.

## Fixed (carried from the v1.2.2 blockers)

- Generated modules declare the module that owns the model (`sale.order` -> `sale`), so installing an automation no longer breaks the registry.
- `dev_import` generates no `csv`/`os` imports and no `open()`; rows travel as a Python literal, the module name is unique per content, and the result reports `rows_found`. Zero rows is an error.
- `dev_acl` resolves the group against `ir.model.data` and lists the real groups when the xmlid does not exist.
- `dev_automation` defaults `trigger` to `write` when `watch_fields` is present and to `create` otherwise.
- Per-turn tool selection cleans chatter noise (`[Odoo Context: ...]`, mention markup), scores a full tool name above a fragment, adds Spanish intent boosts and shrinks the fixed core to five tools with `max_tools` 14.
- History sent to the model is capped at 40 messages, trimming old tool results without splitting tool call/result pairs.
- The ledger verifies the artifact before answering "applied" and resyncs an existing module when its files changed.

## Modules

`odooclaw_evolution` ships for Odoo 16.0, 17.0, 18.0 and 19.0 with Spanish translation and the OdooClaw icon. See the attached zips.

## Verification

- `go build ./...`, `go vet ./...` and `go test ./...` green (50 packages).
- `odooclaw_evolution`: 38 tests per version on a clean database for 16.0, 17.0 and 19.0.
- Skills tools registered on the staging instance (tools_count 44). Known limitation: a small model may ignore the index and invent slugs; steering is the next iteration.
