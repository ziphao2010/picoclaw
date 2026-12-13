// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package common

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// OptionSessionKey is the LLM call option carrying the conversation session
// key. Providers that need a stable per-conversation request identity read it
// from the options map on every call instead of keeping state on the provider,
// which is shared by concurrent sessions.
const OptionSessionKey = "session_key"

// sessionHeaderSystemLabel replaces the session key for LLM calls that belong
// to no conversation (for example heartbeats and context maintenance). Hashing
// the label keeps those requests on a stable value that cannot collide with a
// real session key.
const sessionHeaderSystemLabel = "picoclaw:system"

// SessionHeaderID derives the value of a per-conversation request header from
// the conversation's session key: "ses_" plus the lowercase SHA-256 hex digest
// of the key. The same key always yields the same value, different keys yield
// different values (so providers never share prompt caches by accident), and
// the key itself never leaves the process.
func SessionHeaderID(sessionKey string) string {
	if strings.TrimSpace(sessionKey) == "" {
		sessionKey = sessionHeaderSystemLabel
	}
	sum := sha256.Sum256([]byte(sessionKey))
	return "ses_" + hex.EncodeToString(sum[:])
}
