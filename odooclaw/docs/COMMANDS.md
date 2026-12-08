# Command reference

`odooclaw` is a single binary. Every subcommand runs against the same
configuration: `$ODOOCLAW_HOME/config.json`, or `~/.odooclaw/config.json` when
the variable is unset. `$ODOOCLAW_HOME` also decides where the workspace, the
SQLite memory and the knowledge base live.

```bash
make build            # produces ./build/odooclaw
./build/odooclaw --help
```

`odooclaw --help` lists the commands; `odooclaw <command> --help` lists that
command's flags. The tables below are the quick reference.

| Command | What it does |
|---|---|
| `onboard` | Creates the configuration and the workspace on first run |
| `gateway` | Runs the long-lived process: channels, webhooks, cron, agent |
| `agent` | Talks to the agent from the terminal, one shot or interactive |
| `status` | Prints the current configuration summary |
| `cron` | Manages scheduled agent jobs |
| `knowledge` | Manages the persistent knowledge base (SQLite FTS5) |
| `skills` | Lists, searches, installs and removes skills |
| `session` | Inspects sessions: identity, channel, last message, changes |
| `auth` | OAuth login/logout and available models |
| `version` | Prints version information |
| `migrate` | Imports configuration and workspace from another `*claw` |

## onboard

Interactive first-run setup. It copies the embedded workspace (AGENTS.md,
SOUL.md, USER.md, skills) to `$ODOOCLAW_HOME/workspace` and writes a starter
`config.json`. Re-running it asks before overwriting. The Docker entrypoint runs
it automatically when neither the config nor the workspace exists.

```bash
odooclaw onboard
```

## gateway

The process that keeps everything running: starts the enabled channels, opens
the Odoo and LINE webhooks, runs the scheduler and serves the health endpoints.

```bash
odooclaw gateway          # normal
odooclaw gateway --debug  # verbose logs (-d)
```

- Listens on `gateway.host`:`gateway.port` (default `0.0.0.0:18790`).
- Health endpoints: `GET /health` and `GET /ready`.
- Stops on `Ctrl+C` or `SIGTERM`. Run it under systemd or Docker so it comes
  back after a reboot; see [OPERATIONS.md](OPERATIONS.md).

## agent

Runs the agent without any channel. Useful for testing a model, a skill or an
MCP server before wiring it to Odoo or Telegram.

```bash
odooclaw agent                              # interactive
odooclaw agent -m "resumen de facturas impagadas"
odooclaw agent -m "hola" -s cli:test         # named session
odooclaw agent -m "hola" --model odooclaw-local
odooclaw agent -m "hola" --debug
```

| Flag | Default | Meaning |
|---|---|---|
| `-m, --message` | empty | Single message, non-interactive. Without it the command opens a REPL. |
| `-s, --session` | `cli:default` | Session key. Reuse one to keep context. |
| `--model` | config default | Model name from `model_list` to use for this run. |
| `-d, --debug` | false | Debug logging. |

## status

Prints what the binary loaded: version, config path, workspace and the default
model. First command to run when something behaves unlike the config you think
you have.

```bash
odooclaw status
```

## cron

Scheduled agent jobs. Each job sends a message to the agent on a timer and can
deliver the answer to a channel.

```bash
# every 30 minutes
odooclaw cron add --name "impagos" --message "resume las facturas vencidas" --every 1800

# daily at 09:00, delivered to a Telegram chat
odooclaw cron add --name "resumen" -m "resumen del día" -c "0 9 * * *" -d --channel telegram --to 123456789

odooclaw cron list
odooclaw cron disable <job-id>
odooclaw cron enable <job-id>
odooclaw cron remove <job-id>
```

| Flag (`cron add`) | Meaning |
|---|---|
| `-n, --name` | Job name |
| `-m, --message` | Prompt sent to the agent |
| `-e, --every` | Interval in seconds |
| `-c, --cron` | Cron expression, e.g. `0 9 * * *` |
| `-d, --deliver` | Deliver the answer to a channel |
| `--to` | Recipient for delivery |
| `--channel` | Channel for delivery |

