# Voice Web Calls (NRA-6794 F1)

Speech-to-speech voice calls started by the user from the **Odoo Discuss chat
window** — no telephony, no phone number, no operator. The browser captures
microphone audio, streams it to the gateway over a WebSocket, and the agent
answers with TTS audio, a line-by-line transcript and barge-in.

The Odoo side (call button, call panel, token issuer) lives in the
`mail_bot_odooclaw` addon (`controllers/call.py` + OWL assets); this document
covers the gateway channel.

## Architecture

```
Odoo Discuss (button) ──POST /odooclaw/call/token──▶ Odoo (issues v1 HMAC token)
Browser ◀──ws /voice/web/ws──▶ Gateway voice channel
   │  auth (first message, token)                     │
   │  ready (sample rates)                            ├── STT endpoint (voice.stt, turn end)
   │  PCM16 mono 16 kHz binary frames (user audio)    ├── agent bus (channel=voice)
   │  PCM16 mono 24 kHz binary frames (agent audio)   │     └── voice turn profile (D4)
   │  control: start / interrupt / end                └── TTS endpoint (voice.tts, per sentence)
```

- **Transport**: one WebSocket per call. Client binary frames are PCM16-LE
  mono at the capture rate (16 kHz, 20–40 ms each). Server binary frames are
  PCM16-LE mono at the playback rate declared in `ready` (24 kHz by default).
- **Auth**: the FIRST WebSocket message must be
  `{"type":"auth","token":"v1.<payload>.<mac>"}` inside the auth window
  (`auth_timeout_seconds`, default 5). The token is **never** in the URL or a
  query parameter. Any other first message (including audio) closes the
  connection with 1008.
