package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// turnStream is one open SSE stream of a session.
type turnStream struct {
	mu       sync.Mutex
	w        http.ResponseWriter
	flusher  http.Flusher
	closed   bool
	hasDelta bool
	turnID   string
	// done is closed when the terminal event (done or error) is written. The
	// handler selects on it so the stream goroutine exits as soon as the turn
	// boundary closes it, instead of living until timeout or client-close
	// (WARNING 3).
	done chan struct{}
	// pending counts the outbound sends of this turn that the channel worker
	// has picked up but not yet delivered (NRA-6107 round 3, CRITICAL 1).
	// PublishOutbound only ENQUEUES; the real Send runs later in the manager's
	// worker goroutine. The boundary waits for pending to reach zero (bounded)
	// before emitting the terminal event, so the delta always precedes it.
	pending int
	// drained is closed when pending reaches zero.
	drained chan struct{}
}

// newTurnStream builds a stream with a live done channel.
func newTurnStream(w http.ResponseWriter, flusher http.Flusher, turnID string) *turnStream {
	return &turnStream{w: w, flusher: flusher, turnID: turnID, done: make(chan struct{}), drained: make(chan struct{})}
}

// beginSend records that the worker is about to deliver one outbound of this
// turn. The boundary waits on drain() before closing the stream.
func (s *turnStream) beginSend() {
	s.mu.Lock()
	s.pending++
	s.mu.Unlock()
}

// endSend records that one outbound of this turn has been delivered. When the
// last one lands, drain() unblocks.
func (s *turnStream) endSend() {
	s.mu.Lock()
	s.pending--
	if s.pending <= 0 {
		s.pending = 0
		select {
		case <-s.drained:
		default:
			close(s.drained)
		}
	}
	s.mu.Unlock()
}

// drain waits up to d for the worker to deliver every outbound already picked
// up for this turn. It returns true when the stream is fully drained (or was
// never pending), false on timeout. The wait is bounded so a stuck worker
// cannot hang the boundary forever; on timeout the terminal event is still
// emitted (the delta may be lost, but the stream must close).
func (s *turnStream) drain(d time.Duration) bool {
	s.mu.Lock()
	if s.pending <= 0 {
		s.mu.Unlock()
		return true
	}
	drained := s.drained
	s.mu.Unlock()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-drained:
		return true
	case <-timer.C:
		return false
	}
}

// finished reports whether the terminal event has already been written. The
// boundary uses it so a second boundary for the same turn is a no-op.
func (s *turnStream) finished() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// emit writes one SSE event and flushes immediately.
func (s *turnStream) emit(event string, data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emitLocked(event, data)
}

// emitLocked writes one SSE event. The caller must hold s.mu.
func (s *turnStream) emitLocked(event string, data any) {
	if s.closed {
		return
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return
	}
	fmt.Fprintf(s.w, "event: %s\n", event)
	fmt.Fprintf(s.w, "data: %s\n\n", payload)
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

// emitDelta emits one delta event with the turn text.
func (s *turnStream) emitDelta(text string) {
	s.mu.Lock()
	s.hasDelta = true
	s.mu.Unlock()
	s.emit("delta", map[string]any{"text": text})
}

// closeDone signals the handler that the stream is terminal. Safe to call
// more than once.
func (s *turnStream) closeDone() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil {
		select {
		case <-s.done:
		default:
			close(s.done)
		}
	}
}

// finish closes the stream with `done`. The terminal event is written
// BEFORE the closed flag flips: emit() drops writes on a closed stream, so
// flipping first would swallow the very event that closes it.
func (s *turnStream) finish() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.emitLocked("done", map[string]any{"turn_id": s.turnID})
	s.closed = true
	s.mu.Unlock()
	s.closeDone()
}

// finishWithError closes the stream with an `error` event. Same ordering
// rule as finish().
func (s *turnStream) finishWithError(code, message string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.emitLocked("error", map[string]any{"code": code, "message": message})
	s.closed = true
	s.mu.Unlock()
	s.closeDone()
}

// sawDelta reports whether the turn emitted at least one delta event.
func (s *turnStream) sawDelta() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hasDelta
}

// runeLen counts the characters of s, not the bytes (WARNING 7): the limits
// in the spec are character counts, and a byte count would reject valid
// multi-byte text such as emoji or CJK.
func runeLen(s string) int { return len([]rune(s)) }

