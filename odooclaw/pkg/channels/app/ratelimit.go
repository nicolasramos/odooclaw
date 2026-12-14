package app

import (
	"sync"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/config"
)

// Per-token rate limiting (NRA-6107 security triage): the /app/ surface had
// no request budget, so a runaway or leaked token could hammer the gateway
// (and, through POST /message and POST /jobs, the model bill) unbounded.
//
// The budget is keyed by the token SUBJECT (the Odoo user id), not by the
// token jti: tokens are re-minted at every app bootstrap, so a per-jti
// counter would reset on each re-mint and a burning client would never hit
// the limit. Per-subject is the secure reading of "rate limiting por token"
// — one user, one budget, regardless of how many tokens they hold.
//
// Fixed one-minute window per subject. In-memory only: a gateway restart
// resets the budgets, which is acceptable for an abuse bound (the limit is
// not a billing ledger).
const sweepThreshold = 1024

type rateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	buckets map[string]*rateBucket
}

type rateBucket struct {
	count       int
	windowStart time.Time
}

// newRateLimiter builds a limiter spending `limit` requests per `window`.
func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	if limit < 1 {
		limit = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	return &rateLimiter{limit: limit, window: window, buckets: make(map[string]*rateBucket)}
}

// newRateLimiterFromConfig builds the channel limiter from the config,
// falling back to the shared default when the value is unset (<= 0) so
// configs that predate the field keep working instead of rejecting
// everything.
func newRateLimiterFromConfig(cfg config.AppConfig) *rateLimiter {
	limit := cfg.RateLimitPerMinute
	if limit <= 0 {
		limit = config.DefaultRateLimitPerMinute
	}
	return newRateLimiter(limit, time.Minute)
}

// allow reports whether key may spend one request at now. The first request
// of a window is always allowed (count starts at 1); subsequent requests are
// allowed while count <= limit. Stale buckets are swept when the map grows
// past sweepThreshold, so the memory stays bounded by active subjects.
func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) >= sweepThreshold {
		l.sweepLocked(now)
	}

	b, ok := l.buckets[key]
	if !ok || now.Sub(b.windowStart) >= l.window {
		l.buckets[key] = &rateBucket{count: 1, windowStart: now}
		return true
	}
	b.count++
	return b.count <= l.limit
}

// sweepLocked drops buckets whose window has fully elapsed. Callers hold l.mu.
func (l *rateLimiter) sweepLocked(now time.Time) {
	for k, b := range l.buckets {
		if now.Sub(b.windowStart) >= l.window {
			delete(l.buckets, k)
		}
	}
}