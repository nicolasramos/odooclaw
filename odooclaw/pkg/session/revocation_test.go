package session

import (
	"path/filepath"
	"testing"
	"time"
)

// NRA-6107 security triage: the revocation list lives in the SAME SQLite
// file as the session records (sessions.sqlite), consulted on every token
// verification. These tests cover the store itself.

func openTestRegistry(t *testing.T) *Registry {
	t.Helper()
	reg, err := OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	return reg
}

func TestRevokeTokenRoundTrip(t *testing.T) {
	reg := openTestRegistry(t)
	now := time.Now()

	if revoked, err := reg.IsTokenRevoked("jti-1", now); err != nil || revoked {
		t.Fatalf("before revoke: revoked=%v err=%v, want false/nil", revoked, err)
	}
	if err := reg.RevokeToken("jti-1", "42", now.Add(10*time.Minute)); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	revoked, err := reg.IsTokenRevoked("jti-1", now)
	if err != nil {
		t.Fatalf("IsTokenRevoked: %v", err)
	}
	if !revoked {
		t.Fatal("token jti-1 must be revoked after RevokeToken")
	}
}

func TestRevokeTokenIdempotent(t *testing.T) {
	reg := openTestRegistry(t)
	now := time.Now()

	for i := 0; i < 2; i++ {
		if err := reg.RevokeToken("jti-dup", "42", now.Add(10*time.Minute)); err != nil {
			t.Fatalf("RevokeToken #%d: %v", i+1, err)
		}
	}
	revoked, err := reg.IsTokenRevoked("jti-dup", now)
	if err != nil || !revoked {
		t.Fatalf("revoked=%v err=%v, want true/nil", revoked, err)
	}
}

func TestIsTokenRevokedUnknownJti(t *testing.T) {
	reg := openTestRegistry(t)
	revoked, err := reg.IsTokenRevoked("jti-never-issued", time.Now())
	if err != nil {
		t.Fatalf("IsTokenRevoked: %v", err)
	}
	if revoked {
		t.Fatal("unknown jti must not be revoked")
	}
}

// A revocation row whose token has already expired stops counting: the token
// itself is rejected as expired by VerifyToken before the revocation check,
// so the row is dead weight (and purge cleans it up).
func TestRevokedTokenPastExpiryNotCounted(t *testing.T) {
	reg := openTestRegistry(t)
	past := time.Now().Add(-time.Hour)

	if err := reg.RevokeToken("jti-old", "42", past); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	revoked, err := reg.IsTokenRevoked("jti-old", time.Now())
	if err != nil {
		t.Fatalf("IsTokenRevoked: %v", err)
	}
	if revoked {
		t.Fatal("a revocation whose token expired an hour ago must not count")
	}
}

func TestPurgeExpiredRevocations(t *testing.T) {
	reg := openTestRegistry(t)
	now := time.Now()

	if err := reg.RevokeToken("jti-past-1", "42", now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("RevokeToken past-1: %v", err)
	}
	if err := reg.RevokeToken("jti-past-2", "43", now.Add(-1*time.Hour)); err != nil {
		t.Fatalf("RevokeToken past-2: %v", err)
	}
	if err := reg.RevokeToken("jti-live", "44", now.Add(10*time.Minute)); err != nil {
		t.Fatalf("RevokeToken live: %v", err)
	}

	n, err := reg.PurgeExpiredRevocations(now)
	if err != nil {
		t.Fatalf("PurgeExpiredRevocations: %v", err)
	}
	if n != 2 {
		t.Errorf("purged = %d, want 2", n)
	}
	revoked, err := reg.IsTokenRevoked("jti-live", now)
	if err != nil || !revoked {
		t.Fatalf("live revocation lost: revoked=%v err=%v", revoked, err)
	}
}