- **Token format** (same as the `/app/` channel, PR #159):
  `v1.<b64url(payload)>.<b64url(HMAC-SHA256(secret, "v1."+b64url(payload)))>`,
  Raw-URL-safe base64 without padding. Claims: `v=1`, `sub` (Odoo
  `res.users.id`), `iat`, `exp` (TTL ≤ 900 s), `jti`, `aud` (gateway
  `public_url`), optional `db`. Verification is constant-time and fail-closed
  (`invalid_token`, `token_expired`, `wrong_audience`, `bad_claims`). The
  shared secret (`voice.web.token_secret`) must be at least 32 bytes and is
  configured identically in the gateway and in Odoo.
- **Turn detection**: server-side energy VAD (`vad_threshold` RMS over the
  16-bit scale). A turn ends after ≥ `min_speech_ms` of speech followed by
  ≥ `min_silence_ms` of silence (defaults 400/700 ms). STT runs at turn end
  (F1 fallback (b): the voice-bridge streaming mode is an open infra gate,
  F0 — see "Open items").
- **Speech output**: TTS per sentence; sentences stream as ~20 ms binary
  frames at the declared playback rate (resampled if the TTS endpoint answers
  at another rate).
- **Barge-in (interrupt)**: the browser runs a local VAD and, on ≥ 300 ms of
  speech during playback, stops playback and sends
  `{"type":"interrupt"}`. The gateway stops speaking the current response
  (remaining sentences are dropped) and returns to `listening`. The agent
  turn is **not** canceled: the assistant message still lands in the session
  history, and a new question queues after it.
- **Sessions**: one session per call. The channel publishes inbound messages
  with `voice_call_id` metadata; the agent loop synthesizes the session key
  `agent:<agent>:voice:<callID>` and the registry document `call:<callID>`.
  On hangup a one-line summary touches the registry (channel `voice`).

## WebSocket protocol

Client → server control messages (JSON text):

| Message | Meaning |
|---|---|
| `{"type":"auth","token":"v1..."}` | must be the first message, inside the auth window |
| `{"type":"start"}` | the browser is ready to capture |
| `{"type":"interrupt"}` | barge-in: stop speaking the current response |
| `{"type":"end"}` | the caller hangs up |

Server → client events (JSON text) and binary audio:

| Event | Fields | Meaning |
|---|---|---|
| `ready` | `call_id`, `sample_rate`, `capture_rate`, `voice`, `language` | call accepted |
| `state` | `state`: `listening` \| `thinking` \| `speaking` | panel state |
| `transcript` | `role`: `user` \| `assistant`, `text` | line-by-line transcript |
| `warning` | `code`: `duration_80` \| `cost` \| `tools` | limit approaching |
| `error` | `code`: `invalid_token`, `token_expired`, `wrong_audience`, `bad_claims`, `auth_timeout`, `auth_required`, `busy`, `per_user_limit`, `stt_error`, `tts_error`, `internal_error` | failure (usually followed by close) |
| `closed` | `reason`: outcome constant | call ended |

## Configuration (`voice.web`)

Fail-closed: with `enabled=false` the channel does not mount; with
`enabled=true` but a missing/short `token_secret` or missing `public_url`, the
factory refuses and the gateway logs the error instead of mounting a channel
it cannot authenticate against.

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `false` | mount the channel |
| `token_secret` | — | shared HMAC secret, ≥ 32 bytes |
| `public_url` | — | gateway base URL; the token audience |
| `model` | agent model | voice LLM model override |
| `max_tokens` | 256 (cap 256) | voice answer budget |
| `temperature` | 0.2 | low, deterministic |
| `voice` | `Alba` | TTS voice name |
| `language` | `es` | STT language hint |
| `capture_rate` / `sample_rate` | 16000 / 24000 | PCM rates |
| `max_tools` | 8 (cap 8) | voice tool-selection cap, no skill pinning |
| `max_tool_iterations` | 4 | per-turn iteration cap |
| `tool_result_max_chars` | 1500 | per-turn tool-result masking |
| `max_concurrent_calls` | 2 | global limit (`busy` denial) |
| `max_calls_per_user` | 1 | per-user limit (`per_user_limit` denial) |
| `max_duration_seconds` | 600 | warn at 80%, hang up at 100% |
| `max_tool_calls` | 20 | per call; hang up when reached |
| `max_cost_usd` / `cost_usd_per_1k_tokens` | 0 (disabled) | token-estimated cost limit |
| `silence_timeout_seconds` | 30 | hang up while listening |
| `hold_prompt_after_seconds` | 2 | filler prompt if no audio yet |
| `vad_threshold`, `min_speech_ms`, `min_silence_ms` | 500, 400, 700 | end-of-turn VAD |
| `auth_timeout_seconds` | 5 | first-message window |
| `metrics_token`, `metrics_keep` | "" (disabled), 100 | `/voice/metrics` gate |

Prompt overrides: `greeting`, `hold_prompt`, `silence_warning`,
`duration_warning`, `cost_warning`, `tool_limit_warning`, `error_prompt`,
`farewell`, `voice_instruction` (appended to the minimal voice system prompt:
"Responde en 1 a 3 frases, en español, sin markdown ni listas.").

## Voice turn profile

A turn on channel `voice` runs with a profile that never mutates the shared
agent instance (concurrent calls are safe):

- minimal system prompt (identity + tool contract + voice instruction), no
  skills/AGENTS.md/memory, ≤ ~1500 tokens;
- `max_tokens` ≤ 256, low temperature, model override;
- `chat_template_kwargs: {"enable_thinking": false}` passed through the
  openai-compat provider (vLLM/llama.cpp);
- tool selection capped at `max_tools` (≤ 8) without skill pinning;
- ≤ `max_tool_iterations` iterations;
- tool results masked to `tool_result_max_chars` via message metadata.

The bus worker publishes per-response `tool_calls` and usage-token metadata
back to the channel, which enforces the per-call tool limit and the cost
estimate.

## Metrics

`GET /voice/metrics` (header `X-OdooClaw-Voice-Token` or `?token=`, gated by
`metrics_token`; disabled when empty) returns the p50/p95 report over the last
`metrics_keep` calls: greeting latency, per-turn latency (speech end → first
audio) with the A14 stage breakdown (STT, LLM), turns, tool calls, barge-ins,
estimated cost and outcomes.

Rejected attempts (bad token, busy, per-user limit) and finished calls are
recorded through the `CallRecorder` sink (default: structured log). Audio is
**not stored** by default; transcripts live only in the call record and the
session registry.

## Open items (F0)

The voice-bridge streaming mode (F0 on 192.168.1.22:8011) is an **open infra
gate**: the server rejects `mode=streaming` (500) and `response_format=pcm`
(400). F1 therefore uses the spec-sanctioned fallbacks — STT at turn end and
TTS per sentence — which keep the whole protocol working over the offline
endpoints. When F0 lands, the channel keeps its interface; only the STT/TTS
call sites change.

## Testing

- `go test ./pkg/channels/voice/` — protocol tests with a simulated browser
  client (auth window, bad token, ready/greeting, turn → STT → inbound bus,
  barge-in, limits, concurrency, metrics gate) plus unit tests for the token
  format, VAD, sentence splitting, WAV and metrics.
- `go test ./pkg/agent/ -run Voice` — voice turn profile (options, iteration
  cap, system prompt, session key, stats).
- Browser E2E (Chromium fake-audio) runs in staging as part of the verify
  step.