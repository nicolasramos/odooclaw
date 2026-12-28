# The OdooClaw Tower

The tower is a 3D low-poly office building embedded in Odoo Discuss, fed live by the client's own database. There is no demo data: every counter comes from the Odoo environment and the rooms are built from the domains and installed apps of that database.

It ships as the `odooclaw_tower` addon in [nicolasramos/odoo-addons](https://github.com/nicolasramos/odoo-addons) on branches 16.0, 17.0, 18.0, 19.0 and 20.0.

## What you see

- Menu **Discuss > La Torre** opens the full-screen tower; a **Torre** button in the systray opens it in a dialog from any screen.
- One **office per domain** and per installed app, with a live counter from the database. A room with something pending lights up and draws a ring on the floor.
- The HUD groups the building by plants and rooms, filters by company or **Solo mío**, highlights **Lo que quema** (the room that needs attention first), and switches day/night.
- Clicking a room opens its detail: its counters, first records and a **chat** with OdooClaw. The chat posts into the user's private chat with the bot, adds the room's real counters as context, and shows the answers in the tower itself.
- Language: the page is bilingual Spanish/English; the addon ships a Spanish translation.

## How it works

- `GET /odooclaw/tower` renders the one-file tower with the state computed server-side by `build_state(env)` from `models/tower_estado.py`. The room catalogue (`SALAS`) and plants (`PLANTAS`) are data there, not screenshots.
- `GET /odooclaw/tower/estado` returns the same state as JSON (cached 30 seconds) with a `modo` parameter (`empresa` or `mio`).
- `POST /odooclaw/tower/ask` posts the chat question from the tower; it requires the `X-Tower: 1` header and a same-origin request. `GET /odooclaw/tower/reply` reads the bot's answers after a message id.
- `odooclaw.tower.snapshot` stores a daily snapshot per room and company, so the tower can show deltas against yesterday.
- Configuration parameters: `odooclaw.tower_url` redirects `/odooclaw/tower` to another host; `odooclaw.tower_nucleo` names the model shown at the building's core (default `agente-odoo`).

## Configuration in Odoo

**Settings > Torre OdooClaw** (administrators only):

- **Alertas** (`odooclaw.tower.alert`): one row per room counter with label, room, key, model, Odoo domain, level (`alerta`, `cola`, `info`), days, threshold, company and active flag. Domains accept placeholders `$today`, `$now`, `$now7`, `$minus30`, `$days`, `$threshold`. **Probar ahora** evaluates the alert without saving and stores `last_value`, `last_error`, `last_run` and `last_duration_ms`.
  - Default alerts are seeded idempotently. A room with rows uses only its active rows; if all are off, the room shows no counters. A room without rows keeps the built-in signals.
- **Accesos directos** (`odooclaw.tower.shortcut`): the destination of the **Ir a ...** button of each room (label, room, model, domain, view `list`/`kanban`/`form`, sequence, active, company). One shortcut per catalogued room is seeded with the parent view of its app; clicking the button raises `tower_open_list` and the Odoo client opens that list and filter.

Regular users have read access to the tower and its administrative models; editing alerts or shortcuts requires `base.group_system`.

## Install and test

```bash
# in an Odoo addons path (branch 16.0..20.0 matching your Odoo)
odoo-bin -d <database> -i odooclaw_tower --stop-after-init
```

`odooclaw_tower` depends on `mail` and `web`; the chat inside the tower needs `mail_bot_odooclaw` and its OdooClaw bot user. The suite covers state from this database, levels and priority, plant prefixes, deltas, the route, seeded alerts/shortcuts, configurable levels and shortcut editing.

See the module README at [odooclaw_tower/README.md](https://github.com/nicolasramos/odoo-addons/blob/18.0/odooclaw_tower/README.md) for the field reference and how to regenerate the one-file tower.
