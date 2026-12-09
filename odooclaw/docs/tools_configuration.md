# Tools Configuration

OdooClaw's tools configuration is located in the `tools` field of `config.json`.

## Directory Structure

```json
{
  "tools": {
    "selection": { ... },
    "claims": { "guard": true },
    "web": { ... },
    "mcp": { ... },
    "exec": { ... },
    "cron": { ... },
    "skills": { ... }
  }
}
```

## Tool Selection

The full tool catalogue is always loaded. On every turn the engine builds a
short list for the model and keeps everything else reachable by name.

| Config      | Type   | Default   | Description                                                        |
| ----------- | ------ | --------- | ------------------------------------------------------------------ |
| `mode`      | string | `dynamic` | `dynamic` builds a short list per turn; `all` sends the catalogue.  |
| `max_tools` | int    | `14`      | Cap on the short list (`0` uses the default).                       |
| `always`    | array  | core list | Tool names that must never be missing from the short list.          |
| `areas`     | array  | `[]`      | Active workspace areas; empty means no area filtering.              |

The default `always` list is `dev_view`, `dev_get_fields`, `odoo_search_read`
and `odoo_write`. `find_tools` is added automatically, so the core takes five
of the fourteen slots and nine are left for the ranked candidates. `find_tools`
searches the whole catalogue and returns up to five tool schemas. A tool that
is not in the short list can still be called by name; an unknown name returns
the closest catalogue names.

Ranking strips the channel noise before it scores: the `[Odoo Context: ...]`
record header, HTML tags and `data-oe-*` attributes from mention markup, and
the words `odoo`, `model`, `id`, `data`, `href` and `oe`. A tool name matches
whole (`dev_report`, `dev report`, `devreport`) with more weight than a single
part, and Spanish intent wording routes the generic builders: a report asks for
`dev_report`, permissions for `dev_acl`, a CSV load for `dev_import` and a
trigger ("cuando se confirme", "avisa") for `dev_automation`.

Areas match `accounting`, `sales`, `purchases`, `inventory`, `crm`, `project`,
`hr` and `helpdesk`. Tools with no recognizable area are never filtered out.

```json
{
  "tools": {
    "selection": {
      "mode": "dynamic",
      "max_tools": 14,
      "always": ["dev_view", "dev_get_fields", "odoo_search_read", "odoo_write"],
      "areas": []
    }
  }
}
```

## Claims Guard

The claims guard checks the final answer against what the tools of the same run
really did. The bot must never say it created, applied or installed something
when the engine applied nothing, which is what small local models do after a
rejected `dev_view` or a draft that never reached `dev_apply_change`.

When the answer claims a change and no `dev_*` tool in the run reports an
application, the guard replaces the message with a truthful one that uses the
last tool error as the reason. If the run has no tool error to cite, the
original answer is kept and a closing note is appended:
`Nota: no se ha aplicado ningun cambio; el motor rechazo la peticion.`

The same rule covers rollbacks: a "he revertido"/"rolled back" claim without a
`rolled_back` confirmation from the ledger is replaced by
`No se ha revertido ningun cambio.` plus the real ledger reason.

Answers that claim nothing, answers that say nothing was applied, and runs
where a change really was applied pass through untouched. A later turn that
only cites the session state ("el cambio ya esta aplicado") is kept when the
session history already holds that confirmation: the ledger, not the model,
decides what is true, in both directions.

Alongside the guard, the narrative steering adds one instruction per turn
once the session has ledger activity: cite the state instead of repeating
the plan, answer proportionally (one line for a trivial change, detail only
for risk, cost, destructive consequences or a decision the user must make),
and tie every completion claim to the ledger.

| Config     | Type | Default | Description                                                        |
| ---------- | ---- | ------- | ------------------------------------------------------------------ |
| `guard`    | bool | `true`  | Correct answers that claim work the run did not do.                |
| `steering` | bool | `true`  | Inject the one-narrative-per-session instruction once the ledger has activity. |

```json
{
  "tools": {
    "claims": { "guard": true, "steering": true }
  }
}
```

## Web Tools

Web tools are used for web search and fetching.

### Brave

| Config        | Type   | Default | Description               |
| ------------- | ------ | ------- | ------------------------- |
| `enabled`     | bool   | false   | Enable Brave search       |
| `api_key`     | string | -       | Brave Search API key      |
| `max_results` | int    | 5       | Maximum number of results |

### DuckDuckGo

| Config        | Type | Default | Description               |
| ------------- | ---- | ------- | ------------------------- |
| `enabled`     | bool | true    | Enable DuckDuckGo search  |
| `max_results` | int  | 5       | Maximum number of results |

### Perplexity

