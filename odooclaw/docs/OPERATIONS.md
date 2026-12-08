# Running OdooClaw: start, stop, update, back up

OdooClaw is one long-lived process. Start it, keep it running, restart it after
a configuration change, and back up one directory. This page covers that
lifecycle for a server, for Docker and for a laptop.

## What the process needs

| Thing | Where |
|---|---|
| Binary | `./build/odooclaw` after `make build` |
| Config | `$ODOOCLAW_HOME/config.json` (default `~/.odooclaw/config.json`) |
| Workspace | `$ODOOCLAW_HOME/workspace` (AGENTS.md, skills, knowledge, memory) |
| Data written at runtime | `workspace/memory/*.db`, `workspace/knowledge/kb.sqlite`, session store |

Everything mutable lives under `$ODOOCLAW_HOME`. That single directory is the
backup unit.

## Start and stop in the foreground

```bash
odooclaw gateway
```

`Ctrl+C` (or `SIGTERM` to the PID) stops it cleanly: channels close, the HTTP
server drains, the process exits. There is no separate stop command and no
daemon mode inside the binary; process supervision belongs to systemd, Docker or
whatever runs your services.

For verbose logs while diagnosing:

```bash
odooclaw gateway --debug
```

Check it is alive without a client:

```bash
curl -s http://127.0.0.1:18790/health
curl -s http://127.0.0.1:18790/ready
```

`/health` reports the process and its checks; `/ready` reports whether the
gateway finished starting (channels up, webhooks listening). Use `/ready` for
load balancers and probes, `/health` for humans.

## Run it with systemd

```ini
# /etc/systemd/system/odooclaw.service
[Unit]
Description=OdooClaw gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=odooclaw
Environment=ODOOCLAW_HOME=/opt/odooclaw
Environment=ODOOCLAW_REPLY_TOKEN=<token shared with Odoo>
ExecStart=/opt/odooclaw/build/odooclaw gateway
Restart=on-failure
RestartSec=5
# Logs to the journal; read them with journalctl -u odooclaw -f

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now odooclaw
sudo systemctl restart odooclaw        # after a config change
sudo systemctl status odooclaw
journalctl -u odooclaw -f
```

Use `Restart=on-failure`, not `always`: a clean exit from a bad command should
not loop.

## Run it with Docker

The repository ships `docker/docker-compose.yml` with two profiles:

```bash
# long-running gateway
docker compose -f docker/docker-compose.yml --profile gateway up -d odooclaw-gateway

# one-shot query
docker compose -f docker/docker-compose.yml --profile agent run --rm odooclaw-agent -m "hola"
```

The gateway mounts `./data` on `/root/.odooclaw`, so the config and workspace
live next to the compose file and survive `docker compose down`.

On first start with an empty volume, the entrypoint runs `odooclaw onboard`,
prints that setup is complete and exits. Edit `data/config.json`, then start the
service again; from then on the entrypoint execs `odooclaw gateway`.

```bash
docker compose -f docker/docker-compose.yml --profile gateway logs -f odooclaw-gateway
docker compose -f docker/docker-compose.yml --profile gateway restart odooclaw-gateway
```

The gateway port (`18790`) must be reachable from Odoo. If Odoo runs in another
compose project, put both on the same Docker network and use the service name
as the host in the module settings.

## Update

Never `git pull` over a running install without knowing what is protected. The
repository ships a safe updater:

```bash
./scripts/update-odooclaw.sh --dry-run          # show the plan
./scripts/update-odooclaw.sh                    # update from the upstream of the current branch
./scripts/update-odooclaw.sh --ref origin/main  # update from a specific ref
```

Options: `--repo-root PATH`, `--ref REF`, `--dry-run`,
`--allow-local-modified`. It never touches `workspace/**`, `config/**`, `.env`
or `.env.*`, so your instructions, skills and credentials survive.

After the update:

```bash
make build
sudo systemctl restart odooclaw   # or: docker compose ... up -d --build
```

Rollback is the same idea in reverse: check out the previous tag, rebuild,
restart. Model files are independent of the binary and are not touched.

## Back up and restore

Everything that matters:

```
$ODOOCLAW_HOME/
├── config.json          # credentials and settings
├── workspace/
│   ├── AGENTS.md, SOUL.md, USER.md
│   ├── skills/
│   ├── memory/          # HOT/COLD memory DBs
│   └── knowledge/       # kb.sqlite and source markdown
```

```bash
# stop the gateway first, then:
tar czf odooclaw-$(date +%F).tar.gz -C "$ODOOCLAW_HOME" .
```

Restore into the same path on the target machine, start the gateway, and check
`odooclaw status` plus `/ready`. The binary, the models and the MCP servers are
installed separately; the tarball is configuration and memory, not software.

## Common operations

| Task | Do this |
|---|---|
| Change the default model | Edit `agents.defaults.model_name`, restart the gateway. See [MODELS.md](MODELS.md). |
| Add a provider key | Add or edit the entry in `model_list`, restart. `odooclaw status` confirms the default model. |
| Turn a channel on or off | Edit `channels.<name>.enabled`, restart. See [CHANNELS.md](CHANNELS.md). |
| Move the gateway port | `gateway.port`, restart, and update the URL in `mail_bot_odooclaw`. |
| Rotate the Odoo reply token | Change `ODOOCLAW_REPLY_TOKEN` in the service and the token in Odoo together, restart both sides. |
| Test a model before deploying it | `odooclaw agent -m "hola" --model <name>`. |
| See who talked to the bot | `odooclaw session list`. |
| Rebuild the tool retrieval index | `odooclaw knowledge index`. |

## When it does not start

1. `odooclaw status`: config path exists, workspace exists, model name resolves.
2. Run `odooclaw gateway --debug` in the foreground and read the first error:
   a bad JSON key, a missing token, a port already in use.
3. `curl /health`: if the process is not listening, the failure is before the
   HTTP server (config or channel init).
4. Check the port: `lsof -i :18790` (macOS/Linux) or `ss -ltnp | grep 18790`.
5. If only one channel is broken, disable it and restart: the rest of the
   gateway comes up and the log names the channel that failed.

Deeper failure modes are in [troubleshooting.md](troubleshooting.md).
