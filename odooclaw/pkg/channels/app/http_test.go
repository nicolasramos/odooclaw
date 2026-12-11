package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/agent"
	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/cron"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// testReader is a SessionReader backed by a real SQLite registry and a real
// SessionManager, so the HTTP layer is exercised against the same stores the
// engine uses.
type testReader struct {
	reg       *session.Registry
	workspace string
	sessions  *session.SessionManager
}

func (r *testReader) Registry() *session.Registry { return r.reg }
func (r *testReader) Workspace() string           { return r.workspace }
func (r *testReader) DefaultAgentID() string      { return "main" }
func (r *testReader) History(key string, limit int) []agent.HistoryMessage {
	msgs := r.sessions.GetHistory(key)
	out := make([]agent.HistoryMessage, 0, len(msgs))
	for _, m := range msgs {
		if m.Role != "user" && m.Role != "assistant" || m.Content == "" {
			continue
		}
		out = append(out, agent.HistoryMessage{Role: m.Role, Content: m.Content})
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

const testSecret = "test-secret-please-change-0123456789"

// newTestChannel builds a Channel with a real registry and cron service.
func newTestChannel(t *testing.T) (*Channel, *session.Registry, *cron.CronService, *session.SessionManager) {
	t.Helper()
	dir := t.TempDir()
	reg, err := session.OpenRegistry(filepath.Join(dir, "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })

	sessions := session.NewSessionManager(filepath.Join(dir, "sessions-json"))
	crons := cron.NewCronService(filepath.Join(dir, "cron", "jobs.json"), nil)

	reader := &testReader{reg: reg, workspace: "ws-test", sessions: sessions}
	msgBus := bus.NewMessageBus()
	ch := New(config.AppConfig{
		Enabled:            true,
		TokenSecret:        testSecret,
		PublicURL:          "https://gw.example.test",
		TurnTimeoutSeconds: 120,
		MaxJobsPerSession:  50,
	}, msgBus, reader, crons, "", "odoo-webhook-token")
	return ch, reg, crons, sessions
}

// tokenFor mints a valid token for the given user.
func tokenFor(t *testing.T, sub string) string {
	t.Helper()
	tok, err := SignToken(testSecret, tokenClaims{
		Version:  1,
		Subject:  sub,
		Issued:   time.Now().Unix(),
		Expiry:   time.Now().Add(10 * time.Minute).Unix(),
		ID:       "jti-test",
		Audience: "https://gw.example.test",
	}, time.Now())
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}
	return tok
}

func do(t *testing.T, ch *Channel, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	ch.ServeHTTP(w, req)
	return w
}

// --- CA3 / §5.1: authentication -----------------------------------------

func TestSessions_RequiresToken(t *testing.T) {
	ch, _, _, _ := newTestChannel(t)

	// No header.
	w := do(t, ch, http.MethodGet, "/app/sessions", "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: want 401, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "unauthorized") {
		t.Fatalf("no token body must say unauthorized: %s", w.Body.String())
	}

	// Token signed with another secret.
	otherTok, _ := SignToken("another-secret-please-change-012345678", tokenClaims{
		Version: 1, Subject: "7", Issued: time.Now().Unix(),
		Expiry: time.Now().Add(10 * time.Minute).Unix(), ID: "jti", Audience: "https://gw.example.test",
	}, time.Now())
	w = do(t, ch, http.MethodGet, "/app/sessions", "", otherTok)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: want 401, got %d", w.Code)
	}

	// Expired token.
	expiredTok, _ := SignToken(testSecret, tokenClaims{
		Version: 1, Subject: "7", Issued: time.Now().Add(-10 * time.Minute).Unix(),
		Expiry: time.Now().Add(-time.Minute).Unix(), ID: "jti", Audience: "https://gw.example.test",
	}, time.Now())
	w = do(t, ch, http.MethodGet, "/app/sessions", "", expiredTok)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expired: want 401, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "token_expired") {
		t.Fatalf("expired body must say token_expired: %s", w.Body.String())
	}
}

// --- CA1: isolation -------------------------------------------------------

func TestSessions_ListsOnlyOwnUser(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)

	// Two users, same workspace.
	if _, err := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7"); err != nil {
		t.Fatalf("ResolveOrCreate user 7: %v", err)
	}
	if _, err := reg.ResolveOrCreate("8", "ws-test", "app", "sale.order/8", "Pedido 8"); err != nil {
		t.Fatalf("ResolveOrCreate user 8: %v", err)
	}

	w := do(t, ch, http.MethodGet, "/app/sessions", "", tokenFor(t, "7"))
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Sessions []sessionJSON `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Sessions) != 1 {
		t.Fatalf("user 7 must see exactly 1 session, got %d", len(resp.Sessions))
	}
	if resp.Sessions[0].Document != "sale.order/7" {
		t.Fatalf("wrong session leaked: %+v", resp.Sessions[0])
	}
}

func TestSession_OtherUserIs404(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)

	rec, err := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}

	// User 8 asks for user 7's session: 404, never 403.
	w := do(t, ch, http.MethodGet, "/app/sessions/"+rec.ID, "", tokenFor(t, "8"))
	if w.Code != http.StatusNotFound {
		t.Fatalf("other user's session: want 404, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "session_not_found") {
		t.Fatalf("body must say session_not_found: %s", w.Body.String())
	}
}

// --- §5.4: transcript filters tool messages -----------------------------

func TestSession_TranscriptFiltersToolMessages(t *testing.T) {
	ch, reg, _, sessions := newTestChannel(t)

	rec, err := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	// The engine persists the session key on the record when the first turn
	// lands (Touch); the transcript reads from it.
	key := "agent:main:app:" + rec.ID
	if err := reg.Touch(rec.ID, session.TouchUpdate{SessionKey: key}); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	sessions.AddMessage(key, "user", "hola")
	sessions.AddMessage(key, "assistant", "qué tal")
	// A tool message must NOT appear.
	sessions.AddFullMessage(key, providers.Message{Role: "tool", Content: "tool output"})
	sessions.AddMessage(key, "user", "") // empty content must NOT appear

	w := do(t, ch, http.MethodGet, "/app/sessions/"+rec.ID, "", tokenFor(t, "7"))
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	var resp struct {
		Transcript []agent.HistoryMessage `json:"transcript"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Transcript) != 2 {
		t.Fatalf("transcript must have 2 entries (user+assistant), got %d: %+v", len(resp.Transcript), resp.Transcript)
	}
	for _, m := range resp.Transcript {
		if m.Role == "tool" || m.Content == "" {
			t.Fatalf("transcript leaked a tool/empty message: %+v", m)
		}
	}
}

