# Channels: Telegram, Discord, Slack, WhatsApp and the rest

OdooClaw talks Odoo out of the box. Every other channel is optional and off by
default: the same gateway that answers Discuss can also answer Telegram,
Discord, Slack, WhatsApp, WeCom, Feishu, DingTalk, LINE, QQ, OneBot and MaixCam.
This guide covers configuring them, testing them and the security switch that
matters most (`allow_from`).

- Every channel lives under the `channels` key of `config.json`
  (`$ODOOCLAW_HOME/config.json`, default `~/.odooclaw/config.json`).
- Every field can also be set with an environment variable named
  `ODOOCLAW_CHANNELS_<CHANNEL>_<FIELD>`, for example
  `ODOOCLAW_CHANNELS_TELEGRAM_TOKEN` or `ODOOCLAW_CHANNELS_TELEGRAM_ENABLED`.
- Channels start with the gateway. After editing the config, restart the
  gateway (see [OPERATIONS.md](OPERATIONS.md)).
- Channels are independent: a Telegram chat and an Odoo Discuss thread never
  share conversation state.

## The fields every channel has

| Field | Type | Meaning |
|---|---|---|
| `enabled` | bool | Starts the channel when the gateway boots. `false` by default. |
| `allow_from` | string[] | Who may talk to the bot. **Empty means everyone.** |
| `reasoning_channel_id` | string | Optional. Where to stream the model's reasoning/progress while it works. Leave empty to disable. |
| `group_trigger` | object | `{"mention_only": true}` or `{"prefixes": ["!claw"]}`. Controls when the bot answers in group chats. |

### `allow_from`: the one setting to get right

`allow_from` is an allowlist of sender IDs. An empty list is treated as
"allow anyone", which is the right default for a private Odoo gateway and the
wrong default for a public Telegram bot.

```go
// pkg/channels/base.go
func (c *BaseChannel) IsAllowed(senderID string) bool {
    if len(c.allowList) == 0 {
        return true
    }
    ...
}
```

Put every user who may use the bot in the list. In group chats, anyone who can
post can trigger the bot unless `group_trigger` narrows it down. The bot still
executes Odoo tools with the requesting user's Odoo permissions, so Odoo record
rules keep applying; the allowlist protects your model budget and your chat
surface, not your ERP data.

### `group_trigger`: when the bot speaks in a group

The default is permissive: with no `group_trigger`, the bot answers every
message in a group it is a member of. Two ways to narrow it:

```json
"group_trigger": { "mention_only": true }
```

```json
"group_trigger": { "prefixes": ["!claw", "/ask"] }
```

A mention always wins, even with `mention_only` or a prefix list. When a
message matches a prefix, the prefix is stripped before the model sees it.

### `reasoning_channel_id`

If the model has reasoning enabled, intermediate thoughts are posted to this
channel ID instead of the conversation. Useful for a private "bot log" channel.
Leave it empty and reasoning stays out of the chat.

## Odoo (the default channel)

```json
"odoo": {
  "enabled": true,
  "webhook_host": "0.0.0.0",
  "webhook_port": 18790,
  "webhook_path": "/webhook/odoo",
  "target_db": "${ODOO_DB}",
  "allow_group_mentions": false,
  "webhook_token": "",
  "allow_from": []
}
```

- `webhook_port` / `webhook_path` are what the `mail_bot_odooclaw` module posts
  to. If you move them, update the module settings in Odoo.
- `allow_group_mentions` (default `false`) decides whether the bot answers
  `@OdooClaw` mentions in Odoo group channels and record chatter. Direct
  messages always work. Leave it off if the bot should stay 1:1.
- `target_db` pins the database used when the gateway calls back into Odoo. Set
  it explicitly when the Odoo server hosts more than one database, otherwise
  replies can fail with `404`.
- `webhook_token` is optional: when set, inbound webhook requests must present
  the same token, which the Odoo module sends. Empty means no check on the
  inbound side.
- Replies need `ODOOCLAW_REPLY_TOKEN` in the gateway environment and the same
  token configured in Odoo. The gateway rejects `/odooclaw/reply` without it.
- `allow_from` is normally empty here: access is already gated by Odoo itself.

Odoo setup (module install, bot user, Discuss behaviour) is covered in
[GUIDE_DOODBA_SETUP_EN.md](GUIDE_DOODBA_SETUP_EN.md) and
[GUIA_DOODBA_PUESTA_EN_MARCHA_ES.md](GUIA_DOODBA_PUESTA_EN_MARCHA_ES.md).

## Telegram

1. Open Telegram, talk to **@BotFather**, send `/newbot`, pick a name and a
   username. BotFather returns a token that looks like
   `123456789:AA...`.
2. Get your numeric user ID: send any message to **@userinfobot** and copy the
   `Id` it returns. `allow_from` uses IDs, not usernames.
