# Voice Calls (F1 MVP)

Real-time speech-to-speech telephone calls for OdooClaw: the caller talks to
the same agent that answers chat channels, with per-call sessions, tool use
and the usual gates — over Twilio Media Streams.

Scope of F1 (what this document covers):

- Twilio inbound webhook → TwiML → bidirectional WebSocket media stream
- μ-law 8 kHz ↔ PCM 16 kHz codec, energy VAD with end-of-turn detection
- Half-duplex conversation (agent speaks, caller listens; barge-in is F2)
- STT at turn end → agent bus (`channel=voice`, one session per call) →
  TTS per sentence → audio back to the caller
- Fail-closed security: signature validation, allowlist, ephemeral stream tokens
- Limits: duration (with 80% warning), tool calls, concurrency, per-caller,
  silence timeout, estimated cost cap
- Latency metrics (p50/p95) behind a token-gated endpoint

Explicitly out of F1 (tracked as F2/F3 or human-gated): call recording and
consent announcements, barge-in, outbound dialing (F3), the Odoo
`odooclaw.call` durable record (odoo-addons integration), real-Twilio-account
E2E (the operator account is human-gated) and session-close summaries.

## Architecture

```
Twilio  ──POST /voice/incoming──▶  VoiceChannel.handleIncoming
   │        (signed webhook)         ├─ HMAC signature check (fail-closed, 403)
   │                                 ├─ allowlist check (empty list = deny all)
   │                                 ├─ busy checks (concurrency cap, 1 per caller)
   │◀── TwiML <Connect><Stream url> ─┘  and issues an ephemeral WSS token
   │
Twilio  ──GET /voice/stream?call_sid&token&caller──▶  handleStream
   │        (WebSocket upgrade; token verified BEFORE upgrade)
   │
   ╰── media frames (base64 μ-law 8 kHz) ──▶ Call.run()
          ├─ decode → resample to 16 kHz → energy VAD (TurnDetector)
          ├─ end of turn (speech ≥ min_speech_ms, silence ≥ min_silence_ms)
          ├─ STT (OpenAI-compatible /audio/transcriptions) on the turn WAV
          ├─ bus.PublishInbound → agent loop (session "agent:<id>:voice:<callSID>")
          ├─ agent answers → bus outbound → Call.deliver()
          └─ SplitSentences → TTS (/audio/speech, WAV) → resample to 8 kHz
             → μ-law encode → media frame back to the caller
```

Files: `pkg/channels/voice/` — `channel.go` (HTTP surface, config defaults,
factory), `call.go` (per-call lifecycle, timers, audio pipeline),
`codec.go` (G.711 μ-law + resampling), `vad.go` (end-of-turn detector),
`security.go` (Twilio signature, stream tokens, number allowlist),
`metrics.go` (p50/p95 store), `wav.go`, `sentence.go`, `recorder.go`
(call records sink).

## Tool-call accounting

The agent session history does not store tool calls, so the loop counts them
per response and publishes the number as `OutboundMessage.Metadata
["tool_calls"]` (`pkg/agent/loop.go`). The voice channel accumulates it per
call and hangs up with a spoken notice when `max_tool_calls` is reached.
Other channels ignore the metadata.

## Security model (fail-closed)

Voice is public ingress — every default that is permissive for chat channels
is inverted here (spec D6):

1. **Webhook signatures**: `X-Twilio-Signature` (HMAC-SHA1 over the request
   URL + sorted params) is validated against `auth_token`. Mismatch → 403 and
   a rejected record (`denied_signature`). The signature base URL is
   `public_base_url` when set, otherwise `X-Forwarded-Proto` + `Host`.
2. **Allowlist**: `allow_list` holds E.164-ish caller numbers (normalized:
   digits only, `00` → `+`, always `+`-prefixed). An EMPTY allowlist denies
   everyone. Rejected → `<Say>` + `<Hangup>` TwiML and a `denied_allowlist`
   record. Caller ID is UX/allowlist input only — never authentication.
3. **Ephemeral stream tokens**: the webhook answers with a
   `wss://…/voice/stream?call_sid=…&token=…` URL whose token is
   `base64url(callSID).expiry.HMAC-SHA256` (5 min TTL). The WebSocket
   endpoint verifies the token BEFORE upgrading; invalid → 401.
4. **Busy limits**: `max_concurrent_calls` (default 2) and one active call
   per caller; violations get the busy TwiML and a `denied_busy` record.
5. **Dedicated Odoo user**: agent tool calls run as `odoo_user_id` (a
   low-privilege user), not as the caller.

Every attempt — answered or rejected — produces one `CallRecord` through the
`CallRecorder` interface. F1 default sink: structured logs (`LogRecorder`,
transcript at debug level only — it is personal data). The Odoo delivery
(`odooclaw.call` in mail_bot_odooclaw) plugs into the same interface.

## Configuration

All keys live under `voice` (`config/config.example.json` has a full block).
Environment overrides use the `ODOOCLAW_VOICE_CALL_*` names on the call keys.

