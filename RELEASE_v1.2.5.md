# OdooClaw 1.2.5

Date: 2026-12-26.

## Added

- **OCR invoice intake, end to end**:
  - per-field confidence and a hard NIF validator (letter table fixed for rests 15-22);
  - deterministic document type classifier (T5) and write-back of intake outcomes to the review queue;
  - vendor bill creation gate with refusal paths and pinned criteria tests;
  - draft expense from a ticket with category hint;
  - contact proposal from a business card (dedupe + D4).
- **Skills**: `skill_archive` to retire a skill without deleting it; a closed session can be promoted to a proposed skill (PR #147).
- **Sessions**: inspectable session registry with identity, continuity and compaction (PR #153); session owner fields; `/odooclaw/cron/jobs` management API; read-only sessions API on the Odoo channel.
- **Dev**: composite module builder, third-party dependency map and session target version (PR #154); `odoo_get_ar_ap_aging` now requires its fields up front.
- **Artifacts**: artifacts tagged with their turn session and apply proofs recorded (PR #152 ties apply/rollback truth to the ledger).
- **Odoo channel**: attachment ids structured into the media list.
- **Installers**: non-interactive CLI contract + native Odoo installer, shellcheck harness; Apple Silicon routed to oMLX in setup-local.sh.
- **Docs**: channels, command reference and operations guides; measured version matrix.

## Fixed

- Unauthenticated Odoo webhooks fail closed (PR #170); token-less mode is an explicit opt-in.
- Cron expressions evaluated in the job's timezone when it names one.
- Session listing shows every user and every workspace by default.
- Claims guard exempts only state citations.
- `dev_view` honours the requested view anchor and requires `currency_field`.
- Onboarding regenerates the embedded skills tree from source; CI checks workspace divergence.
- **Security (`ocr-invoice`)**: attachments are read with the sender's permissions instead of the service session (PR #171).
- **Skills**: archiving is reversible again and the dedupe no longer rewrites live skills (PR #161, NRA-6015).

## Verified

- CI on main after merging #171 and #161: `ci` green (runs 52017192405, 52017182008).
- PR checks green: pytest ocr-invoice, pytest odoo-mcp (workspace), shellcheck + installer harness, workspace divergence check.

## Modules

The Odoo addons that go with this release live in [nicolasramos/odoo-addons](https://github.com/nicolasramos/odoo-addons) (branch `18.0`), published as the **v1.2.5** release of that repository: https://github.com/nicolasramos/odoo-addons/releases/tag/v1.2.5

- `odooclaw_tower` 18.0.1.0.0 - new (3D tower in Discuss).
- `odooclaw_evolution` 16.0.1.2.1, 17.0.1.2.1, 18.0.1.2.1, 19.0.1.2.1 - unchanged.
- `mail_bot_odooclaw` 18.0.1.12.0, `odooclaw_mcp` 18.0.1.0.0 (18.0 branch).