3. Configure the channel:

```json
"telegram": {
  "enabled": true,
  "token": "123456789:AA...",
  "allow_from": ["123456789"],
  "group_trigger": { "mention_only": true }
}
```

4. Restart the gateway and send the bot a direct message.

Notes:

- `base_url` points the bot at a self-hosted Bot API server; leave it empty for
  `api.telegram.org`.
- `proxy` accepts an HTTP/SOCKS proxy URL when Telegram is not reachable
  directly.
- In groups, add the bot as a member and mention it by its `@username`. With
  `mention_only: true` it ignores everything else.
- Voice notes work: audio is transcribed through the `whisper-stt` MCP server.
  See [VOICE_FEATURES.md](VOICE_FEATURES.md).

## Discord

1. Create an application at <https://discord.com/developers/applications>, add
   a **Bot**, copy the bot token.
2. Enable the **Message Content Intent** for the bot. Without it the bot
   receives message events with empty content.
3. Invite the bot to your server with the `bot` scope and permission to read
   and send messages.
4. Configure:

```json
"discord": {
  "enabled": true,
  "token": "YOUR_DISCORD_BOT_TOKEN",
  "allow_from": [],
  "group_trigger": { "mention_only": true }
}
```

`mention_only` (top-level boolean) also exists for backwards compatibility;
`group_trigger.mention_only` is the field to use in new deployments.

## Slack

Slack uses **Socket Mode**, so the gateway needs no public URL.

1. Create an app at <https://api.slack.com/apps>.
2. Enable **Socket Mode** and generate an app-level token (`xapp-...`) with
   `connections:write`.
3. Add a bot user, install the app to the workspace, copy the bot token
   (`xoxb-...`).
4. Grant the bot the scopes it needs for the conversations it will read and
   write (`chat:write` plus the history scopes for those conversations) and
   subscribe to message events.
5. Configure:

```json
"slack": {
  "enabled": true,
  "bot_token": "xoxb-...",
  "app_token": "xapp-...",
  "allow_from": []
}
```

Both tokens are required; the channel refuses to start with only one.

## WhatsApp

There are two backends. Pick one.

**Bridge mode** (default, `use_native: false`): run a WhatsApp bridge that
speaks the same protocol and point `bridge_url` at it.

```json
"whatsapp": {
  "enabled": true,
  "use_native": false,
  "bridge_url": "ws://localhost:3001",
  "allow_from": []
}
```

**Native mode** (`use_native: true`): the binary talks to WhatsApp directly and
keeps the session in a SQLite store. On first start it prints a QR code; scan
it with WhatsApp on your phone (Linked devices). The session survives restarts
in `session_store_path`.

```json
"whatsapp": {
  "enabled": true,
  "use_native": true,
  "session_store_path": "~/.odooclaw/whatsapp.db",
  "allow_from": []
}
```

Native mode needs a binary built with the `whatsapp_native` tag
(`make build-whatsapp-native`); the default build runs the stub and logs that
native WhatsApp is not compiled in.

## WeCom (three variants)

| Key | Use when | Required fields |
|---|---|---|
| `wecom` | Group robot webhook | `token`, `encoding_aes_key`, `webhook_url` or `webhook_path` |
| `wecom_app` | WeCom internal app | `corp_id`, `corp_secret`, `agent_id`, `token`, `encoding_aes_key` |
| `wecom_aibot` | Intelligent bot | `token`, `encoding_aes_key`, optional `max_steps`, `welcome_message` |

All three accept `allow_from`, `reply_timeout` (seconds) and
`reasoning_channel_id`.

## Feishu

```json
"feishu": {
  "enabled": true,
  "app_id": "cli_...",
  "app_secret": "...",
  "encrypt_key": "...",
  "verification_token": "...",
  "allow_from": []
}
```

Create the app in the Feishu open platform, enable the bot capability and the
message events, then copy the four credentials from the app console.

## DingTalk

```json
"dingtalk": {
  "enabled": true,
  "client_id": "...",
  "client_secret": "...",
  "allow_from": []
}
```

Create a robot in the DingTalk developer console in Stream mode and use its
`client_id` / `client_secret`.

## LINE

```json
"line": {
  "enabled": true,
  "channel_secret": "...",
  "channel_access_token": "...",
  "webhook_path": "/webhook/line",
  "allow_from": []
}
```

LINE requires a public HTTPS endpoint for its webhook: point the LINE console
at `https://<your-host><webhook_path>` and set `gateway.tls` or put the gateway
behind a reverse proxy.

## QQ (official bot)

```json
"qq": {
  "enabled": true,
  "app_id": "...",
  "app_secret": "...",
  "allow_from": []
}
```

Credentials come from the QQ bot developer console.