// --- §5.3: create session ------------------------------------------------

func TestSession_CreateValidates(t *testing.T) {
	ch, _, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")

	// Neither document nor subject: 400.
	w := do(t, ch, http.MethodPost, "/app/sessions", `{}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty body: want 400, got %d", w.Code)
	}

	// Valid document.
	w = do(t, ch, http.MethodPost, "/app/sessions", `{"document":"sale.order/7"}`, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("valid document: want 200, got %d: %s", w.Code, w.Body.String())
	}

	// Repeated with the same values returns the same id.
	var first struct {
		Session sessionJSON `json:"session"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &first)
	w2 := do(t, ch, http.MethodPost, "/app/sessions", `{"document":"sale.order/7"}`, tok)
	var second struct {
		Session sessionJSON `json:"session"`
	}
	_ = json.Unmarshal(w2.Body.Bytes(), &second)
	if first.Session.ID != second.Session.ID {
		t.Fatalf("same document must resolve the same session: %q != %q", first.Session.ID, second.Session.ID)
	}

	// Invalid document shape: 400.
	w = do(t, ch, http.MethodPost, "/app/sessions", `{"document":"not a doc"}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad document: want 400, got %d", w.Code)
	}
}

// --- §5.7/5.8: jobs ------------------------------------------------------

func TestJobs_CreateValidatesSchedule(t *testing.T) {
	ch, reg, crons, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")

	// Invalid schedule kind: 400, nothing created.
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/jobs",
		`{"name":"x","message":"y","schedule":{"kind":"nope"}}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad kind: want 400, got %d", w.Code)
	}
	if len(crons.ListJobs(true)) != 0 {
		t.Fatalf("invalid schedule must not create a job")
	}

	// Valid every schedule: 201, deliver=false, bound to the session.
	w = do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/jobs",
		`{"name":"Recordatorio","message":"revísalo","schedule":{"kind":"every","every_ms":86400000}}`, tok)
	if w.Code != http.StatusCreated {
		t.Fatalf("valid job: want 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Job jobJSON `json:"job"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)

	jobs := crons.ListJobs(true)
	if len(jobs) != 1 {
		t.Fatalf("expected 1 job, got %d", len(jobs))
	}
	if jobs[0].Payload.Deliver {
		t.Fatal("app job must have deliver=false")
	}
	if jobs[0].Payload.SessionID != rec.ID {
		t.Fatalf("job not bound to session: %+v", jobs[0].Payload)
	}
	if jobs[0].Payload.SessionUser != "7" {
		t.Fatalf("job session user wrong: %+v", jobs[0].Payload)
	}
}

func TestJobs_ListsOnlySession(t *testing.T) {
	ch, reg, crons, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	recA, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")
	recB, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/8", "B")

	// One job on each session.
	mk := func(rec *session.Record) {
		job, _ := crons.AddJob("j", cron.CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)}, "m", false, "app", rec.ID)
		job.Payload.SessionID = rec.ID
		job.Payload.SessionUser = "7"
		crons.UpdateJob(job)
	}
	mk(recA)
	mk(recB)

	w := do(t, ch, http.MethodGet, "/app/sessions/"+recA.ID+"/jobs", "", tok)
	var resp struct {
		Jobs []jobJSON `json:"jobs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Jobs) != 1 {
		t.Fatalf("session A must list only its own job, got %d", len(resp.Jobs))
	}
}

func TestJobs_PatchEnabled(t *testing.T) {
	ch, reg, crons, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	job, _ := crons.AddJob("j", cron.CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)}, "m", false, "app", rec.ID)
	job.Payload.SessionID = rec.ID
	job.Payload.SessionUser = "7"
	crons.UpdateJob(job)

	// Pause.
	w := do(t, ch, http.MethodPatch, "/app/sessions/"+rec.ID+"/jobs/"+job.ID, `{"enabled":false}`, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("pause: want 200, got %d: %s", w.Code, w.Body.String())
	}
	// A paused job has no next run.
	updated := crons.ListJobs(true)
	for i := range updated {
		if updated[i].ID == job.ID && updated[i].State.NextRunAtMS != nil {
			t.Fatal("paused job must have next_run_at null")
		}
	}

	// Resume.
	w = do(t, ch, http.MethodPatch, "/app/sessions/"+rec.ID+"/jobs/"+job.ID, `{"enabled":true}`, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("resume: want 200, got %d", w.Code)
	}

	// A job of another session: 404.
	otherRec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/9", "C")
	w = do(t, ch, http.MethodPatch, "/app/sessions/"+otherRec.ID+"/jobs/"+job.ID, `{"enabled":false}`, tok)
	if w.Code != http.StatusNotFound {
		t.Fatalf("job of another session: want 404, got %d", w.Code)
	}
}

// --- §5.1: method not allowed and body limit ---------------------------

func TestRoutes_MethodNotAllowed(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	// POST on a GET-only route.
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID, `{}`, tok)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST on GET route: want 405, got %d", w.Code)
	}
	if w.Header().Get("Allow") == "" {
		t.Fatal("405 must carry Allow")
	}
}

// TestRoutes_AllowIsPerRoute pins WARNING 5: the 405 Allow header lists the
// methods the specific subroute accepts, not a blanket "GET, POST".
func TestRoutes_AllowIsPerRoute(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	cases := []struct {
		method, sub, want string
	}{
		{http.MethodGet, "message", "POST"},
		{http.MethodPost, "artifacts", "GET"},
		{http.MethodDelete, "jobs", "GET, POST"},
		{http.MethodPut, "jobs/xyz", "PATCH"},
	}
	for _, tc := range cases {
		path := "/app/sessions/" + rec.ID
		if tc.sub != "" {
			path += "/" + tc.sub
		}
		w := do(t, ch, tc.method, path, `{}`, tok)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: want 405, got %d", tc.method, tc.sub, w.Code)
		}
		if got := w.Header().Get("Allow"); got != tc.want {
			t.Fatalf("%s %s: Allow want %q, got %q", tc.method, tc.sub, tc.want, got)
		}
	}
}

// TestRoutes_UnknownSubrouteIs404 pins the NIT: an unknown subroute under a
// valid session is 404 invalid_request, not session_not_found (the session
// was found; the sub-path does not exist).
func TestRoutes_UnknownSubrouteIs404(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	w := do(t, ch, http.MethodGet, "/app/sessions/"+rec.ID+"/bogus", "", tok)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown subroute: want 404, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "invalid_request") {
		t.Fatalf("unknown subroute must be invalid_request, got: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "session_not_found") {
		t.Fatalf("unknown subroute must NOT say session_not_found: %s", w.Body.String())
	}
}

func TestBodyLimit413(t *testing.T) {
	ch, _, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")

	// Body over 64 KiB.
	big := strings.Repeat("a", maxBodyBytes+10)
	w := do(t, ch, http.MethodPost, "/app/sessions", `{"document":"`+big+`"}`, tok)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: want 413, got %d", w.Code)
	}
}

func int64Ptr(v int64) *int64 { return &v }

// --- §5.5: SSE lifecycle ---------------------------------------------------

// sseEvent is one parsed SSE event from the stream.
type sseEvent struct {
	Event string
	Data  string
}

// sseServer streams the channel's responses over a real connection: the
// httptest.ResponseRecorder buffers the whole body, so SSE tests need a real
// server and a streaming client.
type sseServer struct {
	srv   *httptest.Server
	ch    *Channel
	token string
}

func newSSEServer(t *testing.T, ch *Channel, token string) *sseServer {
	t.Helper()
	s := &sseServer{ch: ch, token: token}
	s.srv = httptest.NewServer(ch)
	t.Cleanup(s.srv.Close)
	return s
}

// postMessage starts a message turn and returns the response body reader
// plus a cancel func for the client context. The caller must close the body
// when done.
func (s *sseServer) postMessage(t *testing.T, sessionID, body string) (io.ReadCloser, context.CancelFunc) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+"/app/sessions/"+sessionID+"/message", strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	resp, err := s.srv.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatalf("POST message: %v", err)
	}
	return resp.Body, cancel
}

// readEvents reads SSE events until want events arrive or the deadline hits.
func readEvents(t *testing.T, body io.Reader, deadline time.Duration, want int) []sseEvent {
	t.Helper()
	events := make(chan sseEvent, 64)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(body)
		var ev sseEvent
		haveEvent, haveData := false, false
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.Event = strings.TrimPrefix(line, "event: ")
				haveEvent = true
			case strings.HasPrefix(line, "data: "):
				ev.Data = strings.TrimPrefix(line, "data: ")
				haveData = true
			case line == "" && (haveEvent || haveData):
				events <- ev
				ev = sseEvent{}
				haveEvent, haveData = false, false
			}
		}
		if haveEvent || haveData {
			events <- ev
		}
	}()

	out := make([]sseEvent, 0, want)
	timeout := time.After(deadline)
	for len(out) < want {
		select {
		case ev, ok := <-events:
			if !ok {
				return out
			}
			out = append(out, ev)
		case <-timeout:
			return out
		}
	}
	return out
}

func TestMessage_StreamsLifecycle(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, err := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	key := "agent:main:app:" + rec.ID
	_ = reg.Touch(rec.ID, session.TouchUpdate{SessionKey: key})

	// The bus must have a consumer for the published turn, otherwise the
	// publish blocks; we consume it and emulate the engine: one outbound
	// delta, then TurnCompleted.
	msgBus := ch.bus
	go func() {
		inbound, ok := msgBus.ConsumeInbound(context.Background())
		if !ok {
			return
		}
		// The turn landed in the right session with the right document.
		if inbound.ChatID != rec.ID {
			t.Errorf("turn published with ChatID %q, want %q", inbound.ChatID, rec.ID)
		}
		if inbound.SessionKey != key {
			t.Errorf("turn SessionKey %q, want %q", inbound.SessionKey, key)
		}
		if inbound.Metadata["document"] != "sale.order/7" {
			t.Errorf("turn document %q, want sale.order/7", inbound.Metadata["document"])
		}
		// Emulate the engine answering: the manager delivers the outbound to
		// the channel (Send) and then reports the turn boundary.
		_ = msgBus.PublishOutbound(context.Background(), bus.OutboundMessage{
			Channel: "app", ChatID: rec.ID, Content: "He creado el presupuesto S00042.",
		})
		// The manager's outbound consumer calls Send on the channel.
		if err := ch.Send(context.Background(), bus.OutboundMessage{
			Channel: "app", ChatID: rec.ID, Content: "He creado el presupuesto S00042.",
		}); err != nil {
			t.Errorf("Send: %v", err)
		}
		ch.TurnCompleted(rec.ID, "", nil)
	}()

	srv := newSSEServer(t, ch, tok)
	body, cancel := srv.postMessage(t, rec.ID, `{"message":"hola","client_message_id":"cm-1"}`)
	defer func() { _ = body.Close() }()
	defer cancel()

	events := readEvents(t, body, 3*time.Second, 3)

	var order []string
	for _, ev := range events {
		order = append(order, ev.Event)
	}
	want := []string{"accepted", "delta", "done"}
	if len(order) < len(want) || order[0] != "accepted" || order[1] != "delta" || order[2] != "done" {
		t.Fatalf("event order %v, want %v", order, want)
	}
	if !strings.Contains(events[0].Data, rec.ID) {
		t.Fatalf("accepted must carry the session id: %s", events[0].Data)
	}
	if !strings.Contains(events[1].Data, "S00042") {
		t.Fatalf("delta must carry the turn text: %s", events[1].Data)
	}
}

func TestMessage_TurnInFlight409(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")

	// Occupy the stream manually.
	ch.streams.Store(rec.ID, &turnStream{turnID: "t1"})
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/message", `{"message":"hola"}`, tok)
	if w.Code != http.StatusConflict {
		t.Fatalf("in-flight turn: want 409, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "turn_in_progress") {
		t.Fatalf("body must say turn_in_progress: %s", w.Body.String())
	}
}

func TestMessage_DuplicateClientID409(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")

	// A turn that publishes successfully stores the client_message_id
	// (WARNING 1: the dedupe entry is written only after a successful
	// publish). Consume the inbound so the publish does not block, then let
	// the handler reach its select.
	consumed := make(chan bus.InboundMessage, 1)
	go func() {
		inbound, ok := ch.bus.ConsumeInbound(context.Background())
		if ok {
			consumed <- inbound
		}
	}()
	srv := newSSEServer(t, ch, tok)
	body, cancel := srv.postMessage(t, rec.ID, `{"message":"hola","client_message_id":"cm-dup"}`)
	// Wait for `accepted`: the publish has happened and the dedupe is stored.
	readEvents(t, body, 2*time.Second, 1)
	<-consumed
	_ = body.Close()
	cancel()
	// Wait for the handler to free the slot (it exits on client disconnect).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, busy := ch.streams.Load(rec.ID); !busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The same client_message_id is now a duplicate, even though the slot is
	// free: the dedupe window remembers it.
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/message",
		`{"message":"hola","client_message_id":"cm-dup"}`, tok)
	if w.Code != http.StatusConflict {
		t.Fatalf("duplicate client id: want 409, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "duplicate_message") {
		t.Fatalf("body must say duplicate_message: %s", w.Body.String())
	}
}

// TestMessage_DedupeNotStoredOnRejectedTurn pins WARNING 1: a turn rejected
// before it is published (in flight, bad body) must NOT burn the
// client_message_id, so the client's retry can still land.
func TestMessage_DedupeNotStoredOnRejectedTurn(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")

	// Occupy the stream: the request is rejected as turn_in_progress.
	ch.streams.Store(rec.ID, &turnStream{turnID: "t1"})
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/message",
		`{"message":"hola","client_message_id":"cm-rej"}`, tok)
	if w.Code != http.StatusConflict {
		t.Fatalf("in-flight: want 409, got %d", w.Code)
	}
	ch.streams.Delete(rec.ID)

	// The client retries the SAME client_message_id. It must NOT be told
	// "duplicate": the rejected turn never published, so the id is free.
	consumed := make(chan bus.InboundMessage, 1)
	go func() {
		inbound, ok := ch.bus.ConsumeInbound(context.Background())
		if ok {
			consumed <- inbound
		}
	}()
	srv := newSSEServer(t, ch, tok)
	body, cancel := srv.postMessage(t, rec.ID, `{"message":"hola","client_message_id":"cm-rej"}`)
	defer func() { _ = body.Close(); cancel() }()
	events := readEvents(t, body, 2*time.Second, 1)
	if events[0].Event != "accepted" {
		t.Fatalf("retry must be accepted, got %+v", events[0])
	}
	<-consumed
}

func TestMessage_TimeoutEmitsError(t *testing.T) {
	dir := t.TempDir()
	reg, _ := session.OpenRegistry(filepath.Join(dir, "sessions.sqlite"))
	t.Cleanup(func() { reg.Close() })
	sessions := session.NewSessionManager(filepath.Join(dir, "sessions-json"))
	crons := cron.NewCronService(filepath.Join(dir, "cron", "jobs.json"), nil)
	reader := &testReader{reg: reg, workspace: "ws-test", sessions: sessions}
	msgBus := bus.NewMessageBus()
	ch := New(config.AppConfig{
		Enabled: true, TokenSecret: testSecret, PublicURL: "https://gw.example.test",
		TurnTimeoutSeconds: 1, // 1s timeout
		MaxJobsPerSession:  50,
	}, msgBus, reader, crons, "", "odoo-webhook-token")

	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")

	// Consume the inbound so the publish does not block.
	go func() {
		_, _ = msgBus.ConsumeInbound(context.Background())
	}()

	srv := newSSEServer(t, ch, tokenFor(t, "7"))
	body, cancel := srv.postMessage(t, rec.ID, `{"message":"hola","client_message_id":"cm-1"}`)
	defer func() { _ = body.Close() }()
	defer cancel()

	events := readEvents(t, body, 5*time.Second, 2)

	var last sseEvent
	for _, ev := range events {
		last = ev
	}
	if last.Event != "error" || !strings.Contains(last.Data, "turn_timeout") {
		t.Fatalf("want error turn_timeout, got %+v (events: %+v)", last, events)
	}
	// The turn is NOT cancelled: the stream entry is freed. Deadline: the
	// handler emits the error event and flushes it BEFORE the deferred
	// streams.Delete runs, so by the time the client sees `error` the slot may
	// still be a hair from being freed. Poll with a deadline instead of
	// asserting immediately (WARNING 3: the old immediate assertion flaked
	// ~1/160 runs).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, busy := ch.streams.Load(rec.ID); !busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, busy := ch.streams.Load(rec.ID); busy {
		t.Fatal("stream must be freed after timeout")
	}
}

func TestMessage_ClientDisconnectKeepsTurn(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")

	// Consume the inbound and verify the turn is still published after the
	// client disconnects: the disconnect must not cancel the turn.
	consumed := make(chan bus.InboundMessage, 1)
	go func() {
		inbound, ok := ch.bus.ConsumeInbound(context.Background())
		if ok {
			consumed <- inbound
		}
	}()

	srv := newSSEServer(t, ch, tok)
	body, cancel := srv.postMessage(t, rec.ID, `{"message":"hola","client_message_id":"cm-1"}`)
	// Wait for `accepted` so the publish has happened.
	readEvents(t, body, 2*time.Second, 1)
	_ = body.Close()
	cancel() // client disconnects

	select {
	case inbound := <-consumed:
		if inbound.ChatID != rec.ID {
			t.Fatalf("turn went to wrong chat: %q", inbound.ChatID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("turn must survive a client disconnect")
	}
	// The stream is freed. Deadline: the handler frees it on r.Context().Done(),
	// which the http server signals when the client goes away.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, busy := ch.streams.Load(rec.ID); !busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, busy := ch.streams.Load(rec.ID); busy {
		t.Fatal("stream must be freed after disconnect")
	}
}

// --- §5.6: artifacts degradation -----------------------------------------

func TestArtifacts_DegradedModes(t *testing.T) {
	tok := tokenFor(t, "7")

	// 1. ODOO_URL empty: 503 artifact_source_unconfigured.
	reg3, _ := session.OpenRegistry(filepath.Join(t.TempDir(), "r3.sqlite"))
	t.Cleanup(func() { reg3.Close() })
	rec3, _ := reg3.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "P")
	ch3 := New(config.AppConfig{
		Enabled: true, TokenSecret: testSecret, PublicURL: "https://gw.example.test",
		TurnTimeoutSeconds: 120, MaxJobsPerSession: 50,
	}, bus.NewMessageBus(), &testReader{reg: reg3, workspace: "ws-test", sessions: session.NewSessionManager("")}, cron.NewCronService(filepath.Join(t.TempDir(), "j.json"), nil), "", "odoo-webhook-token")
	w := do(t, ch3, http.MethodGet, "/app/sessions/"+rec3.ID+"/artifacts", "", tok)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no ODOO_URL: want 503, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "artifact_source_unconfigured") {
		t.Fatalf("body must say artifact_source_unconfigured: %s", w.Body.String())
	}

	// 2. Odoo not responding: 502 artifact_source_unavailable.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate a dead connection.
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("hijack unsupported")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()
	ch4 := New(config.AppConfig{
		Enabled: true, TokenSecret: testSecret, PublicURL: "https://gw.example.test",
		TurnTimeoutSeconds: 120, MaxJobsPerSession: 50,
	}, bus.NewMessageBus(), &testReader{reg: reg3, workspace: "ws-test", sessions: session.NewSessionManager("")}, cron.NewCronService(filepath.Join(t.TempDir(), "j.json"), nil), srv.URL, "odoo-webhook-token")
	w = do(t, ch4, http.MethodGet, "/app/sessions/"+rec3.ID+"/artifacts", "", tok)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("dead odoo: want 502, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "artifact_source_unavailable") {
		t.Fatalf("body must say artifact_source_unavailable: %s", w.Body.String())
	}

	// 3. Odoo 404 (module without the route): 501 artifacts_not_supported.
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv404.Close()
	ch5 := New(config.AppConfig{
		Enabled: true, TokenSecret: testSecret, PublicURL: "https://gw.example.test",
		TurnTimeoutSeconds: 120, MaxJobsPerSession: 50,
	}, bus.NewMessageBus(), &testReader{reg: reg3, workspace: "ws-test", sessions: session.NewSessionManager("")}, cron.NewCronService(filepath.Join(t.TempDir(), "j.json"), nil), srv404.URL, "odoo-webhook-token")
	w = do(t, ch5, http.MethodGet, "/app/sessions/"+rec3.ID+"/artifacts", "", tok)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("odoo 404: want 501, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "artifacts_not_supported") {
		t.Fatalf("body must say artifacts_not_supported: %s", w.Body.String())
	}

	// 4. Odoo other error: 502 artifact_source_unavailable.
	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv500.Close()
	ch6 := New(config.AppConfig{
		Enabled: true, TokenSecret: testSecret, PublicURL: "https://gw.example.test",
		TurnTimeoutSeconds: 120, MaxJobsPerSession: 50,
	}, bus.NewMessageBus(), &testReader{reg: reg3, workspace: "ws-test", sessions: session.NewSessionManager("")}, cron.NewCronService(filepath.Join(t.TempDir(), "j.json"), nil), srv500.URL, "odoo-webhook-token")
	w = do(t, ch6, http.MethodGet, "/app/sessions/"+rec3.ID+"/artifacts", "", tok)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("odoo 500: want 502, got %d", w.Code)
	}

	// 5. Happy path: the token is the Odoo webhook token, never the app
	// secret, and the shape is validated.
	var gotToken string
	var gotPath string
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-OdooClaw-Token")
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{"artifacts": []map[string]any{
			{"id": 12, "name": "Presupuesto S00042", "artifact_type": "document", "content": "<p>x</p>", "tags": "a", "created": "2026-12-08T10:00:00"},
		}})
	}))
	defer srvOK.Close()
	ch7 := New(config.AppConfig{
		Enabled: true, TokenSecret: testSecret, PublicURL: "https://gw.example.test",
		TurnTimeoutSeconds: 120, MaxJobsPerSession: 50,
	}, bus.NewMessageBus(), &testReader{reg: reg3, workspace: "ws-test", sessions: session.NewSessionManager("")}, cron.NewCronService(filepath.Join(t.TempDir(), "j.json"), nil), srvOK.URL, "odoo-webhook-token")
	w = do(t, ch7, http.MethodGet, "/app/sessions/"+rec3.ID+"/artifacts", "", tok)
	if w.Code != http.StatusOK {
		t.Fatalf("happy path: want 200, got %d: %s", w.Code, w.Body.String())
	}
	if gotToken != "odoo-webhook-token" {
		t.Fatalf("Odoo must be authenticated with the webhook token, got %q", gotToken)
	}
	if !strings.Contains(gotPath, "/odooclaw/session/"+rec3.ID+"/artifacts") {
		t.Fatalf("wrong Odoo path: %q", gotPath)
	}
	var resp struct {
		Artifacts []artifactJSON `json:"artifacts"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Artifacts) != 1 || resp.Artifacts[0].ID != 12 || resp.Artifacts[0].Name != "Presupuesto S00042" {
		t.Fatalf("artifact shape wrong: %+v", resp.Artifacts)
	}
}

