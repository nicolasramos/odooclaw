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
)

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
	}
	base.SetOwner(ch)
	return ch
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
func (c *Channel) Send(ctx context.Context, msg bus.OutboundMessage) error {
	if v, ok := c.streams.Load(msg.ChatID); ok {
		stream := v.(*turnStream)
		stream.emitDelta(msg.Content)
	}
	return nil
}

// TurnCompleted closes the stream of the finished turn (channels.TurnBoundary).
func (c *Channel) TurnCompleted(chatID string, err error) {
	if v, ok := c.streams.Load(chatID); ok {
		stream := v.(*turnStream)
		switch {
		case err != nil:
			stream.finishWithError("turn_failed", err.Error())
		case !stream.sawDelta():
			// §5.5: a turn that ends without emitting a single delta is a
			// failed turn — the client would otherwise see `done` with no
			// answer. (WARNING 4.)
			stream.finishWithError("turn_failed", "turn produced no output")
		default:
			stream.finish()
		}
		c.streams.Delete(chatID)
	}
}

// ServeHTTP routes the /app/ subtree.
func (c *Channel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Max 64 KiB per request (§5.1).
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	c.route(w, r)
}
