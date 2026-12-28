# Artifacts

An artifact is something the assistant produced that would otherwise die in the chat: a document, a proposed change, a check that ran, or the proof that a change was applied. In v1.2.5 artifacts are records in Odoo, tied to the session and the turn that created them, so they inherit permissions, multi-company and backups.

## Two axes

| Field | Values | What it says |
| --- | --- | --- |
| `artifact_type` | `document`, `table`, `code`, `chart`, `other` | What the artifact is made of |
| `artifact_role` | `document`, `change`, `check`, `proof` | What it means in the flow |

A table can be the proof of an applied change, so both axes are kept apart. A `proof` always names the change it proves.

## Lifecycle

`state` moves through `proposed`, `applied`, `rejected`, `expired`:

- A `change` is born `proposed`: nobody has approved it yet.
- A `document` or a `check` is born `applied`: there is nothing to approve.
- A `proof` is always `applied`.
- Applying a change writes its proof (module and version from the ledger snapshot) through the system path. A proof cannot be created or edited by hand on a user route (form, XML-RPC): its text, change reference and role are frozen, and an artifact cannot be turned into a proof manually. Writing an already stored value is a no-op.
- Expiring an artifact that is already `expired` is refused: the retention clock starts at the first expiry.
- Retention: a daily cron archives expired artifacts after 90 days (`odooclaw.artifact_retention_days`). Nothing is deleted, and internal users cannot delete artifacts at all.

Artifacts never cross companies: the isolation rule is global, so an administrator sees the artifacts of their companies only.

## API

```text
POST /odooclaw/artifact
GET  /odooclaw/session/<session_id>/artifacts?user_id=<id>
```

`POST /odooclaw/artifact` stores an artifact. The session identity comes from the turn, never from the model. Body fields: `name` (required), `artifact_type`, `artifact_role`, `content`, `tags`, `user_id`, `channel_id`, `message_id`, `session_id`, `document`, `change_reference` and `proof`. It answers `{ok, id, name, reused}`: `reused` is true when the returned id is a proof already stored for the same change reference, so a retried apply does not duplicate the row.

`GET` reads the artifacts of one session for the given user, filtered by that user's companies. Both routes share the `/odooclaw/` shared-secret and allowlist guard.

## In Odoo

**Discuss > Artifacts** lists them with filters by session, type, role and state, and a search over title and content. Each artifact links to the session that produced it, and each session's form lists its artifacts. The artifact form shows the proof read-only: one label and value per JSON key, then the raw JSON indented below.

Artifacts do not replace the ledger in `odooclaw_evolution`: the ledger decides whether a change was applied; the artifact keeps the evidence attached to the conversation and to the record.