// TestArtifacts_MalformedPayloadIs502 pins WARNING 6: a source response
// without a usable `artifacts` array (`{}`, `{"artifacts":null}`, a non-array)
// is a malformed source, answered 502 — never a 200 with an empty list.
func TestArtifacts_MalformedPayloadIs502(t *testing.T) {
	tok := tokenFor(t, "7")
	reg, _ := session.OpenRegistry(filepath.Join(t.TempDir(), "r.sqlite"))
	t.Cleanup(func() { reg.Close() })
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "P")

	for _, tc := range []struct{ name, payload string }{
		{"empty object", `{}`},
		{"null artifacts", `{"artifacts":null}`},
		{"non-array artifacts", `{"artifacts":"none"}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(tc.payload))
		}))
		ch := New(config.AppConfig{
			Enabled: true, TokenSecret: testSecret, PublicURL: "https://gw.example.test",
			TurnTimeoutSeconds: 120, MaxJobsPerSession: 50,
		}, bus.NewMessageBus(), &testReader{reg: reg, workspace: "ws-test", sessions: session.NewSessionManager("")}, cron.NewCronService(filepath.Join(t.TempDir(), "j.json"), nil), srv.URL, "odoo-webhook-token")
		w := do(t, ch, http.MethodGet, "/app/sessions/"+rec.ID+"/artifacts", "", tok)
		srv.Close()
		if w.Code != http.StatusBadGateway {
			t.Fatalf("%s: want 502, got %d: %s", tc.name, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "artifact_source_unavailable") {
			t.Fatalf("%s: body must say artifact_source_unavailable: %s", tc.name, w.Body.String())
		}
	}

	// An empty ARRAY is a valid "no artifacts" and must stay 200.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"artifacts":[]}`))
	}))
	defer srv.Close()
	ch := New(config.AppConfig{
		Enabled: true, TokenSecret: testSecret, PublicURL: "https://gw.example.test",
		TurnTimeoutSeconds: 120, MaxJobsPerSession: 50,
	}, bus.NewMessageBus(), &testReader{reg: reg, workspace: "ws-test", sessions: session.NewSessionManager("")}, cron.NewCronService(filepath.Join(t.TempDir(), "j.json"), nil), srv.URL, "odoo-webhook-token")
	w := do(t, ch, http.MethodGet, "/app/sessions/"+rec.ID+"/artifacts", "", tok)
	if w.Code != http.StatusOK {
		t.Fatalf("empty array: want 200, got %d: %s", w.Code, w.Body.String())
	}
}

