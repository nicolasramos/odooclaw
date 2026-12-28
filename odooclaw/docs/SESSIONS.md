# Sessions

A session is the identity of one conversation with the agent: who asked, on which channel, about which document, and what happened since. In v1.2.5 the gateway keeps a session registry that can be inspected instead of being buried in logs, and Odoo exposes it read-only inside Discuss.

## What the registry records

Each session has a stable id and the following fields:

| Field | Meaning |
| --- | --- |
| `id` | Session identifier used by the API and the CLI |
| `user_id` | Owner (the Odoo `res.users` id when the session started in Odoo) |
| `subject` | Short subject of the conversation |
| `channel` | Channel where the session lives (for example `odoo`) |
| `document` | Business record the session was opened on, when there is one |
| `state` | Session state (`active` when the session is open) |
| `last_message` | Last message exchanged |
| `created` / `updated` | RFC 3339 timestamps in UTC |

Opening a session adds:

- `skills_proposed`: skills the session proposed through self-improvement.
- `changes_applied`: changes applied during the session.
- `compacted`: compaction state when the session was compacted (identity and continuity survive the compaction).
- The transcript: the last user and assistant turns with non-empty content, in chronological order. Tool messages never leave the gateway.

The gateway session store is the only source of truth. Odoo mirrors it; it never writes to it.

## Read-only sessions API

Served by the Odoo channel under its webhook path:

```text
GET <webhook>/sessions?user_id=&limit=&offset=
GET <webhook>/sessions/<id>?user_id=&limit=
```

- Authentication: `X-OdooClaw-Token`, the same shared secret Odoo already uses. A gateway with an empty token rejects every request.
- List: returns `{"ok": true, "sessions": [...]}` ordered by `updated` descending. `user_id` is optional: omitted, it lists every session of the agent workspace; present, it narrows to that user. `limit` is 1..200 (default 50); `offset` is 0 or more.
- Detail: returns `{"ok": true, "session": {...}, "transcript": [{role, content}, ...]}`. When `user_id` is given it is an ownership assertion: a session belonging to another user is a 404, indistinguishable from a missing one. `limit` is 1..500 (default 200) and takes the last N turns.
- Order, paging, limits and params are validated before touching the registry.
- Errors always come as `{"ok": false, "error": "<code>"}` with one of: `unauthorized`, `invalid_request`, `session_not_found`, `method_not_allowed`, `registry_unavailable`.

## CLI

```bash
odooclaw session list
odooclaw session list --user 42
odooclaw session list --workspace ~/.odooclaw/workspace
odooclaw session show <session-id>
```

`list` defaults to every user; `show` prints identity, channel, last message, the skills in play and the changes the session made.

## In Odoo

The `mail_bot_odooclaw` module mirrors the registry in **Discuss > Sessions**:

- List: subject, owner, channel, state, last message and last update.
- Form: session data, transcript, proposed skills, applied changes and the artifacts produced by the session.
- Synchronized when the menu opens and through the **Synchronize** button. There is no cron and no New button: sessions cannot be created, edited or deleted from Odoo.
- Regular users only see their own sessions; administrators see the sessions of users with whom they share a company. A session whose owner does not resolve to an Odoo user is mirrored to nobody.
- Transcript and last message are rendered as formatted safe HTML: Markdown is styled (bold, links, lists), legacy `<br>` line breaks are normalized, and any embedded markup is escaped and never runs.

See [mail_bot_odooclaw/README.md](https://github.com/nicolasramos/odoo-addons/blob/18.0/mail_bot_odooclaw/README.md) for the Odoo-side details (sync, search, isolation and errors).