## OneBot (QQ via OneBot v11)

```json
"onebot": {
  "enabled": true,
  "ws_url": "ws://127.0.0.1:6700",
  "access_token": "",
  "reconnect_interval": 5,
  "group_trigger_prefix": ["!claw"],
  "allow_from": []
}
```

`group_trigger_prefix` is the OneBot spelling of `group_trigger.prefixes`.

## MaixCam

```json
"maixcam": {
  "enabled": true,
  "host": "192.168.1.50",
  "port": 8080,
  "allow_from": []
}
```

The gateway connects to the camera's HTTP API. This channel is for hardware
demos; it has no authentication beyond `allow_from`.

## App (the mobile-client HTTP surface)

```json
"app": {
  "enabled": false,
  "token_secret": "",
  "public_url": "",
  "allow_insecure_http": false,
  "turn_timeout_seconds": 120,
  "max_jobs_per_session": 50
}
```

The `/app/` channel is the HTTP surface the OdooClaw mobile app talks to
(NRA-6107): sessions, transcript, artifacts, scheduled jobs and streaming
turns, all behind a short-lived stateless token. It is a separate mount from
the Odoo channel — enabling it never touches `/webhook/odoo`.

- The channel is **default-deny**: it is only mounted when `enabled` is true,
  `token_secret` is at least 32 bytes, and `public_url` is set. An
  `http://` public URL is only accepted with `allow_insecure_http` (local
  verification) or a localhost host; anything else logs a WARN and refuses.
- `token_secret` signs and verifies the app tokens (HMAC-SHA256, format
  `v1.<payload>.<mac>`). Tokens are stateless and expire on their own: the
  gateway never stores them. The Odoo module (`mail_bot_odooclaw`) mints them
  for the already-authenticated user and hands the app its gateway URL.
- `public_url` (no trailing slash) binds the token audience: a token minted
  for another gateway does not verify here. That is the per-client isolation.
- Every request needs `Authorization: Bearer <token>`. The token is never
  logged and never accepted in the query string. Sessions are per user +
  workspace + document: a session of another user is a 404, never a 403.
- `POST /app/sessions/{id}/message` streams the turn as Server-Sent Events
  (`accepted`, `progress`, `delta`, `done`/`error`). The turn keeps running
  in the engine even if the client disconnects; the app re-reads the session
  afterwards.
- `GET /app/sessions/{id}/artifacts` is a pass-through read against the
  Odoo module (`{ODOO_URL}/odooclaw/session/{id}/artifacts`, authenticated
  with `channels.odoo.webhook_token`). Without `ODOO_URL` it answers
  503 `artifact_source_unconfigured`; when the module does not expose the
  route yet it answers 501 `artifacts_not_supported`.
- `turn_timeout_seconds` bounds how long the SSE stream waits for the turn
  before emitting an `error` event (default 120). The turn is not cancelled.
- `max_jobs_per_session` caps the scheduled jobs one session can own
  (default 50); exceeding it answers 409 `job_limit`.

## One bot per channel, several channels per bot

You can enable as many channels as you want at the same time. To send different
traffic to different agents (different workspace, different model), use
`bindings`. A binding matches on `channel`, `account_id`, `peer` or `guild_id`
and routes the message to an agent:

```json
"bindings": [
  {
    "agent_id": "crm",
    "match": { "channel": "odoo", "peer": { "kind": "group", "id": "crm.lead_*" } }
  },
  {
    "agent_id": "support",
    "match": { "channel": "telegram" }
  }
]
```

The full routing rules (priority order, wildcard peer IDs, DM vs group) are in
[multi-agent.md](multi-agent.md).

## Test a channel in four steps

1. Enable exactly one channel and set `allow_from` to your own user ID.
2. Restart the gateway and read the startup log: each enabled channel logs that
   it started or why it did not.
3. Send a direct message. If nothing comes back, check `GET /health` and
   `GET /ready` on the gateway port.
4. For group chats, mention the bot or send the configured prefix, then check
   that a message without the mention is ignored.

## Troubleshooting

| Symptom | First check |
|---|---|
| Channel does not start | `enabled: true`, required credentials present, restart done |
| Bot ignores you in DM | `allow_from` does not contain your ID (or contains a username instead of an ID) |
| Bot answers everything in a group | No `group_trigger`; add `mention_only` or `prefixes` |
| Slack refuses to start | Both `bot_token` and `app_token` set; Socket Mode enabled |
| WhatsApp native prints a stub error | Binary built without `whatsapp_native`; use `make build-whatsapp-native` |
| Odoo replies 404 | `target_db` unset on a multi-database Odoo, or `ODOOCLAW_REPLY_TOKEN` missing |
| LINE webhook never arrives | Webhook URL is not public HTTPS or path does not match `webhook_path` |
