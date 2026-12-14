package config

import "testing"

// NRA-6107 security triage (Heridia, 2026-12-10): the mobile-client channel
// defaults must be the safe ones — MaxJobsPerSession 5 (was 50, a cost-abuse
// vector for a mobile client) and a per-token rate limit of 100 req/min.
func TestAppChannelSecurityDefaults(t *testing.T) {
	cfg := DefaultConfig()

	if got := cfg.Channels.App.MaxJobsPerSession; got != 5 {
		t.Errorf("MaxJobsPerSession default = %d, want 5", got)
	}
	if got := cfg.Channels.App.RateLimitPerMinute; got != 100 {
		t.Errorf("RateLimitPerMinute default = %d, want 100", got)
	}
}

// The shared constants are the single source of truth: jobs.go and the
// rate limiter fall back to them when the config value is unset (<= 0).
func TestAppChannelSecurityConstantValues(t *testing.T) {
	if DefaultMaxJobsPerSession != 5 {
		t.Errorf("DefaultMaxJobsPerSession = %d, want 5", DefaultMaxJobsPerSession)
	}
	if DefaultRateLimitPerMinute != 100 {
		t.Errorf("DefaultRateLimitPerMinute = %d, want 100", DefaultRateLimitPerMinute)
	}
}