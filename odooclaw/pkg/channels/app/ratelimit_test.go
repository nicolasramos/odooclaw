package app

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/config"
)

// NRA-6107 security triage: per-token rate limiting in the /app/ HTTP layer.
// Exceeding the limit answers 429 rate_limited.

func TestRateLimiterFixedWindow(t *testing.T) {
	l := newRateLimiter(3, time.Minute)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	for i := 1; i <= 3; i++ {
		if !l.allow("42", now) {
			t.Fatalf("request %d within window: want allowed", i)
		}
	}
	if l.allow("42", now.Add(30*time.Second)) {
		t.Fatal("4th request within the window: want denied")
	}
	// A new window restarts the budget.
	if !l.allow("42", now.Add(61*time.Second)) {
		t.Fatal("first request of the next window: want allowed")
	}
}

func TestRateLimiterKeysAreIndependent(t *testing.T) {
	l := newRateLimiter(1, time.Minute)
	now := time.Now()

	if !l.allow("42", now) {
		t.Fatal("user 42 first request: want allowed")
	}
	if l.allow("42", now) {
		t.Fatal("user 42 second request: want denied")
	}
	if !l.allow("43", now) {
		t.Fatal("user 43 first request: want allowed (independent budget)")
	}
}

func TestRateLimiterSweepsStaleBuckets(t *testing.T) {
	l := newRateLimiter(100, time.Minute)
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	// Force the sweep path by growing the map past the threshold.
	for i := 0; i < sweepThreshold+10; i++ {
		l.allow(strconv.Itoa(i), base)
	}
	// Time moves past every stale window; the next call must sweep and the
	// map must not keep growing without bound.
	l.allow("fresh", base.Add(time.Hour))
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	if n > sweepThreshold {
		t.Fatalf("buckets after sweep = %d, want <= %d", n, sweepThreshold)
	}
}

// HTTP level: with a limit of 2 requests/min the third request is rejected
// with 429 rate_limited, and the error body carries the stable code.
func TestRateLimitHTTP429(t *testing.T) {
	ch, _, _, _ := newTestChannelWithRateLimit(t, 2)

	tok := tokenForJTI(t, "42", "jti-rl")
	for i := 1; i <= 2; i++ {
		if w := do(t, ch, http.MethodGet, "/app/sessions", "", tok); w.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i, w.Code)
		}
	}

	w := do(t, ch, http.MethodGet, "/app/sessions", "", tok)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("request 3: status = %d, want 429", w.Code)
	}
	var body errBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v (%s)", err, w.Body.String())
	}
	if body.Error.Code != "rate_limited" {
		t.Errorf("error code = %q, want rate_limited", body.Error.Code)
	}
}

// The limit is per token subject: two tokens of different users get separate
// budgets, so one burning client cannot throttle another.
func TestRateLimitPerSubject(t *testing.T) {
	ch, _, _, _ := newTestChannelWithRateLimit(t, 1)

	tokA := tokenForJTI(t, "42", "jti-rl-a")
	tokB := tokenForJTI(t, "43", "jti-rl-b")

	if w := do(t, ch, http.MethodGet, "/app/sessions", "", tokA); w.Code != http.StatusOK {
		t.Fatalf("user 42 first: status = %d, want 200", w.Code)
	}
	if w := do(t, ch, http.MethodGet, "/app/sessions", "", tokA); w.Code != http.StatusTooManyRequests {
		t.Fatalf("user 42 second: status = %d, want 429", w.Code)
	}
	if w := do(t, ch, http.MethodGet, "/app/sessions", "", tokB); w.Code != http.StatusOK {
		t.Fatalf("user 43 first: status = %d, want 200 (independent budget)", w.Code)
	}
}

// An unset (<= 0) RateLimitPerMinute falls back to the shared default instead
// of rejecting everything: existing configs that predate the field keep
// working.
func TestRateLimitZeroFallsBackToDefault(t *testing.T) {
	l := newRateLimiterFromConfig(config.AppConfig{RateLimitPerMinute: 0})
	if l.limit != config.DefaultRateLimitPerMinute {
		t.Fatalf("limit = %d, want default %d", l.limit, config.DefaultRateLimitPerMinute)
	}
}

func newTestChannelWithRateLimit(t *testing.T, perMinute int) (*Channel, interface{ Close() error }, interface{}, interface{}) {
	t.Helper()
	ch, reg, crons, sessions := newTestChannel(t)
	ch.cfg.RateLimitPerMinute = perMinute
	ch.limiter = newRateLimiterFromConfig(ch.cfg)
	return ch, reg, crons, sessions
}