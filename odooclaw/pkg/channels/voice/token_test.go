package voice

import (
	"strings"
	"testing"
	"time"
)

// The web voice channel reuses the token format of the /app/ channel
// (PR #159): "v1.<b64url(payload)>.<b64url(HMAC-SHA256)>". Odoo issues the
// token, the gateway verifies it. These tests pin the format and the
// fail-closed verification semantics (spec D3).

const testSecret = "0123456789abcdef0123456789abcdef-extra-bytes"

func TestIssueAndVerifyTokenRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tok, claims, err := IssueToken(testSecret, "42", "http://gateway.test:8080", 10*time.Minute, now)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		t.Fatalf("token must be v1.<payload>.<mac>, got %q", tok)
	}
	got, verr := VerifyToken(tok, testSecret, "http://gateway.test:8080", now.Add(30*time.Second))
	if verr != nil {
		t.Fatalf("VerifyToken: %v", verr)
	}
	if got.Sub != "42" {
		t.Errorf("sub = %q, want 42", got.Sub)
	}
	if got.Aud != "http://gateway.test:8080" {
		t.Errorf("aud = %q, want gateway public URL", got.Aud)
	}
	if got.V != 1 {
		t.Errorf("v = %d, want 1", got.V)
	}
	if claims.Jti == "" || got.Jti != claims.Jti {
		t.Errorf("jti mismatch: issued %q verified %q", claims.Jti, got.Jti)
	}
}

func TestVerifyTokenRejectsWrongSecret(t *testing.T) {
	now := time.Now()
	tok, _, err := IssueToken(testSecret, "42", "http://gateway.test:8080", time.Minute, now)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	_, verr := VerifyToken(tok, "another-secret-with-enough-length-00", "http://gateway.test:8080", now)
	if verr == nil || verr.Code != ErrCodeInvalidToken {
		t.Fatalf("want invalid_token for wrong secret, got %v", verr)
	}
}

func TestVerifyTokenRejectsTamperedPayload(t *testing.T) {
	now := time.Now()
	tok, _, err := IssueToken(testSecret, "42", "http://gateway.test:8080", time.Minute, now)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	// Swap the sub from 42 to 7 by re-encoding the payload but keeping the MAC.
	parts := strings.Split(tok, ".")
	tampered := "v1." + parts[1] + "." + parts[2]
	_ = tampered
	// Corrupt one byte of the payload segment.
	payload := []byte(parts[1])
	if payload[0] == 'A' {
		payload[0] = 'B'
	} else {
		payload[0] = 'A'
	}
	bad := "v1." + string(payload) + "." + parts[2]
	_, verr := VerifyToken(bad, testSecret, "http://gateway.test:8080", now)
	if verr == nil || verr.Code != ErrCodeInvalidToken {
		t.Fatalf("want invalid_token for tampered payload, got %v", verr)
	}
}

func TestVerifyTokenRejectsExpired(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tok, _, err := IssueToken(testSecret, "42", "http://gateway.test:8080", time.Minute, now)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	_, verr := VerifyToken(tok, testSecret, "http://gateway.test:8080", now.Add(2*time.Minute))
	if verr == nil || verr.Code != ErrCodeTokenExpired {
		t.Fatalf("want token_expired, got %v", verr)
	}
}

func TestVerifyTokenRejectsWrongAudience(t *testing.T) {
	now := time.Now()
	tok, _, err := IssueToken(testSecret, "42", "http://other.test:8080", time.Minute, now)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	_, verr := VerifyToken(tok, testSecret, "http://gateway.test:8080", now)
	if verr == nil || verr.Code != ErrCodeWrongAudience {
		t.Fatalf("want wrong_audience, got %v", verr)
	}
}

func TestVerifyTokenRejectsMalformed(t *testing.T) {
	for _, bad := range []string{"", "x", "v1", "v1.abc", "v2.abc.def", "v1.!!!.???"} {
		if _, verr := VerifyToken(bad, testSecret, "http://gateway.test:8080", time.Now()); verr == nil || verr.Code != ErrCodeInvalidToken {
			t.Errorf("VerifyToken(%q) = %v, want invalid_token", bad, verr)
		}
	}
}

func TestIssueTokenClampsTTLLongerThanMax(t *testing.T) {
	now := time.Now()
	tok, claims, err := IssueToken(testSecret, "42", "http://gateway.test:8080", 24*time.Hour, now)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if claims.Exp-claims.Iat != int64(MaxTokenTTL.Seconds()) {
		t.Errorf("TTL = %d s, want clamped to %d s", claims.Exp-claims.Iat, int64(MaxTokenTTL.Seconds()))
	}
	// A clamped token must still verify at issue time.
	if _, err := VerifyToken(tok, testSecret, "http://gateway.test:8080", now); err != nil {
		t.Errorf("clamped token must verify: %v", err)
	}
}

func TestIssueTokenRejectsWeakInputs(t *testing.T) {
	now := time.Now()
	if _, _, err := IssueToken("short", "42", "aud", time.Minute, now); err == nil {
		t.Error("want error for secret shorter than 32 bytes")
	}
	if _, _, err := IssueToken(testSecret, "", "aud", time.Minute, now); err == nil {
		t.Error("want error for empty sub")
	}
}

func TestVerifyTokenRejectsFutureIatBeyondSkew(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tok, _, err := IssueToken(testSecret, "42", "http://gateway.test:8080", time.Minute, now.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	// Verify 30 s after real now: the token claims to be issued 9.5 min in
	// the future, beyond the 60 s skew.
	if _, verr := VerifyToken(tok, testSecret, "http://gateway.test:8080", now.Add(30*time.Second)); verr == nil || verr.Code != ErrCodeBadClaims {
		t.Fatalf("want bad_claims for far-future iat, got %v", verr)
	}
}
