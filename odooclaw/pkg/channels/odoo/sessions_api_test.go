package odoo

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// NRA-6602: read-only sessions API served by the Odoo channel under the
// webhook path (GET <webhook>/sessions and GET <webhook>/sessions/<id>),
// authenticated with the module webhook token. These tests cover CA1-CA5 of
// the spec: token handling (including the D6 default-deny on empty token),
// user filtering and ordering, detail + transcript filtering (tool messages
// never exposed, other-user id is 404), limit/offset validation, method
// restriction and the unwired-registry 503.

const sessionsTestToken = "sessions-test-token"

// newSessionsTestChannel builds an OdooChannel with the given webhook token,
// a real SQLite registry and a real SessionManager over temp storage (the
// same layout the agent uses: <workspace>/sessions/sessions.sqlite), wired
// through SetSessionSource exactly like the agent loop does in production.
func newSessionsTestChannel(t *testing.T, token string) (*OdooChannel, *session.Registry, *session.SessionManager, string) {
	t.Helper()
	workspace := t.TempDir()
	ch, err := NewOdooChannel(config.OdooConfig{WebhookPath: "/webhook/odoo", WebhookToken: token}, bus.NewMessageBus(), workspace)
	if err != nil {
		t.Fatalf("NewOdooChannel() error = %v", err)
	}
	reg, err := session.OpenRegistry(filepath.Join(workspace, "sessions", "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry() error = %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	sm := session.NewSessionManager(filepath.Join(workspace, "sessions"))
	ch.SetSessionSource(channels.OdooSessionSource{Registry: reg, History: sm, Workspace: workspace})
	return ch, reg, sm, workspace
}

// seedSession creates (or resumes) a registry record and gives it a session
// key plus a last message, mirroring what touchSessionRegistry does.
func seedSession(t *testing.T, reg *session.Registry, workspace, userID, document, subject, sessionKey string) *session.Record {
	t.Helper()
	rec, err := reg.ResolveOrCreate(userID, workspace, "odoo", document, subject)
	if err != nil {
		t.Fatalf("ResolveOrCreate(%q) error = %v", userID, err)
	}
	if err := reg.Touch(rec.ID, session.TouchUpdate{
		Channel:     "odoo",
		LastMessage: "last message of " + userID,
		SessionKey:  sessionKey,
	}); err != nil {
		t.Fatalf("Touch(%q) error = %v", rec.ID, err)
	}
	out, err := reg.Get(rec.ID)
	if err != nil || out == nil {
		t.Fatalf("Get(%q) = %v, %v", rec.ID, out, err)
	}
	return out
}

// sessionsTestServer mounts the channel on a ServeMux the same way
// channels.Manager.SetupHTTPServer does (webhook path + extra paths), with
// no proactive/pipeline handler involved: the sessions routes must work on a
// default gateway (CA5, D8).
func sessionsTestServer(t *testing.T, ch *OdooChannel) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(ch.WebhookPath(), ch)
	for _, p := range ch.WebhookExtraPaths() {
		mux.Handle(p, ch)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func sessionsRequest(t *testing.T, method, url, token string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	if token != "" {
		req.Header.Set("X-OdooClaw-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s error = %v", method, url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body error = %v", err)
	}
	return resp, string(body)
}

func decodeSessionsError(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("error body is not JSON: %q", body)
	}
	return m
}

// CA1: the token is required and must match; without it (or with a wrong
// one) the response is 401 unauthorized and carries no session data.
func TestSessionsAPI_RequiresToken(t *testing.T) {
	ch, reg, _, workspace := newSessionsTestChannel(t, sessionsTestToken)
	seedSession(t, reg, workspace, "42", "sale.order/7", "subject-42", "key-42")
	srv := sessionsTestServer(t, ch)

	for _, tc := range []struct {
		name  string
		token string
	}{
		{"no header", ""},
		{"wrong token", "not-the-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := sessionsRequest(t, http.MethodGet, srv.URL+"/webhook/odoo/sessions", tc.token)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (body %q)", resp.StatusCode, body)
			}
			m := decodeSessionsError(t, body)
			if m["ok"] != false || m["error"] != "unauthorized" {
				t.Fatalf("body = %q, want ok=false error=unauthorized", body)
			}
			if strings.Contains(body, "subject-42") || strings.Contains(body, "sale.order/7") {
				t.Fatalf("401 body leaks session data: %q", body)
			}
		})
	}

	t.Run("correct token", func(t *testing.T) {
		resp, body := sessionsRequest(t, http.MethodGet, srv.URL+"/webhook/odoo/sessions", sessionsTestToken)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %q)", resp.StatusCode, body)
		}
		var out struct {
			OK       bool `json:"ok"`
			Sessions []map[string]any `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("decode: %v (%q)", err, body)
		}
		if !out.OK || len(out.Sessions) != 1 {
			t.Fatalf("body = %q, want ok=true with 1 session", body)
		}
		s := out.Sessions[0]
		for _, key := range []string{"id", "user_id", "subject", "channel", "document", "state", "last_message", "created", "updated"} {
			if _, ok := s[key]; !ok {
				t.Errorf("session entry missing key %q: %v", key, s)
			}
		}
		if s["user_id"] != "42" || s["subject"] != "subject-42" || s["channel"] != "odoo" ||
			s["document"] != "sale.order/7" || s["state"] != "active" || s["last_message"] != "last message of 42" {
			t.Errorf("unexpected session entry: %v", s)
		}
		for _, key := range []string{"created", "updated"} {
			if _, err := time.Parse(time.RFC3339, s[key].(string)); err != nil {
				t.Errorf("%s = %v, want RFC3339: %v", key, s[key], err)
			}
		}
	})
}

// CA2 / D6: with an empty configured token the route denies everything,
// including requests that carry no header at all.
func TestSessionsAPI_EmptyTokenDeniesAll(t *testing.T) {
	ch, reg, _, workspace := newSessionsTestChannel(t, "")
	seedSession(t, reg, workspace, "42", "", "subject-42", "key-42")
	srv := sessionsTestServer(t, ch)

	for _, tc := range []struct {
		name  string
		token string
	}{
		{"no header", ""},
		{"any token", "whatever"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := sessionsRequest(t, http.MethodGet, srv.URL+"/webhook/odoo/sessions", tc.token)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (body %q)", resp.StatusCode, body)
			}
			if strings.Contains(body, "subject-42") {
				t.Fatalf("401 body leaks session data: %q", body)
			}
			m := decodeSessionsError(t, body)
			if m["error"] != "unauthorized" {
				t.Fatalf("body = %q, want error=unauthorized", body)
			}
		})
	}
}

// CA3: user filtering, updated-descending order, empty document as "" and
// limit/offset validation.
func TestSessionsAPI_ListsFilteredAndOrdered(t *testing.T) {
	ch, reg, _, workspace := newSessionsTestChannel(t, sessionsTestToken)
	first := seedSession(t, reg, workspace, "42", "sale.order/7", "subject-42", "key-42")
	// The registry stores timestamps with second precision; sleep so the two
	// records have distinguishable `updated` values.
	time.Sleep(1100 * time.Millisecond)
	second := seedSession(t, reg, workspace, "77", "", "subject-77", "key-77")
	srv := sessionsTestServer(t, ch)

	type listOut struct {
		OK       bool             `json:"ok"`
		Sessions []map[string]any `json:"sessions"`
	}
	get := func(t *testing.T, query string) listOut {
		t.Helper()
		resp, body := sessionsRequest(t, http.MethodGet, srv.URL+"/webhook/odoo/sessions"+query, sessionsTestToken)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200 (body %q)", query, resp.StatusCode, body)
		}
		var out listOut
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("decode %q: %v", body, err)
		}
		if !out.OK {
			t.Fatalf("body %q: ok != true", body)
		}
		return out
	}

	t.Run("user filter", func(t *testing.T) {
		out := get(t, "?user_id=42")
		if len(out.Sessions) != 1 || out.Sessions[0]["id"] != first.ID {
			t.Fatalf("user_id=42 returned %v, want only session %s", out.Sessions, first.ID)
		}
	})

	t.Run("no filter lists all in workspace, updated desc", func(t *testing.T) {
		out := get(t, "")
		if len(out.Sessions) != 2 {
			t.Fatalf("returned %d sessions, want 2", len(out.Sessions))
		}
		if out.Sessions[0]["id"] != second.ID || out.Sessions[1]["id"] != first.ID {
			t.Fatalf("order = [%v %v], want [%s %s] (updated desc)",
				out.Sessions[0]["id"], out.Sessions[1]["id"], second.ID, first.ID)
		}
		// Empty document serialises as an empty string, never omitted (spec 4.1).
		if doc, ok := out.Sessions[0]["document"]; !ok || doc != "" {
			t.Errorf("empty document = %v (present=%v), want \"\"", doc, ok)
		}
	})

	t.Run("limit and offset", func(t *testing.T) {
		out := get(t, "?limit=1")
		if len(out.Sessions) != 1 || out.Sessions[0]["id"] != second.ID {
			t.Fatalf("limit=1 returned %v, want the most recent only", out.Sessions)
		}
		out = get(t, "?offset=1&limit=1")
		if len(out.Sessions) != 1 || out.Sessions[0]["id"] != first.ID {
			t.Fatalf("offset=1&limit=1 returned %v, want the older session", out.Sessions)
		}
		out = get(t, "?offset=5")
		if len(out.Sessions) != 0 {
			t.Fatalf("offset beyond end returned %v, want empty list", out.Sessions)
		}
	})

	t.Run("invalid parameters are 400", func(t *testing.T) {
		for _, query := range []string{"?limit=0", "?limit=201", "?offset=-1", "?limit=abc", "?offset=x"} {
			resp, body := sessionsRequest(t, http.MethodGet, srv.URL+"/webhook/odoo/sessions"+query, sessionsTestToken)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("GET %s status = %d, want 400 (body %q)", query, resp.StatusCode, body)
				continue
			}
			m := decodeSessionsError(t, body)
			if m["ok"] != false || m["error"] != "invalid_request" {
				t.Errorf("GET %s body = %q, want ok=false error=invalid_request", query, body)
			}
		}
	})

	t.Run("empty registry is 200 with empty list", func(t *testing.T) {
		ch2, _, _, _ := newSessionsTestChannel(t, sessionsTestToken)
		srv2 := sessionsTestServer(t, ch2)
		resp, body := sessionsRequest(t, http.MethodGet, srv2.URL+"/webhook/odoo/sessions", sessionsTestToken)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %q)", resp.StatusCode, body)
		}
		var out listOut
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("decode %q: %v", body, err)
		}
		if !out.OK || out.Sessions == nil || len(out.Sessions) != 0 {
			t.Fatalf("body = %q, want ok=true and an empty (non-null) sessions array", body)
		}
	})
}

// CA4: detail returns session + transcript; the transcript holds only
// user/assistant messages with non-empty content, in order, tool messages
// never; another user's id is 404 without data; unknown id is 404.
func TestSessionsAPI_DetailAndTranscript(t *testing.T) {
	ch, reg, sm, workspace := newSessionsTestChannel(t, sessionsTestToken)
	rec := seedSession(t, reg, workspace, "42", "sale.order/7", "subject-42", "key-42")
	key := rec.SessionKey
	sm.AddMessage(key, "user", "hola")
	sm.AddMessage(key, "assistant", "hola, en que puedo ayudar")
	sm.AddMessage(key, "tool", "internal tool output that must never leak")
	sm.AddMessage(key, "user", "")
	sm.AddMessage(key, "assistant", "seguimos")
	srv := sessionsTestServer(t, ch)

	type detailOut struct {
		OK        bool           `json:"ok"`
		Session   map[string]any `json:"session"`
		Transcript []map[string]any `json:"transcript"`
	}
	getDetail := func(t *testing.T, path string) (*http.Response, detailOut, string) {
		t.Helper()
		resp, body := sessionsRequest(t, http.MethodGet, srv.URL+path, sessionsTestToken)
		var out detailOut
		if resp.StatusCode == http.StatusOK {
			if err := json.Unmarshal([]byte(body), &out); err != nil {
				t.Fatalf("decode %q: %v", body, err)
			}
		}
		return resp, out, body
	}

	t.Run("own session returns session and filtered transcript", func(t *testing.T) {
		resp, out, body := getDetail(t, "/webhook/odoo/sessions/"+rec.ID+"?user_id=42")
		if resp.StatusCode != http.StatusOK || !out.OK {
			t.Fatalf("status = %d body = %q", resp.StatusCode, body)
		}
		if out.Session["id"] != rec.ID || out.Session["user_id"] != "42" {
			t.Fatalf("unexpected session: %v", out.Session)
		}
		if len(out.Transcript) != 3 {
			t.Fatalf("transcript = %v, want 3 entries (tool and empty filtered out)", out.Transcript)
		}
		want := [][2]string{{"user", "hola"}, {"assistant", "hola, en que puedo ayudar"}, {"assistant", "seguimos"}}
		for i, w := range want {
			if out.Transcript[i]["role"] != w[0] || out.Transcript[i]["content"] != w[1] {
				t.Errorf("transcript[%d] = %v, want %v", i, out.Transcript[i], w)
			}
		}
		if strings.Contains(body, "must never leak") {
			t.Errorf("tool message leaked in body: %q", body)
		}
	})

	t.Run("detail without user_id works (admin case)", func(t *testing.T) {
		resp, out, body := getDetail(t, "/webhook/odoo/sessions/"+rec.ID)
		if resp.StatusCode != http.StatusOK || !out.OK {
			t.Fatalf("status = %d body = %q", resp.StatusCode, body)
		}
		if len(out.Transcript) != 3 {
			t.Fatalf("transcript = %v, want 3 entries", out.Transcript)
		}
	})

	t.Run("transcript limit keeps the last entries", func(t *testing.T) {
		_, out, _ := getDetail(t, "/webhook/odoo/sessions/"+rec.ID+"?limit=1")
		if len(out.Transcript) != 1 || out.Transcript[0]["content"] != "seguimos" {
			t.Fatalf("limit=1 transcript = %v, want the last message only", out.Transcript)
		}
		for _, query := range []string{"?limit=0", "?limit=501"} {
			resp, _, body := getDetail(t, "/webhook/odoo/sessions/"+rec.ID+query)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("GET %s status = %d, want 400 (body %q)", query, resp.StatusCode, body)
			}
		}
	})

	t.Run("other user id is 404 without data", func(t *testing.T) {
		other := seedSession(t, reg, workspace, "77", "", "subject-77", "key-77")
		sm.AddMessage(other.SessionKey, "user", "secret of 77")
		resp, body := sessionsRequest(t, http.MethodGet, srv.URL+"/webhook/odoo/sessions/"+rec.ID+"?user_id=77", sessionsTestToken)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body %q)", resp.StatusCode, body)
		}
		m := decodeSessionsError(t, body)
		if m["ok"] != false || m["error"] != "session_not_found" {
			t.Fatalf("body = %q, want ok=false error=session_not_found", body)
		}
		if strings.Contains(body, "hola") || strings.Contains(body, "transcript") {
			t.Fatalf("404 body leaks data: %q", body)
		}
	})

	t.Run("unknown id is 404", func(t *testing.T) {
		resp, body := sessionsRequest(t, http.MethodGet, srv.URL+"/webhook/odoo/sessions/deadbeef", sessionsTestToken)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body %q)", resp.StatusCode, body)
		}
		m := decodeSessionsError(t, body)
		if m["error"] != "session_not_found" {
			t.Fatalf("body = %q, want error=session_not_found", body)
		}
	})

	t.Run("detail with extra path segments is 404", func(t *testing.T) {
		resp, _ := sessionsRequest(t, http.MethodGet, srv.URL+"/webhook/odoo/sessions/"+rec.ID+"/extra", sessionsTestToken)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", resp.StatusCode)
		}
	})
}

// CA5: only GET is allowed on both routes; anything else is 405.
func TestSessionsAPI_MethodNotAllowed(t *testing.T) {
	ch, reg, _, workspace := newSessionsTestChannel(t, sessionsTestToken)
	rec := seedSession(t, reg, workspace, "42", "", "subject-42", "key-42")
	srv := sessionsTestServer(t, ch)

	paths := []string{"/webhook/odoo/sessions", "/webhook/odoo/sessions/" + rec.ID}
	for _, path := range paths {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			resp, body := sessionsRequest(t, method, srv.URL+path, sessionsTestToken)
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("%s %s status = %d, want 405 (body %q)", method, path, resp.StatusCode, body)
				continue
			}
			m := decodeSessionsError(t, body)
			if m["ok"] != false || m["error"] != "method_not_allowed" {
				t.Errorf("%s %s body = %q, want ok=false error=method_not_allowed", method, path, body)
			}
		}
	}
}

// The routes answer 503 registry_unavailable while the session source is not
// wired (agent absent, registry open failed): never an empty 200 that would
// be mistaken for "no sessions".
func TestSessionsAPI_RegistryNotWiredIs503(t *testing.T) {
	workspace := t.TempDir()
	ch, err := NewOdooChannel(config.OdooConfig{WebhookPath: "/webhook/odoo", WebhookToken: sessionsTestToken}, bus.NewMessageBus(), workspace)
	if err != nil {
		t.Fatalf("NewOdooChannel() error = %v", err)
	}
	srv := sessionsTestServer(t, ch)

	for _, path := range []string{"/webhook/odoo/sessions", "/webhook/odoo/sessions/anything"} {
		resp, body := sessionsRequest(t, http.MethodGet, srv.URL+path, sessionsTestToken)
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("GET %s status = %d, want 503 (body %q)", path, resp.StatusCode, body)
			continue
		}
		m := decodeSessionsError(t, body)
		if m["ok"] != false || m["error"] != "registry_unavailable" {
			t.Errorf("GET %s body = %q, want ok=false error=registry_unavailable", path, body)
		}
	}
}

// D8 / mount contract: the sessions routes are extra paths of the channel, so
// they are mounted on a default gateway (no proactive, no pipeline) and the
// webhook path default applies when the config leaves it empty.
func TestSessionsAPI_MountedOnDefaultGateway(t *testing.T) {
	ch, err := NewOdooChannel(config.OdooConfig{}, bus.NewMessageBus(), t.TempDir())
	if err != nil {
		t.Fatalf("NewOdooChannel() error = %v", err)
	}
	extras := ch.WebhookExtraPaths()
	joined := strings.Join(extras, ",")
	for _, want := range []string{"/webhook/odoo/system", "/webhook/odoo/sessions", "/webhook/odoo/sessions/"} {
		if !strings.Contains(joined, want) {
			t.Errorf("WebhookExtraPaths() = %v, missing %q", extras, want)
		}
	}
}