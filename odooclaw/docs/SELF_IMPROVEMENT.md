# Self-Improvement System

OdooClaw keeps two different kinds of memory, and only one of them is procedural:

- Facts and decisions live in the SQLite memory backend (`memory_save`, `memory_add_fact`, `memory_query_facts`).
- Procedures live in skills: Markdown documents with a short description and a body.

The self-improvement system is the second one. It follows the same logic as Hermes: the agent turns what it learned while doing a task into a skill, the prompt carries only a one-line index per skill, the body is loaded on demand, and every change is versioned and reversible. No code is copied from Hermes; the behaviour is reimplemented in Go on top of the existing SQLite store.

## Storage

- `workspace/memory/skills.sqlite`, tables `skills` and `skill_versions`.
- A readable mirror at `workspace/skills/learned/<slug>/SKILL.md` with `name`, `description` and `version` frontmatter. The mirror is for humans and for file-based tooling; the database is the source of truth.
- Slugs match `^[a-z0-9][a-z0-9-]{2,63}$`. The description is capped at 60 characters because it is what the index shows.

## Tools

| Tool | Arguments | Behaviour |
| --- | --- | --- |
| `skill_write` | `slug`, `name`, `description`, `body` | Creates version 1. Refuses duplicates, bad slugs, long descriptions and empty bodies. |
| `skill_patch` | `slug`, `body`, `description` | Bumps the version and keeps the previous body in `skill_versions`. |
| `skill_view` | `slug` | Returns the full body and records usage. |
| `skill_list` | none | Returns the active index only. |
| `skill_rollback` | `slug`, `version` | Restores that body as a new version. History is append-only. |
| `skill_archive` | `slug`, `reason` | Retires a skill without deleting anything. The reason is required and stored. |
| `skill_restore` | `slug` | Brings an archived skill back to the status the mode implies (`active` in auto, `proposed` in propose) and clears the archive stamp. The only way back from `skill_archive`. |
| `session_close` | `subject`, `agreements`, `ids`, `procedure` | Writes the close record and proposes a skill when the procedure can be run again. |

## Prompt index

The context builder adds a `Learned skills` section with one line per active skill:

```
## Learned skills

Skills the agent wrote during earlier work. Use exactly these slugs: informe-itv.
Call skill_view with one of those slugs when a task matches.
Do not invent slugs: if a skill you need is not in this list, do not look it up — create it with skill_write.

- informe-itv: Create an ITV expiry report on fleet with dev_report
```

Skills that already exist as files (workspace, global or builtin) are not repeated in the index. The body is never injected: only the index costs prompt tokens.

## Steering

Dynamic tool selection keeps a short list per turn, and a skill tool can score zero on a message that does not name it. Measured on a real run, that is exactly how the feature failed: the model called `skill_list`, got an empty index, invented two slugs, got `skill not found` twice, and never called `skill_write`.

`tools.skills.steering` (default `true`) closes that gap:

- With the store wired, `skill_list` is always offered; `skill_view` is added as soon as the index has an active skill, so the model can reuse what it already knows instead of guessing.
- A learning-intent message (Spanish or English: `aprende`, `guarda`, `crea una skill`, `recuerda cómo`, `procedimiento`, `learn`, `save this`, `skill`...) also forces `skill_write` into the short list for that turn.
- That turn's system prompt carries a `Learning intent — save the procedure` block that names the exact slug format, the four fields, the prohibition on inventing tool names, and the slugs that already exist (so an update goes through `skill_patch`).
- `skill_view` on an unknown slug returns the available slugs (up to ten) plus `no inventes slugs`, instead of a bare `skill not found`. `skill_list` always answers with the same `Learned skills (N):` header, including when N is 0.

Set `"steering": false` to go back to plain scoring. The tools stay registered either way; only the reinforcement is turned off.

## Modes

`tools.skills.self_improvement` in `config.json`:

```json
{
  "tools": {
    "skills": {
      "self_improvement": {
        "enabled": true,
        "mode": "auto"
      }
    }
  }
}
```

