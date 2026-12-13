// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package common

import (
	"regexp"
	"strings"
	"testing"
)

func TestSessionHeaderID_Format(t *testing.T) {
	got := SessionHeaderID("sk_v1_0123456789abcdef")

	if !strings.HasPrefix(got, "ses_") {
		t.Fatalf("SessionHeaderID() = %q, want ses_ prefix", got)
	}
	digest := strings.TrimPrefix(got, "ses_")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(digest) {
		t.Fatalf("SessionHeaderID() digest = %q, want 64 lowercase hex characters", digest)
	}
	if len(got) != 68 {
		t.Fatalf("len(SessionHeaderID()) = %d, want 68", len(got))
	}
}

func TestSessionHeaderID_StableForSameKey(t *testing.T) {
	key := "agent:main:telegram:direct:42"
	if first, second := SessionHeaderID(key), SessionHeaderID(key); first != second {
		t.Fatalf("SessionHeaderID() not stable: %q != %q", first, second)
	}
}

func TestSessionHeaderID_DistinctKeys(t *testing.T) {
	keys := []string{
		"sk_v1_0123456789abcdef",
		"agent:main:telegram:direct:42",
		"agent:main:discord:channel:7",
		"heartbeat",
	}
	seen := make(map[string]string, len(keys))
	for _, key := range keys {
		id := SessionHeaderID(key)
		if other, ok := seen[id]; ok {
			t.Fatalf("SessionHeaderID(%q) and SessionHeaderID(%q) both = %q", key, other, id)
		}
		seen[id] = key
	}
}

func TestSessionHeaderID_BlankKeyUsesSystemLabel(t *testing.T) {
	systemID := SessionHeaderID(sessionHeaderSystemLabel)
	for _, key := range []string{"", " ", "\t", " \n\t "} {
		if got := SessionHeaderID(key); got != systemID {
			t.Fatalf("SessionHeaderID(%q) = %q, want system value %q", key, got, systemID)
		}
	}
	for _, key := range []string{"heartbeat", "sk_v1_0123456789abcdef"} {
		if SessionHeaderID(key) == systemID {
			t.Fatalf("SessionHeaderID(%q) collides with the system value", key)
		}
	}
}

func TestSessionHeaderID_DoesNotContainRawKey(t *testing.T) {
	for _, key := range []string{
		"sk_v1_0123456789abcdef",
		"agent:main:telegram:direct:42",
		"heartbeat",
	} {
		if id := SessionHeaderID(key); strings.Contains(id, key) {
			t.Fatalf("SessionHeaderID(%q) = %q leaks the raw key", key, id)
		}
	}
}