## knowledge

The knowledge base lives in `<workspace>/knowledge/kb.sqlite`. It is fed by
dropped markdown files, the `knowledge_add` model tool and this command. The
retrieval engine injects the few relevant tool schemas instead of all of them.

```bash
odooclaw knowledge add "Cierres de IVA" "..." --category workflow --tags verifactu,tax
odooclaw knowledge index
odooclaw knowledge search "factura rectificativa" --limit 5
odooclaw knowledge list
```

| Flag (`add`) | Values |
|---|---|
| `--category` | `tool_usage`, `odoo_module`, `workflow`, `api_pattern`, `example`, `risk` (default `workflow`) |
| `--tags` | Comma-separated tags |

`index` rebuilds the index from `<workspace>/knowledge/*.md`; `list` reports the
current state.

## skills

Skills are directories under the workspace with a `SKILL.md`. Builtin skills
ship inside the binary.

```bash
odooclaw skills list
odooclaw skills show <name>
odooclaw skills search "invoice"
odooclaw skills install nicolasramos/odooclaw-skills/weather
odooclaw skills install --registry clawhub github
odooclaw skills list-builtin
odooclaw skills install-builtin
odooclaw skills remove <name>
```

`install` takes one GitHub path (`owner/repo/skill`), or two arguments with
`--registry <name> <slug>`.

## session

Reads the session store without running the agent.

```bash
odooclaw session list
odooclaw session list --user 42
odooclaw session list --workspace ~/.odooclaw/workspace
odooclaw session show <session-id>
```

| Flag | Meaning |
|---|---|
| `--user` | Only sessions owned by this sender ID (default: every user) |
| `--workspace` | Workspace to inspect (default: the default workspace and every agent workspace) |

`show` prints identity, channel, last message, the skills in play, and the
changes the session made.

## auth

OAuth flows and available models.

```bash
odooclaw auth login --provider openai
odooclaw auth login --provider anthropic --device-code   # headless
odooclaw auth status
odooclaw auth models
odooclaw auth logout
```

`--device-code` prints a code and a URL instead of opening a browser, for
servers with no desktop.

## version

```bash
odooclaw version
```

## migrate

Imports an existing `openclaw` (or other `*claw`) install.

```bash
odooclaw migrate --from openclaw --dry-run
odooclaw migrate --from openclaw
odooclaw migrate --from openclaw --config-only
odooclaw migrate --from openclaw --workspace-only
```

| Flag | Meaning |
|---|---|
| `--from` | Source product (default `openclaw`) |
| `--dry-run` | Show the plan, change nothing |
| `--config-only` / `--workspace-only` | Migrate one side only |
| `--refresh` | Re-copy files that already exist |
| `--force` | Overwrite without asking |
| `--source-home` / `--target-home` | Explicit homes instead of the defaults |

## Environment variables

Every config field has an `ODOOCLAW_*` equivalent, and a few variables are read
directly by the runtime:

| Variable | Effect |
|---|---|
| `ODOOCLAW_HOME` | Config, workspace and data root (default `~/.odooclaw`) |
| `ODOOCLAW_REPLY_TOKEN` | Shared secret for Odoo `/odooclaw/reply` |
| `ODOO_DB` | Default database when `target_db` is not pinned |
| `OCR_PIPELINE_VISION_URL` / `VISION_API_BASE` | Vision endpoint for the OCR skill |
| `OCR_PIPELINE_VISION_MODEL` / `VISION_MODEL` | Vision model name |

See [CONFIGURATION.md](CONFIGURATION.md) for the full JSON, [CHANNELS.md](CHANNELS.md)
for per-channel keys and [MODELS.md](MODELS.md) for model selection.
