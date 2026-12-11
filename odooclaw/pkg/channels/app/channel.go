// Package app implements the mobile-client channel (NRA-6107): the HTTP
// surface the OdooClaw app talks to. It is one more channel of the engine,
// mounted on the shared mux at /app/ with its own stateless token — the
// Odoo channel is not touched.
package app

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/agent"
	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/cron"
	"github.com/nicolasramos/odooclaw/pkg/logger"
)

// drainTimeout bounds how long the turn boundary waits for the channel worker
// to deliver the turn's pending outbounds before emitting the terminal event
// (NRA-6107 round 3, CRITICAL 1). The app channel delivers synchronously, so
// this is a safety net for any outbound still in the worker queue; it is kept
// short so a stuck worker cannot hang the boundary, and on timeout the stream
// still closes (the delta may be lost, but the stream must not leak).
const drainTimeout = 2 * time.Second

// Channel serves the /app/ HTTP surface.
type Channel struct {
	*channels.BaseChannel
	cfg     config.AppConfig
	bus     *bus.MessageBus
	reader  agent.SessionReader
	crons   *cron.CronService
	odooURL string
	// odooToken authenticates the gateway's reads against the Odoo module
	// (§5.6): channels.odoo.webhook_token, never the app token secret.
	odooToken string
	// streams maps the chatID of an in-flight turn to its SSE stream.
	streams sync.Map // chatID -> *turnStream
	// dedupe remembers (sessionID, client_message_id) for the dedup window.
	dedupe sync.Map // key -> time.Time
	// dedupeTTL is how long a client_message_id is remembered.
	dedupeTTL time.Duration
	// limiter is the per-subject request budget on the /app/ surface
	// (NRA-6107 security triage). Built from cfg.RateLimitPerMinute.
	limiter *rateLimiter
	// noRevocationWarned fires the "revocation not enforceable" warning
	// once, not per request.
	noRevocationWarned sync.Once
}

// New builds the app channel. The caller (the gateway wiring) is responsible
// for mounting it: this package never opens the session registry itself, so
// the agent's handle stays the only one.
func New(cfg config.AppConfig, msgBus *bus.MessageBus, reader agent.SessionReader, crons *cron.CronService, odooURL, odooToken string) *Channel {
	base := channels.NewBaseChannel("app", cfg, msgBus, nil)
	ch := &Channel{
		BaseChannel: base,
		cfg:         cfg,
		bus:         msgBus,
		reader:      reader,
		crons:       crons,
		odooURL:     odooURL,
		odooToken:   odooToken,
		dedupeTTL:   10 * time.Minute,
		limiter:     newRateLimiterFromConfig(cfg),
	}
	base.SetOwner(ch)
	return ch
}

// warnNoRevocation logs once that the token revocation list cannot be
// enforced because no session registry is wired (NRA-6107 security triage).
// The channel keeps serving: the token TTL is bounded (<= 900 s), so the
// degraded exposure is the same as the pre-revocation behaviour.
func (c *Channel) warnNoRevocation() {
	c.noRevocationWarned.Do(func() {
		logger.WarnCF("channels.app", "token revocation not enforceable: no session registry wired", nil)
	})
}

// WebhookPath mounts the channel on the shared mux.
func (c *Channel) WebhookPath() string { return "/app/" }

func (c *Channel) Start(ctx context.Context) error {
	c.SetRunning(true)
	return nil
}

func (c *Channel) Stop(ctx context.Context) error {
	c.SetRunning(false)
	return nil
}

// Send delivers an outbound message to the open stream of that chatID. With
// no stream open (a scheduled job with no client watching) the message is
// dropped here: the turn still lands in the session transcription, which is
// owned by the agent loop, not by this channel.
//
// The send is bracketed by beginSend/endSend so the turn boundary can wait
// for the worker to deliver every outbound of the turn before closing the
// stream (NRA-6107 round 3, CRITICAL 1): PublishOutbound only enqueues, and
// without this the boundary would close the stream before the delta lands.
func (c *Channel) Send(ctx context.Context, msg bus.OutboundMessage) error {
	if v, ok := c.streams.Load(msg.ChatID); ok {
		stream := v.(*turnStream)
		stream.beginSend()
		defer stream.endSend()
		stream.emitDelta(msg.Content)
	}
	return nil
}

// TurnCompleted closes the stream of the finished turn (channels.TurnBoundary).
//
// turnID matches the boundary to the stream of THIS turn (NRA-6107 round 3):
// a boundary whose turnID does not match the open stream belongs to an older
// turn and is ignored, so a stale boundary can never close a live stream
// (WARNING 1 / CA8). An empty turnID (a caller that does not carry identity)
// falls back to matching by chatID only.
//
// Before emitting the terminal event the boundary drains the turn's pending
// outbounds (bounded by drainTimeout), so the delta delivered by the manager's
// worker always precedes `done`/`error` (CRITICAL 1, §4.5/CA7).
func (c *Channel) TurnCompleted(chatID, turnID string, err error) {
	v, ok := c.streams.Load(chatID)
	if !ok {
		return
	}
	stream := v.(*turnStream)
	if turnID != "" && stream.turnID != turnID {
		// The boundary belongs to a different turn: leave this stream alone.
		return
	}
	// Wait (bounded) for the worker to deliver every outbound of this turn.
	stream.drain(drainTimeout)
	switch {
	case err != nil && !stream.sawDelta():
		// §5.5: `turn_failed` when the turn errored AND emitted no delta.
		// (WARNING 2 / 4: the spec is "error y sin delta", not "o sin delta".)
		stream.finishWithError("turn_failed", err.Error())
	case err != nil:
		// The turn errored but already delivered text: the client has the
		// answer, so close with `done` rather than a misleading error.
		stream.finish()
	case !stream.sawDelta():
		// The turn ended without emitting a single delta: the client would
		// otherwise see `done` with no answer. (WARNING 4.)
		stream.finishWithError("turn_failed", "turn produced no output")
	default:
		stream.finish()
	}
	// Free the slot only if it is still this turn's stream: a newer turn may
	// already have claimed it (the handler's defer is the other deleter, and a
	// double delete is a no-op, but deleting a stream that is not ours would
	// drop the new turn's slot).
	if cur, ok := c.streams.Load(chatID); ok {
		if s, _ := cur.(*turnStream); s == stream {
			c.streams.Delete(chatID)
		}
	}
}

// ServeHTTP routes the /app/ subtree.
func (c *Channel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Max 64 KiB per request (§5.1).
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	c.route(w, r)
}