// TestJobs_ExprRoundTrip pins the NIT: a job created with kind=expr reads
// back kind=expr, not the engine's internal "cron".
func TestJobs_ExprRoundTrip(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/jobs",
		`{"name":"x","message":"y","schedule":{"kind":"expr","expr":"0 9 * * 1-5"}}`, tok)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: want 201, got %d: %s", w.Code, w.Body.String())
	}
	var created struct {
		Job jobJSON `json:"job"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.Job.Schedule.Kind != "expr" {
		t.Fatalf("created job kind: want expr, got %q", created.Job.Schedule.Kind)
	}

	// Listing must also read back expr.
	w = do(t, ch, http.MethodGet, "/app/sessions/"+rec.ID+"/jobs", "", tok)
	var listed struct {
		Jobs []jobJSON `json:"jobs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &listed)
	if len(listed.Jobs) != 1 || listed.Jobs[0].Schedule.Kind != "expr" {
		t.Fatalf("listed job kind: want expr, got %+v", listed.Jobs)
	}
}

// --- §5.8: job limit ------------------------------------------------------

func TestJobs_Limit409(t *testing.T) {
	ch, reg, crons, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	// MaxJobsPerSession is 50 in the test config; fill it.
	for i := 0; i < 50; i++ {
		job, err := crons.AddJob("j", cron.CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)}, "m", false, "app", rec.ID)
		if err != nil {
			t.Fatalf("AddJob: %v", err)
		}
		job.Payload.SessionID = rec.ID
		job.Payload.SessionUser = "7"
		_ = crons.UpdateJob(job)
	}
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/jobs",
		`{"name":"x","message":"y","schedule":{"kind":"every","every_ms":86400000}}`, tok)
	if w.Code != http.StatusConflict {
		t.Fatalf("limit reached: want 409, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "job_limit") {
		t.Fatalf("body must say job_limit: %s", w.Body.String())
	}
}