// handleMessage serves POST /app/sessions/{id}/message (§5.5).
func (c *Channel) handleMessage(w http.ResponseWriter, r *http.Request, claims *tokenClaims, rec *session.Record) {
	var body struct {
		Message         string `json:"message"`
		ClientMessageID string `json:"client_message_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if bodyTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, codeInvalidRequest, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "invalid JSON body")
		return
	}
	message := strings.TrimSpace(body.Message)
	if message == "" || runeLen(message) > 8000 {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "message must be 1..8000 characters")
		return
	}
	clientID := strings.TrimSpace(body.ClientMessageID)
	if clientID != "" && runeLen(clientID) > 64 {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "client_message_id must be at most 64 characters")
		return
	}

	// Deduplication by (session_id, client_message_id) for the window. The
	// entry is stored only AFTER a successful publish (WARNING 1): a rejected
	// or failed turn must not burn the client_message_id, or the client's
	// retry would be told "duplicate" for a message that never landed.
	dedupeKey := ""
	if clientID != "" {
		dedupeKey = rec.ID + "|" + clientID
		if v, ok := c.dedupe.Load(dedupeKey); ok {
			if t, ok := v.(time.Time); ok && time.Since(t) < c.dedupeTTL {
				writeError(w, http.StatusConflict, codeDuplicateMessage, "duplicate_message")
				return
			}
		}
	}

	// One turn in flight per session. LoadOrStore claims the slot
	// atomically (WARNING 2): a plain Load-then-Store lets two concurrent
	// requests both pass the busy check and publish two turns of one session.
	turnID := uuid.NewString()
	stream := newTurnStream(w, nil, turnID)
	if _, loaded := c.streams.LoadOrStore(rec.ID, stream); loaded {
		writeError(w, http.StatusConflict, codeTurnInProgress, "turn_in_progress")
		return
	}
	// Free the slot when the handler leaves. The handler owns the stream, so
	// on timeout or client disconnect it must free the slot itself; the turn
	// boundary (TurnCompleted) also deletes it when the turn ends normally.
	// A double delete is a no-op, so freeing unconditionally is safe.
	defer c.streams.Delete(rec.ID)

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, codeInternal, "streaming not supported")
		return
	}
	stream.flusher = flusher

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// `accepted` BEFORE publishing: proof the stream is live (§5.5, CA6).
	stream.emit("accepted", map[string]any{"session_id": rec.ID, "turn_id": turnID})

	// A session created but never turned has no SessionKey. Routing assigns
	// a per-user bucket (agent:<agent>:<canal>:direct:<peerID>) that every
	// session of the user would share, mixing transcripts (§4.3, CRITICAL 2).
	// The channel therefore publishes an explicit per-session key derived
	// from the record id; the loop honours any key with the agent: prefix and
	// Touch persists it, so the session is resumable from the next turn.
	sessionKey := rec.SessionKey
	if sessionKey == "" {
		sessionKey = c.sessionKeyFor(rec)
	}

	// Publish the turn on the bus.
	pubCtx, pubCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer pubCancel()
	err := c.bus.PublishInbound(pubCtx, bus.InboundMessage{
		Channel:    "app",
		SenderID:   rec.UserID,
		Sender:     bus.SenderInfo{Platform: "app", PlatformID: rec.UserID},
		ChatID:     rec.ID,
		Content:    message,
		SessionKey: sessionKey,
		Peer:       bus.Peer{Kind: "direct", ID: rec.UserID},
		Metadata: map[string]string{
			"document":    rec.Document,
			"app_turn_id": turnID,
		},
	})
	if err != nil {
		stream.finishWithError(codeTurnFailed, "could not publish the turn")
		return
	}

	// The turn is on the bus: only now is the client_message_id "used".
	if dedupeKey != "" {
		c.dedupe.Store(dedupeKey, time.Now())
		c.sweepDedupe()
	}

	// Progress heartbeat every 15s; timeout ends the stream with an error
	// event but does NOT cancel the turn (§5.5, CA9).
	timeout := time.Duration(c.cfg.TurnTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	deadline := time.NewTimer(timeout)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	defer deadline.Stop()

	start := time.Now()
	clientGone := r.Context().Done()
	for {
		select {
		case <-stream.done:
			// The turn boundary closed the stream (done or error): the
			// terminal event is already on the wire. Exit now instead of
			// living until timeout or client-close (WARNING 3).
			return
		case <-ticker.C:
			stream.emit("progress", map[string]any{"elapsed_ms": time.Since(start).Milliseconds()})
		case <-deadline.C:
			// Timeout ends the stream with an error but does NOT cancel the
			// turn (§5.5, CA9). The defer frees the slot; the boundary will
			// find no stream and is a no-op.
			stream.finishWithError(codeTurnTimeout, "turn timed out")
			return
		case <-clientGone:
			// Client disconnected: stop writing, do NOT cancel the turn
			// (§5.5). The defer frees the slot.
			return
		}
	}
}

// sessionKeyFor derives the per-session history key for a record that does
// not have one yet (§4.3): agent:<agent>:app:<id>. The agent: prefix is what
// the loop honours (loop.go processMessage), and the record id is stable per
// session, so the key never collides across sessions of the same user.
func (c *Channel) sessionKeyFor(rec *session.Record) string {
	agentID := ""
	if c.reader != nil {
		agentID = c.reader.DefaultAgentID()
	}
	if agentID == "" {
		agentID = "main"
	}
	return "agent:" + agentID + ":app:" + rec.ID
}

// sweepDedupe drops expired dedup entries (called on each store).
func (c *Channel) sweepDedupe() {
	now := time.Now()
	c.dedupe.Range(func(k, v any) bool {
		if t, ok := v.(time.Time); ok && now.Sub(t) >= c.dedupeTTL {
			c.dedupe.Delete(k)
		}
		return true
	})
}
