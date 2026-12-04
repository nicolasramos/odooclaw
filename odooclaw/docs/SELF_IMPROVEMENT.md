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

## Why versioning matters

A skill can change the behaviour of every later run, so it is treated like a change to code: the old body is never overwritten in place, `skill_versions` keeps every revision, and `skill_rollback` restores one as a new version. There is no delete tool on purpose; retiring a skill is a manual decision.

## Inspecting the store

```sh
sqlite3 workspace/memory/skills.sqlite \
  "select slug, version, status, updated_at from skills order by updated_at desc;"
sqlite3 workspace/memory/skills.sqlite \
  "select slug, version, created_at from skill_versions order by slug, version;"
```
