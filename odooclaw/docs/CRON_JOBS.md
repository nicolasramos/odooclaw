# Routines (scheduled tasks)

Routines are the gateway's scheduled agent jobs (`odooclaw cron`): a message sent to the agent on a timer, optionally delivered to a channel. In v1.2.5 a job belongs to an Odoo user and Odoo exposes a native **Discuss > Scheduled Tasks** screen backed by a management API.

## Ownership and source of truth

- Each job is owned by a user (the Odoo `res.users.id` stamped when it is created from an Odoo conversation or through the API). Ownership is not tied to a session.
- The gateway computes the schedule, the next run, the last run and the status. Odoo never recalculates a schedule: it presents what the gateway answers and forwards every mutation.
- A job created through the API is born as a delivered reminder owned by the user: when it fires, its answer lands in the bot's private chat with that person.

## CLI

```bash
odooclaw cron add --name "impagos" --message "resume las facturas vencidas" --every 1800
odooclaw cron add --name "resumen" -m "resumen del día" -c "0 9 * * *" -d --channel telegram --to 123456789
odooclaw cron list
odooclaw cron disable <job-id>
odooclaw cron enable <job-id>
odooclaw cron remove <job-id>
```

| Flag (`cron add`) | Meaning |
| --- | --- |
| `-n, --name` | Job name (1..80 characters) |
| `-m, --message` | Prompt sent to the agent (1..4000 characters) |
| `-e, --every` | Interval in seconds |
| `-c, --cron` | Cron expression, for example `0 9 * * *` |
| `--to` / `--channel` | Recipient and channel for the delivered answer |

A cron expression is evaluated in the job's timezone when it names one.

## Management API

```text
GET    /odooclaw/cron/jobs?user_id=<int>       jobs owned by that user
GET    /odooclaw/cron/jobs?scope=all           every job, owned or not
POST   /odooclaw/cron/jobs                     create
PATCH  /odooclaw/cron/jobs/<jobID>             enable / pause
DELETE /odooclaw/cron/jobs/<jobID>             delete
POST   /odooclaw/cron/jobs/<jobID>/adopt       stamp an owner on a pre-ownership job
```

- Authentication: `X-OdooClaw-Token`, compared in constant time. A gateway with an empty token denies everything.
- Create body:

```json
{
  "user_id": 42,
  "name": "Resumen diario",
  "message": "Resume las facturas vencidas",
  "schedule": {"kind": "expr", "expr": "0 9 * * *", "tz": "Atlantic/Canary"}
}
```

`schedule.kind` is `at` (one-shot, `at_ms`), `every` (interval in milliseconds, `every_ms`) or `expr` (cron expression, optional `tz`).
- Default creation cap: 50 jobs per user (`cron.max_jobs_per_user` when configured). Request bodies are capped at 64 KiB.
- Error bodies: `{"error": "<code>"}` with `invalid_request`, `unauthorized`, `not_found`, `job_limit`, `internal` or `conflict`.

## In Odoo

**Discuss > Scheduled Tasks** (`odooclaw.cron.job`) is a mirror refreshed when the menu opens, when **Synchronize** is pressed and after every action:

- List: name, owner, cadence, enabled, next run, last run, last status, with Pause, Resume and Delete actions.
- Form: create a task (name, message, schedule: once, every N minutes/hours/days or cron expression with timezone), then read what the gateway reports.
- Actions are forwarded to the gateway; Odoo does not edit a job behind its back.
- URL resolution: `odooclaw.cron_api_url` if set, else the origin of `odooclaw.webhook_url` plus `/odooclaw/cron/jobs`, else `http://odooclaw:18790/odooclaw/cron/jobs`.
- Isolation: a regular user sees and touches only their own tasks; administrators see their company's.
- The screen is a mirror, so between synchronizations a task that already fired may still show its previous next run. Press **Synchronize** to refresh.

Template tokens (`$today`, `$days`, `$threshold`, ...) are not involved here; those belong to tower alert domains. Routine messages are plain text sent to the agent.
