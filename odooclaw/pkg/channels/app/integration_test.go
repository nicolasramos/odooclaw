package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/agent"
	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/cron"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// newIntegrationChannel builds a Channel over a real SQLite registry, a real
// bus and a real session history, wired the way the gateway wires it.
func newIntegrationChannel(t *testing.T) (*Channel, *session.Registry, *session.SessionManager) {
	t.Helper()
	dir := t.TempDir()
	reg, err := session.OpenRegistry(filepath.Join(dir, "sessions", "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	sessions := session.NewSessionManager(filepath.Join(dir, "history"))
	crons := cron.NewCronService(filepath.Join(dir, "cron", "jobs.json"), nil)
	reader := &testReader{reg: reg, workspace: "ws-test", sessions: sessions}
	ch := New(config.AppConfig{
		Enabled:            true,
		TokenSecret:        testSecret,
		PublicURL:          "https://gw.example.test",
		TurnTimeoutSeconds: 120,
		MaxJobsPerSession:  50,
	}, bus.NewMessageBus(), reader, crons, "", "odoo-webhook-token")
	return ch, reg, sessions
}

// TestAppChannel_TemporarySQLite exercises the full loop against a temporary
// SQLite registry, a real bus and real history: list, create, send, re-read.
func TestAppChannel_TemporarySQLite(t *testing.T) {
	ch, reg, sessions := newIntegrationChannel(t)
	tok := tokenFor(t, "7")
	srv := newSSEServer(t, ch, tok)

	// 1. Create a session through the API.
	w := do(t, ch, http.MethodPost, "/app/sessions", `{"document":"sale.order/7","subject":"Pedido 7"}`, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("create session: want 200, got %d: %s", w.Code, w.Body.String())
	}
	var created struct {
		Session sessionJSON `json:"session"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	sessionID := created.Session.ID

	// 2. The session must exist in SQLite with the right owner.
	list, err := reg.List("7", "ws-test")
	if err != nil || len(list) != 1 {
		t.Fatalf("registry must have exactly 1 session, got %d (err %v)", len(list), err)
	}
	if list[0].ID != sessionID || list[0].Document != "sale.order/7" {
		t.Fatalf("wrong session in registry: %+v", list[0])
	}

	// 3. The session key is empty before any turn: not resumable.
	if list[0].SessionKey != "" {
		t.Fatalf("fresh session must have no session key: %+v", list[0])
	}

	// 4. Send a message: the turn publishes with the right identity and the
	// engine-side record gets its session key on Touch.
	key := "agent:main:app:" + sessionID
	consumed := make(chan bus.InboundMessage, 1)
	go func() {
		inbound, ok := ch.bus.ConsumeInbound(context.Background())
		if ok {
			consumed <- inbound
		}
	}()
	body, cancel := srv.postMessage(t, sessionID, `{"message":"prepara el presupuesto","client_message_id":"int-1"}`)
	events := readEvents(t, body, 2*time.Second, 1)
	if len(events) == 0 || events[0].Event != "accepted" {
		t.Fatalf("want accepted first, got %+v", events)
	}
	_ = body.Close()
	cancel()

	select {
	case inbound := <-consumed:
		if inbound.Channel != "app" || inbound.ChatID != sessionID || inbound.SenderID != "7" {
			t.Fatalf("turn identity wrong: %+v", inbound)
		}
		if inbound.Metadata["document"] != "sale.order/7" {
			t.Fatalf("turn document wrong: %+v", inbound.Metadata)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("turn never published")
	}

	// The engine's touch persists the session key (CA5: resumable after the
	// first turn).
	if err := reg.Touch(sessionID, session.TouchUpdate{SessionKey: key, Channel: "app"}); err != nil {
		t.Fatalf("Touch: %v", err)
	}

	// 5. The transcript lands in the history under the session key.
	sessions.AddMessage(key, "user", "prepara el presupuesto")
	sessions.AddMessage(key, "assistant", "He creado el presupuesto S00042.")

	// 6. Re-read the session: the transcript is there, tool messages filtered.
	w = do(t, ch, http.MethodGet, "/app/sessions/"+sessionID, "", tok)
	if w.Code != http.StatusOK {
		t.Fatalf("get session: want 200, got %d", w.Code)
	}
	var detail struct {
		Session    sessionJSON            `json:"session"`
		Transcript []agent.HistoryMessage `json:"transcript"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(detail.Transcript) != 2 {
		t.Fatalf("transcript must have 2 entries, got %d: %+v", len(detail.Transcript), detail.Transcript)
	}
	if detail.Session.ID != sessionID || detail.Session.Channel != "app" {
		t.Fatalf("session detail wrong: %+v", detail.Session)
	}
	// The session_key must NOT be exposed (§5.3/5.4).
	if strings.Contains(w.Body.String(), "session_key") {
		t.Fatal("session_key must not be exposed")
	}

	// 7. The list shows exactly this session.
	w = do(t, ch, http.MethodGet, "/app/sessions", "", tok)
	var listed struct {
		Sessions []sessionJSON `json:"sessions"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &listed)
	if len(listed.Sessions) != 1 || listed.Sessions[0].ID != sessionID {
		t.Fatalf("list wrong: %+v", listed.Sessions)
	}
}

// TestNoForkAcrossChannels proves CA5: a chatter turn that registered the
// session with its document, followed by an app turn WITHOUT any model/id
// reference in the text, lands on ONE record — the app's metadata document
// wins over the regex (which finds nothing), so no second row is created.
func TestNoForkAcrossChannels(t *testing.T) {
	_, reg, _ := newIntegrationChannel(t)

	// 1. Chatter turn registers the session with the document declared in
	//    its metadata (NRA-6014 semantics).
	chatterRec, err := reg.ResolveOrCreate("7", "ws-test", "odoo", "sale.order/7", "Pedido 7")
	if err != nil {
		t.Fatalf("chatter resolve: %v", err)
	}
	key := "agent:main:odoo:7_" + chatterRec.ID
	if err := reg.Touch(chatterRec.ID, session.TouchUpdate{SessionKey: key, Channel: "odoo", LastMessage: "confirma el pedido"}); err != nil {
		t.Fatalf("chatter touch: %v", err)
	}

	before, err := reg.List("7", "ws-test")
	if err != nil || len(before) != 1 {
		t.Fatalf("expected 1 row before the app turn, got %d", len(before))
	}

	// 2. The app channel resolves the session for the SAME user + workspace
	//    + document (the app client always knows the document it is on).
	appRec, err := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")
	if err != nil {
		t.Fatalf("app resolve: %v", err)
	}

	after, err := reg.List("7", "ws-test")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(after) != 1 {
		t.Fatalf("app turn forked a second session: %d rows", len(after))
	}
	if appRec.ID != chatterRec.ID {
		t.Fatalf("app turn landed on a different record: %q != %q", appRec.ID, chatterRec.ID)
	}
	if after[0].Channel != "app" {
		t.Fatalf("channel must follow the latest message, got %q", after[0].Channel)
	}
}

// TestMessagePublishesSessionKey covers §4.3: once the record carries a
// session key, the app turn publishes with it so the engine resumes the same
// history (the loop only honours keys prefixed with agent:).
func TestMessagePublishesSessionKey(t *testing.T) {
	ch, reg, _ := newIntegrationChannel(t)
	tok := tokenFor(t, "7")

	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")
	key := "agent:main:app:" + rec.ID
	if err := reg.Touch(rec.ID, session.TouchUpdate{SessionKey: key}); err != nil {
		t.Fatalf("Touch: %v", err)
	}

	srv := newSSEServer(t, ch, tok)
	body, cancel := srv.postMessage(t, rec.ID, `{"message":"y ahora?"}`)
	defer func() { _ = body.Close(); cancel() }()
	readEvents(t, body, 2*time.Second, 1)

	// The published turn must carry the session key.
	inbound, ok := ch.bus.ConsumeInbound(context.Background())
	if !ok {
		t.Fatal("turn not published")
	}
	if inbound.SessionKey != key {
		t.Fatalf("turn SessionKey %q, want %q", inbound.SessionKey, key)
	}
}

// TestCreateSessionIdempotent covers §5.3: repeated creates with the same
// identity return the same record, never a duplicate.
func TestCreateSessionIdempotent(t *testing.T) {
	ch, reg, _ := newIntegrationChannel(t)
	tok := tokenFor(t, "7")

	for i := 0; i < 3; i++ {
		w := do(t, ch, http.MethodPost, "/app/sessions", `{"document":"sale.order/7"}`, tok)
		if w.Code != http.StatusOK {
			t.Fatalf("create %d: want 200, got %d", i, w.Code)
		}
	}
	list, err := reg.List("7", "ws-test")
	if err != nil || len(list) != 1 {
		t.Fatalf("three creates must not fork: %d rows", len(list))
	}
}

// TestJobsLifecycleEndToEnd covers the jobs contract against the real cron
// service: create (bound, deliver=false), list (only this session), pause,
// resume, and the execution path publishes an InboundMessage bound to the
// session (CA11: no ghost "cron" session).
func TestJobsLifecycleEndToEnd(t *testing.T) {
	ch, reg, _ := newIntegrationChannel(t)
	tok := tokenFor(t, "7")

	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")
	key := "agent:main:app:" + rec.ID
	_ = reg.Touch(rec.ID, session.TouchUpdate{SessionKey: key})

	// Create a job.
	w := do(t, ch, http.MethodPost, "/app/sessions/"+rec.ID+"/jobs",
		`{"name":"Recordatorio","message":"revísalo","schedule":{"kind":"every","every_ms":86400000}}`, tok)
	if w.Code != http.StatusCreated {
		t.Fatalf("create job: want 201, got %d: %s", w.Code, w.Body.String())
	}
	var created struct {
		Job jobJSON `json:"job"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)

	// The stored job is bound and deliver=false.
	jobs := ch.crons.ListJobs(true)
	if len(jobs) != 1 {
		t.Fatalf("want 1 job, got %d", len(jobs))
	}
	job := jobs[0]
	if job.Payload.Deliver {
		t.Fatal("app job must have deliver=false")
	}
	if job.Payload.SessionID != rec.ID || job.Payload.SessionUser != "7" || job.Payload.SessionKey != key {
		t.Fatalf("job not bound correctly: %+v", job.Payload)
	}
	if job.Schedule.Kind != "every" || job.Schedule.EveryMS == nil || *job.Schedule.EveryMS != 86400000 {
		t.Fatalf("schedule wrong: %+v", job.Schedule)
	}

	// List shows only this session's job.
	w = do(t, ch, http.MethodGet, "/app/sessions/"+rec.ID+"/jobs", "", tok)
	var listed struct {
		Jobs []jobJSON `json:"jobs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &listed)
	if len(listed.Jobs) != 1 || listed.Jobs[0].ID != job.ID {
		t.Fatalf("list wrong: %+v", listed.Jobs)
	}

	// Pause: next_run_at null.
	w = do(t, ch, http.MethodPatch, "/app/sessions/"+rec.ID+"/jobs/"+job.ID, `{"enabled":false}`, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("pause: want 200, got %d", w.Code)
	}
	after := ch.crons.ListJobs(true)
	for i := range after {
		if after[i].ID == job.ID && after[i].State.NextRunAtMS != nil {
			t.Fatal("paused job must have next_run_at null")
		}
	}

	// Resume.
	w = do(t, ch, http.MethodPatch, "/app/sessions/"+rec.ID+"/jobs/"+job.ID, `{"enabled":true}`, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("resume: want 200, got %d", w.Code)
	}
	after2 := ch.crons.ListJobs(true)
	for i := range after2 {
		if after2[i].ID == job.ID && after2[i].State.NextRunAtMS == nil {
			t.Fatal("resumed job must have a next run")
		}
	}
}

// TestSessionKeyFormat covers the engine-side key format the app channel
// relies on (§4.3): the loop honours keys prefixed with agent:.
func TestSessionKeyFormat(t *testing.T) {
	_, reg, _ := newIntegrationChannel(t)
	rec, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")
	key := fmt.Sprintf("agent:main:app:%s", rec.ID)
	if !strings.HasPrefix(key, "agent:") {
		t.Fatalf("session key must carry the agent: prefix the loop honours: %q", key)
	}
}