| Config        | Type   | Default | Description               |
| ------------- | ------ | ------- | ------------------------- |
| `enabled`     | bool   | false   | Enable Perplexity search  |
| `api_key`     | string | -       | Perplexity API key        |
| `max_results` | int    | 5       | Maximum number of results |

## Exec Tool

The exec tool is used to execute shell commands.

| Config                 | Type  | Default | Description                                |
| ---------------------- | ----- | ------- | ------------------------------------------ |
| `enable_deny_patterns` | bool  | true    | Enable default dangerous command blocking  |
| `custom_deny_patterns` | array | []      | Custom deny patterns (regular expressions) |

### Functionality

- **`enable_deny_patterns`**: Set to `false` to completely disable the default dangerous command blocking patterns
- **`custom_deny_patterns`**: Add custom deny regex patterns; commands matching these will be blocked

### Default Blocked Command Patterns

By default, OdooClaw blocks the following dangerous commands:

- Delete commands: `rm -rf`, `del /f/q`, `rmdir /s`
- Disk operations: `format`, `mkfs`, `diskpart`, `dd if=`, writing to `/dev/sd*`
- System operations: `shutdown`, `reboot`, `poweroff`
- Command substitution: `$()`, `${}`, backticks
- Pipe to shell: `| sh`, `| bash`
- Privilege escalation: `sudo`, `chmod`, `chown`
- Process control: `pkill`, `killall`, `kill -9`
- Remote operations: `curl | sh`, `wget | sh`, `ssh`
- Package management: `apt`, `yum`, `dnf`, `npm install -g`, `pip install --user`
- Containers: `docker run`, `docker exec`
- Git: `git push`, `git force`
- Other: `eval`, `source *.sh`

### Configuration Example

```json
{
  "tools": {
    "exec": {
      "enable_deny_patterns": true,
      "custom_deny_patterns": ["\\brm\\s+-r\\b", "\\bkillall\\s+python"]
    }
  }
}
```

## Cron Tool

The cron tool is used for scheduling periodic tasks.

| Config                 | Type | Default | Description                                    |
| ---------------------- | ---- | ------- | ---------------------------------------------- |
| `exec_timeout_minutes` | int  | 5       | Execution timeout in minutes, 0 means no limit |

## MCP Tool

The MCP tool enables integration with external Model Context Protocol servers.

### Global Config

| Config    | Type   | Default | Description                         |
| --------- | ------ | ------- | ----------------------------------- |
| `enabled` | bool   | false   | Enable MCP integration globally     |
| `servers` | object | `{}`    | Map of server name to server config |

### Per-Server Config

| Config                       | Type   | Required | Description                                                                       |
| ---------------------------- | ------ | -------- | --------------------------------------------------------------------------------- |
| `enabled`                    | bool   | yes      | Enable this MCP server                                                            |
| `type`                       | string | no       | Transport type: `stdio`, `sse`, `http`                                            |
| `command`                    | string | stdio    | Executable command for stdio transport                                            |
| `args`                       | array  | no       | Command arguments for stdio transport                                             |
| `env`                        | object | no       | Environment variables for stdio process                                           |
| `env_file`                   | string | no       | Path to environment file for stdio process                                        |
| `url`                        | string | sse/http | Endpoint URL for `sse`/`http` transport                                           |
| `headers`                    | object | no       | HTTP headers for `sse`/`http` transport                                           |
| `exclude_from_auto_register` | bool   | no       | Keep the server connected for internal callers, but do not expose its tools to AI |

### Transport Behavior

- If `type` is omitted, transport is auto-detected:
  - `url` is set → `sse`
  - `command` is set → `stdio`
- `http` and `sse` both use `url` + optional `headers`.
- `env` and `env_file` are only applied to `stdio` servers.

### Configuration Examples

#### 1) Stdio MCP server

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "filesystem": {
          "enabled": true,
          "command": "npx",
          "args": ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]
        }
      }
    }
  }
}
```

#### 2) Remote SSE/HTTP MCP server

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "remote-mcp": {
          "enabled": true,
          "type": "sse",
          "url": "https://example.com/mcp",
          "headers": {
            "Authorization": "Bearer YOUR_TOKEN"
          }
        }
      }
    }
  }
}
```

#### 3) Internal Engram MCP server

Use Engram as an internal strategic-memory backend by connecting its MCP server but excluding its raw `mem_*` tools from global AI tool registration. OdooClaw then exposes only the controlled `memory_save_strategic` tool.

```json
{
  "engram": {
    "enabled": true,
    "mcp_server": "engram"
  },
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "engram": {
          "enabled": true,
          "command": "engram",
          "args": ["mcp"],
          "exclude_from_auto_register": true
        }
      }
    }
  }
}
```

Expected behavior:

- `engram mcp` is connected through the MCP manager.
- Raw Engram tools such as `mem_save` are not exposed directly to the model.
- OdooClaw exposes `memory_save_strategic` for high-value memories only: decisions, bug fixes, discoveries, patterns, config, architecture, and stable preferences.

For Docker/Doodba deployments, install the `engram` binary in the OdooClaw image before enabling this server. See [Engram Internal Memory in Docker/Doodba](ENGRAM_DOCKER_DOODBA.md).

## Skills Tool

The skills tool configures skill discovery and installation via registries like ClawHub.

### Registries

| Config                             | Type   | Default              | Description             |
| ---------------------------------- | ------ | -------------------- | ----------------------- |
| `registries.clawhub.enabled`       | bool   | true                 | Enable ClawHub registry |
| `registries.clawhub.base_url`      | string | `https://clawhub.ai` | ClawHub base URL        |
| `registries.clawhub.search_path`   | string | `/api/v1/search`     | Search API path         |
| `registries.clawhub.skills_path`   | string | `/api/v1/skills`     | Skills API path         |
| `registries.clawhub.download_path` | string | `/api/v1/download`   | Download API path       |

### Configuration Example

```json
{
  "tools": {
    "skills": {
      "registries": {
        "clawhub": {
          "enabled": true,
          "base_url": "https://clawhub.ai",
          "search_path": "/api/v1/search",
          "skills_path": "/api/v1/skills",
          "download_path": "/api/v1/download"
        }
      }
    }
  }
}
```

### Learned Skills (Self-Improvement)

The agent can write its own skills while it works: a procedure it just figured
out becomes a versioned document it can load in a later task. Learned skills
are stored in `<workspace>/memory/skills.sqlite` (source of truth, with
version history) and mirrored to
`<workspace>/skills/learned/<slug>/SKILL.md` so they are also readable files.
The system prompt only carries a one-line index (`- slug: description`) under
`Learned skills`; the body is loaded on demand with `skill_view`. Durable
facts still belong to memory, not to skills.

| Config                       | Type   | Default | Description                                                                                   |
| ---------------------------- | ------ | ------- | --------------------------------------------------------------------------------------------- |
| `self_improvement.enabled`   | bool   | true    | Registers the `skill_*` tools and injects the learned-skills index.                            |
| `self_improvement.mode`      | string | `auto`  | `auto` publishes writes immediately; `propose` stores them as `proposed`, outside the index.  |
| `self_improvement.promote_on_session_close` | bool | true | Lets `session_close` propose a skill when the closed session documented a repeatable procedure. |

| Tool             | Arguments                              | Behaviour                                                                    |
| ---------------- | -------------------------------------- | ---------------------------------------------------------------------------- |
| `skill_write`    | `slug`, `name`, `description`, `body`  | Creates version 1. Rejects duplicates, invalid slugs and descriptions > 60 chars. |
| `skill_patch`    | `slug`, `body?`, `description?`        | Bumps the version and keeps the previous snapshot.                            |
| `skill_view`     | `slug`                                 | Returns the full body and records a usage.                                    |
| `skill_list`     | none                                   | Index of active learned skills.                                               |
| `skill_rollback` | `slug`, `version`                      | Restores an earlier body as a new version; history is append-only.            |
| `skill_archive`  | `slug`, `reason`                       | Retires a skill without deleting anything: keeps the row, every version and the mirror, and drops it out of the index. |
| `skill_restore`  | `slug`                                 | Brings an archived skill back to the status the mode implies (`active` in auto, `proposed` in propose) and clears the archive stamp; the only way back from `skill_archive`. |
| `session_close`  | `subject`, `agreements?`, `ids?`, `procedure?` | Writes the close record (agreements, ids touched, procedure) into the session memory and proposes a `proposed` skill when the procedure has two or more ordered steps. |

Slugs must match `^[a-z0-9][a-z0-9-]{2,63}$`. In `propose` mode writes still
land in the store, but new skills and patches stay `proposed` and are hidden
from the prompt index and `skill_list` until their status is set to `active`.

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

## Environment Variables

All configuration options can be overridden via environment variables with the format `ODOOCLAW_TOOLS_<SECTION>_<KEY>`:

For example:

- `ODOOCLAW_TOOLS_WEB_BRAVE_ENABLED=true`
- `ODOOCLAW_TOOLS_EXEC_ENABLE_DENY_PATTERNS=false`
- `ODOOCLAW_TOOLS_CRON_EXEC_TIMEOUT_MINUTES=10`
- `ODOOCLAW_TOOLS_MCP_ENABLED=true`

Note: Nested map-style config (for example `tools.mcp.servers.<name>.*`) is configured in `config.json` rather than environment variables.