// --- §5.8: expr validation and tz ----------------------------------------

func TestJobs_ExprAndTZ(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	// Invalid tz: 400.
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/jobs",
		`{"name":"x","message":"y","schedule":{"kind":"every","every_ms":86400000,"tz":"Mars/Olympus"}}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad tz: want 400, got %d: %s", w.Code, w.Body.String())
	}

	// Valid expr: 201.
	w = do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/jobs",
		`{"name":"x","message":"y","schedule":{"kind":"expr","expr":"0 9 * * 1-5"}}`, tok)
	if w.Code != http.StatusCreated {
		t.Fatalf("valid expr: want 201, got %d: %s", w.Code, w.Body.String())
	}

	// Unparseable expr: 400.
	w = do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/jobs",
		`{"name":"x","message":"y","schedule":{"kind":"expr","expr":"not a cron"}}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad expr: want 400, got %d", w.Code)
	}
}

// --- §5.8: at consumed -> 409 --------------------------------------------

func TestJobs_PatchAtConsumed409(t *testing.T) {
	ch, reg, crons, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	future := time.Now().Add(time.Hour).UnixMilli()
	job, _ := crons.AddJob("j", cron.CronSchedule{Kind: "at", AtMS: &future}, "m", false, "app", rec.ID)
	job.Payload.SessionID = rec.ID
	job.Payload.SessionUser = "7"
	// Mark the one-shot as consumed.
	job.State.LastRunAtMS = int64Ptr(time.Now().UnixMilli())
	job.Enabled = false
	_ = crons.UpdateJob(job)

	w := do(t, ch, http.MethodPatch, "/app/sessions/"+rec.ID+"/jobs/"+job.ID, `{"enabled":true}`, tok)
	if w.Code != http.StatusConflict {
		t.Fatalf("consumed at: want 409, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid_request") {
		t.Fatalf("body must say invalid_request: %s", w.Body.String())
	}
}

// --- §5.2/5.3: session limits -------------------------------------------

func TestSessions_LimitValidation(t *testing.T) {
	ch, _, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	w := do(t, ch, http.MethodGet, "/app/sessions?limit=0", "", tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("limit=0: want 400, got %d", w.Code)
	}
	w = do(t, ch, http.MethodGet, "/app/sessions?limit=201", "", tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("limit=201: want 400, got %d", w.Code)
	}
	w = do(t, ch, http.MethodGet, "/app/sessions?limit=200", "", tok)
	if w.Code != http.StatusOK {
		t.Fatalf("limit=200: want 200, got %d", w.Code)
	}
}

func TestSession_TranscriptLimit(t *testing.T) {
	ch, reg, _, sessions := newTestChannel(t)
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "P")
	key := "agent:main:app:" + rec.ID
	_ = reg.Touch(rec.ID, session.TouchUpdate{SessionKey: key})
	for i := 0; i < 5; i++ {
		sessions.AddMessage(key, "user", fmt.Sprintf("m%d", i))
	}

	w := do(t, ch, http.MethodGet, "/app/sessions/"+rec.ID+"?limit=2", "", tokenFor(t, "7"))
	var resp struct {
		Transcript []agent.HistoryMessage `json:"transcript"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Transcript) != 2 {
		t.Fatalf("limit=2: want 2 entries, got %d", len(resp.Transcript))
	}
	if resp.Transcript[0].Content != "m3" || resp.Transcript[1].Content != "m4" {
		t.Fatalf("limit must keep the LAST N: %+v", resp.Transcript)
	}
}

// --- §5.5: message validation -------------------------------------------

func TestMessage_Validation(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")

	// Empty message: 400.
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/message", `{"message":""}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty message: want 400, got %d", w.Code)
	}
	// Oversized client_message_id: 400.
	w = do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/message",
		`{"message":"hola","client_message_id":"`+strings.Repeat("a", 65)+`"}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("long client id: want 400, got %d", w.Code)
	}
	// Malformed JSON: 400.
	w = do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/message", `{`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad json: want 400, got %d", w.Code)
	}
}

// --- §5.1: no-store on every response -----------------------------------

func TestResponses_NoStore(t *testing.T) {
	ch, _, _, _ := newTestChannel(t)
	w := do(t, ch, http.MethodGet, "/app/sessions", "", tokenFor(t, "7"))
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list must be no-store, got %q", w.Header().Get("Cache-Control"))
	}
	w = do(t, ch, http.MethodGet, "/app/sessions", "", "")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("401 must be no-store, got %q", w.Header().Get("Cache-Control"))
	}
	if w.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("401 must carry WWW-Authenticate: Bearer, got %q", w.Header().Get("WWW-Authenticate"))
	}
}

// --- §5.1: no CORS headers ----------------------------------------------

func TestResponses_NoCORS(t *testing.T) {
	ch, _, _, _ := newTestChannel(t)
	req := httptest.NewRequest(http.MethodGet, "/app/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+tokenFor(t, "7"))
	req.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	ch.ServeHTTP(w, req)
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("must not emit CORS headers")
	}
}
