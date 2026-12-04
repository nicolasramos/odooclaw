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
- informe-itv: Create an ITV expiry report on fleet with dev_report
Call `skill_view` when a task matches one of these skills.
```

Skills that already exist as files (workspace, global or builtin) are not repeated in the index. The body is never injected: only the index costs prompt tokens.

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

## Why versioning matters

A skill can change the behaviour of every later run, so it is treated like a change to code: the old body is never overwritten in place, `skill_versions` keeps every revision, and `skill_rollback` restores one as a new version. There is no delete tool on purpose; retiring a skill is a manual decision.

## Inspecting the store

```sh
sqlite3 workspace/memory/skills.sqlite \
  "select slug, version, status, updated_at from skills order by updated_at desc;"
sqlite3 workspace/memory/skills.sqlite \
  "select slug, version, created_at from skill_versions order by slug, version;"
```