- `enabled`: unset means true. When false, no store is created and the index section disappears.
- `mode`: `auto` (default) makes new and patched skills active immediately. `propose` stores them with `status = proposed`, keeps them out of the index, and leaves approval for later.
- `steering`: unset means true. It keeps `skill_list`/`skill_view` in the per-turn short list and forces `skill_write` when the message asks to learn something; false restores plain per-turn scoring. See [Steering](#steering).
- `promote_on_session_close`: unset means true. It lets `session_close` propose a skill from a finished session. False writes the close record and nothing else. See [Session close and promotion](#session-close-and-promotion).

## Session close and promotion

A skill the agent writes while it works is a skill it remembered to write. Most procedures are discovered *after* the work is done, when nothing is left to prompt the model, and until now there was no path from a finished session to a new skill.

`session_close` is that path. The model calls it when a piece of work ends and hands over four things:

```json
{
  "subject": "Reconcile bank statement lines",
  "agreements": ["Only matched lines are auto-reconciled"],
  "ids": ["account.bank.statement/88"],
  "procedure": ["Open the statement", "Match lines by reference", "Validate the statement"]
}
```

The close then happens in two ordered steps:

1. **The close record** — what was agreed, the ids touched and the procedure — is written into the structured session memory (`<workspace>/memory/session/<key>.json`) together with a generated summary. This is written first and survives everything else: a failed or disabled promotion still leaves a closed session with a summary.
2. **The promotion** — if the procedure is repeatable, the close becomes a skill with `status = proposed`, so `skill_list` and the prompt index do not show it. A human (or a later tool call) flips it to `active` to publish it.

The outcome of step two is appended to the close record, including when nothing was proposed, so a session that left no skill says why.

Three rules are deliberate:

- **Repeatability is a deterministic rule, not a model vote.** A procedure is repeatable when the close documents at least two ordered, non-empty steps. The model decides the content; the code decides whether that content is a procedure at all.
- **A promotion never publishes.** New slugs are created as `proposed` regardless of `mode`. An existing slug that is out of the index (`proposed` or `archived`) is patched instead of duplicated, and the patch keeps the status the skill already had. An existing slug that is **live** (`active`) is left untouched — patching it would push unreviewed text into the prompt index — and the close reports that it skipped the slug.
- **The slug comes from the subject.** It is folded the same way the store validates it (lowercase ASCII alphanumerics and dashes), so "Creación de una posición fiscal" and "Creacion de una posicion fiscal" land on one slug instead of two.

Switch it off with `"promote_on_session_close": false` and a close records the summary and states that promotion was disabled.

## Archiving instead of deleting

A skill can carry months of corrections, so there is still no delete tool. `skill_archive` is the retirement half of that decision, and it is non-destructive by construction:

- the row keeps its body and version; `skill_versions` keeps every snapshot;
- the `skills/learned/<slug>/SKILL.md` mirror is left untouched;
- only the status changes to `archived`, which takes the skill out of both the active and the proposed index.

A reason is required and stored with the skill (`archived_reason`, `archived_at`), because an archive that does not say why is indistinguishable from a mistake. Reversing it is `skill_restore`: it clears the archive stamp and returns the skill to the status the current mode implies — `active` in auto mode (back in the index), `proposed` in propose mode (still out of it) — so no history is lost in either direction and a restore never publishes text nobody reviewed. `skill_rollback` restores bodies, not the archive status, so it cannot undo an archive.

Skills promoted from a session close and never published are the case this exists for: retire them with a reason instead of leaving `proposed` rows piling up.

## Why versioning matters

A skill can change the behaviour of every later run, so it is treated like a change to code: the old body is never overwritten in place, `skill_versions` keeps every revision, and `skill_rollback` restores one as a new version. There is no delete tool on purpose; retiring a skill is a manual decision.

## Inspecting the store

```sh
sqlite3 workspace/memory/skills.sqlite \
  "select slug, version, status, updated_at from skills order by updated_at desc;"
sqlite3 workspace/memory/skills.sqlite \
  "select slug, version, created_at from skill_versions order by slug, version;"
```
