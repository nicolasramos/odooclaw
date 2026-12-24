// OdooClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

// Package webhookauth centralises the shared-secret verification used by
// inbound webhook endpoints (the Odoo channel webhook and the /system
// module-sync endpoint).
//
// Security contract (fail-closed):
//
//   - When a secret is configured, the presented token must match it
//     byte-for-byte; the comparison runs in constant time.
//   - When no secret is configured, the request is REJECTED unless the
//     operator explicitly opted into unauthenticated mode (allowNoToken,
//     e.g. webhook_allow_no_token in the channel config). An empty
//     configuration is never read as "allow everyone": that default turned
//     every fresh install into an open endpoint reachable from anywhere the
//     webhook port is bound.
package webhookauth

import "crypto/subtle"

// Authorized reports whether a webhook request may proceed.
//
// configured is the secret from the server configuration, provided is the
// value of the X-OdooClaw-Token header, and allowNoToken is the explicit
// opt-in that permits running without a configured secret.
func Authorized(configured, provided string, allowNoToken bool) bool {
	if configured == "" {
		return allowNoToken
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(configured)) == 1
}