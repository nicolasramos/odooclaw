// OdooClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package webhookauth

import "testing"

func TestAuthorized(t *testing.T) {
	cases := []struct {
		name         string
		configured   string
		provided     string
		allowNoToken bool
		want         bool
	}{
		{"matching token", "s3cret", "s3cret", false, true},
		{"mismatched token", "s3cret", "wrong", false, false},
		{"missing token with config", "s3cret", "", false, false},
		{"length mismatch does not panic", "s3cret", "short", false, false},
		{"configured token still required with opt-in", "s3cret", "wrong", true, false},
		{"empty config rejects by default", "", "anything", false, false},
		{"empty config with empty token rejects", "", "", false, false},
		{"empty config allows explicit opt-in", "", "", true, true},
		{"opt-in ignores provided value", "", "whatever", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Authorized(tc.configured, tc.provided, tc.allowNoToken); got != tc.want {
				t.Fatalf("Authorized(%q, %q, %v) = %v, want %v", tc.configured, tc.provided, tc.allowNoToken, got, tc.want)
			}
		})
	}
}