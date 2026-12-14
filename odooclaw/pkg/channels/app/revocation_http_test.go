package app

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// NRA-6107 security triage: a stateless token that is revoked must be
// rejected with 401 token_revoked on the very next request, while tokens
// with another jti keep working.

func tokenForJTI(t *testing.T, sub, jti string) string {
	t.Helper()
	tok, err := SignToken(testSecret, tokenClaims{
		Version:  1,
		Subject:  sub,
		Issued:   time.Now().Unix(),
		Expiry:   time.Now().Add(10 * time.Minute).Unix(),
		ID:       jti,
		Audience: "https://gw.example.test",
	}, time.Now())
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}
	return tok
}

func TestRevokedTokenRejected401(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)

	tok := tokenForJTI(t, "42", "jti-revoked-1")

	// Sanity: the token works before revocation.
	w := do(t, ch, http.MethodGet, "/app/sessions", "", tok)
	if w.Code != http.StatusOK {
		t.Fatalf("before revoke: status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}

	// Revoke the jti in the registry (same sessions.sqlite the channel reads).
	if err := reg.RevokeToken("jti-revoked-1", "42", time.Now().Add(10*time.Minute)); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	w = do(t, ch, http.MethodGet, "/app/sessions", "", tok)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("after revoke: status = %d, want 401", w.Code)
	}
	var body errBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v (%s)", err, w.Body.String())
	}
	if body.Error.Code != "token_revoked" {
		t.Errorf("error code = %q, want token_revoked", body.Error.Code)
	}
}

func TestRevocationIsPerToken(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)

	tokA := tokenForJTI(t, "42", "jti-a")
	tokB := tokenForJTI(t, "42", "jti-b")

	if err := reg.RevokeToken("jti-a", "42", time.Now().Add(10*time.Minute)); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	if w := do(t, ch, http.MethodGet, "/app/sessions", "", tokA); w.Code != http.StatusUnauthorized {
		t.Errorf("revoked token: status = %d, want 401", w.Code)
	}
	if w := do(t, ch, http.MethodGet, "/app/sessions", "", tokB); w.Code != http.StatusOK {
		t.Errorf("other token of the same user: status = %d, want 200", w.Code)
	}
}

// With no registry wired the revocation list cannot be enforced: the channel
// degrades to the pre-revocation behaviour (the token TTL is <= 900 s, so the
// exposure window is bounded) instead of bricking the channel. It must not
// panic and must still serve the request.
func TestRevocationNilRegistryDegradesOpen(t *testing.T) {
	dir := t.TempDir()
	sessions := session.NewSessionManager(dir + "/sessions-json")
	reader := &testReader{reg: nil, workspace: "ws-test", sessions: sessions}
	ch := New(config.AppConfig{
		Enabled:            true,
		TokenSecret:        testSecret,
		PublicURL:          "https://gw.example.test",
		TurnTimeoutSeconds: 120,
		MaxJobsPerSession:  5,
		RateLimitPerMinute: 100,
	}, bus.NewMessageBus(), reader, nil, "", "odoo-webhook-token")

	tok := tokenForJTI(t, "42", "jti-nil-reg")
	w := do(t, ch, http.MethodGet, "/app/sessions", "", tok)
	if w.Code != http.StatusOK {
		t.Fatalf("nil registry: status = %d, want 200 (degraded open)", w.Code)
	}
}