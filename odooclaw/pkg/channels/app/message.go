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
	sawDelta bool
	turnID   string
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
	s.sawDelta = true
	s.mu.Unlock()
	s.emit("delta", map[string]any{"text": text})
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
}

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
	if message == "" || len(message) > 8000 {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "message must be 1..8000 characters")
		return
	}
	clientID := strings.TrimSpace(body.ClientMessageID)
	if clientID != "" && len(clientID) > 64 {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "client_message_id must be at most 64 characters")
		return
	}

	// Deduplication by (session_id, client_message_id) for the window.
	if clientID != "" {
		key := rec.ID + "|" + clientID
		if v, ok := c.dedupe.Load(key); ok {
			if t, ok := v.(time.Time); ok && time.Since(t) < c.dedupeTTL {
				writeError(w, http.StatusConflict, codeDuplicateMessage, "duplicate_message")
				return
			}
		}
		c.dedupe.Store(key, time.Now())
		c.sweepDedupe()
	}

	// One turn in flight per session.
	if _, busy := c.streams.Load(rec.ID); busy {
		writeError(w, http.StatusConflict, codeTurnInProgress, "turn_in_progress")
		return
	}

	turnID := uuid.NewString()
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, codeInternal, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	stream := &turnStream{w: w, flusher: flusher, turnID: turnID}
	c.streams.Store(rec.ID, stream)

	// `accepted` BEFORE publishing: proof the stream is live (§5.5, CA6).
	stream.emit("accepted", map[string]any{"session_id": rec.ID, "turn_id": turnID})

	// A session created but never turned: publish without SessionKey and
	// let routing assign agent:<agent>:app:<id>; Touch persists it (§4.3).
	sessionKey := rec.SessionKey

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
		c.streams.Delete(rec.ID)
		return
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
		case <-ticker.C:
			stream.emit("progress", map[string]any{"elapsed_ms": time.Since(start).Milliseconds()})
		case <-deadline.C:
			stream.finishWithError(codeTurnTimeout, "turn timed out")
			c.streams.Delete(rec.ID)
			return
		case <-clientGone:
			// Client disconnected: stop writing, free the stream, do NOT
			// cancel the turn (§5.5).
			c.streams.Delete(rec.ID)
			return
		}
	}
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