| Key | Default | Meaning |
|---|---|---|
| `stt.base_url` / `stt.model` | — / whisper-1 | OpenAI-compatible `/audio/transcriptions` endpoint (required) |
| `tts.base_url` / `tts.model` / `tts.format` | — / tts-1 / wav | OpenAI-compatible `/audio/speech` endpoint (required) |
| `call.enabled` | false | Enables the channel (Manager gate) |
| `call.provider` | — | `"twilio"` in F1; others are adapters |
| `call.auth_token` | — | Operator webhook signing secret (required) |
| `call.public_base_url` | — | Public origin for signature base + wss URL; derived from request when empty |
| `call.agent_id` | — | Pins the answering agent; empty → router default peer session |
| `call.odoo_user_id` | — | Dedicated low-privilege Odoo user tools run as |
| `call.allow_list` | **empty = deny all** | Caller numbers (E.164-ish) |
| `call.language` | es | STT language hint + voice resolution key |
| `call.voice` / `call.voices` | Alba | Default voice; `voices` maps `"<agent>:<lang>"` then `"<lang>"` overrides. Unknown voices fall back to Alba |
| `call.greeting`, `farewell`, `hold_prompt`, `busy_prompt`, `not_allowed_prompt`, `duration_warning`, `cost_warning`, `tool_limit_prompt`, `voice_error_prompt` | Spanish | Caller-facing notices |
| `call.max_duration_seconds` | 600 | Hard cap; spoken warning at 80%, farewell + hangup at 100% |
| `call.max_tool_calls` | 20 | Per call; exceeded → spoken notice + hangup |
| `call.max_concurrent_calls` | 2 | Plus one call per caller |
| `call.silence_timeout_seconds` | 15 | No caller audio → farewell + hangup |
| `call.hold_prompt_after_seconds` | 2 | Slow agent → brief spoken hold notice (once per turn) |
| `call.max_cost_usd` | 0 (unlimited) | Estimated-cost cap; exceeded → cost warning + hangup |
| `call.cost_per_minute_usd` | 0.0129 | Operator minutes estimate (Twilio inbound + media streams) |
| `call.metrics_token` | — (route disabled) | Query token for `/voice/metrics` |
| `call.metrics_keep` | 100 | Ring size of the metrics store |
| `call.vad_threshold` | 500 | RMS energy threshold (16-bit scale) |
| `call.min_speech_ms` / `min_silence_ms` | 400 / 700 | End-of-turn detection window |

## Twilio setup (operator side)

1. Buy/attach a phone number with **Voice** capability; enable ELASTIC
   SIP/Media Streams where required by the region.
2. Configure the webhook: `POST https://<public_base_url>/voice/incoming`,
   content type `application/x-www-form-urlencoded`. The gateway answers with
   TwiML `<Connect><Stream url="wss://…/voice/stream?…"/>`.
3. Store the account **Auth Token** in `call.auth_token`
   (`ODOOCLAW_VOICE_CALL_AUTH_TOKEN`). Signatures are validated against the
   PUBLIC url — behind a TLS proxy set `call.public_base_url` so Twilio and
   the gateway agree on the signed origin.
4. Populate `call.allow_list` with the numbers allowed to reach the agent.
   Leaving it empty denies everyone (fail-closed).

## Metrics

`GET /voice/metrics?token=<metrics_token>` returns the p50/p95 report over
the last `metrics_keep` calls (nearest-rank percentiles):

```json
{"calls": 12, "turns": 30, "greeting_p50_ms": 412.5, "greeting_p95_ms": 980.1,
 "turn_p50_ms": 1420.3, "turn_p95_ms": 3100.9, "avg_cost_usd": 0.041,
 "outcomes": {"completed": 10, "silence_timeout": 2}}
```

- `greeting_*`: WebSocket accept → first audio sample reaching the caller.
- `turn_*`: caller speech end → first response audio of that turn.

Without a configured token the route is disabled (404); wrong token → 401.

## Testing without spending real minutes

The suite drives the channel with a **simulated caller** speaking the same
WebSocket protocol (spec D7): fake STT/TTS HTTP servers, a signed webhook
helper (`twilioSign`) and a fake recorder. `TestSimulatedCallEndToEnd` walks
a full call: webhook → TwiML → stream dial → greeting → turn → inbound on
the bus (channel, session key, sender, metadata asserted) → spoken response
→ hangup → record + metrics. Limit paths (duration, cost, tools, silence),
the hold prompt, STT failure and voice fallback each have their own test.

```bash
go test ./pkg/channels/voice/... ./pkg/voice/... -count=1
```

A real-Twilio E2E remains for when the operator account exists (human-gated);
the simulated client keeps every gateway-side behavior covered meanwhile.

## Known limitations (F1)

- Half-duplex: caller audio while the agent speaks is discarded (barge-in F2).
- The stream token binds `call_sid`, not the caller number; the caller comes
  from the webhook-issued query param. Acceptable for F1 (the URL is only
  issued after signature + allowlist checks); bind both if the endpoint is
  ever exposed beyond Twilio.
- The greeting waits for the operator's `start` frame: its `streamSid` is
  required for media to be accepted, so frames before `start` are ignored.
- On a quiet line the operator keeps sending 20 ms silence frames; the silence
  timeout only re-arms on caller voice (or while the agent speaks), so a
  caller who never talks is greeted, told goodbye and hung up.
- Cost is an estimate from elapsed wall time × `cost_per_minute_usd`; the
  operator invoice remains the source of truth.
- No recording/consent yet (F2, and recording law varies by jurisdiction).