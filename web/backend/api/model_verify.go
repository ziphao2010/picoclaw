package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
)

// generationVerifyTimeout bounds the optional manual generation check.
const generationVerifyTimeout = 30 * time.Second

// verifyResponsesGeneration performs one short Responses request so the user
// can see whether the endpoint actually generates text. It is only reachable
// from an explicit manual action because the request may be billed; automatic
// list refreshes and connectivity probes never call it.
func verifyResponsesGeneration(w http.ResponseWriter, r *http.Request, m *config.ModelConfig) {
	reply := func(success bool, status string, latency int64, detail string) {
		w.Header().Set("Content-Type", "application/json")
		payload := map[string]any{"success": success, "latency_ms": latency, "status": status}
		if detail != "" {
			payload["error"] = detail
		}
		_ = json.NewEncoder(w).Encode(payload)
	}

	key := m.APIKey()
	switch strings.ToLower(strings.TrimSpace(m.AuthMethod)) {
	case "oauth", "token":
		reply(false, modelStatusUnconfigured, 0, "openai-responses requires API key authentication")
		return
	}

	provider, modelID, err := providers.CreateProviderFromConfig(m)
	if err != nil {
		reply(false, modelStatusUnreachable, 0, generationErrorDetail(err, key))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), generationVerifyTimeout)
	defer cancel()

	start := time.Now()
	result, err := provider.Chat(
		ctx,
		[]providers.Message{{Role: "user", Content: "Reply with the single word OK."}},
		nil,
		modelID,
		// Reasoning tokens count toward the output limit, so leave headroom
		// for a short reply even at the default effort.
		map[string]any{"max_tokens": 256},
	)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		reply(false, modelStatusUnreachable, latency, generationErrorDetail(err, key))
		return
	}
	if result == nil || (strings.TrimSpace(result.Content) == "" && len(result.ToolCalls) == 0) {
		reply(false, modelStatusUnreachable, latency, "endpoint returned an empty response")
		return
	}
	reply(true, modelStatusAvailable, latency, "")
}

// generationErrorDetail keeps the provider message readable in the UI without
// echoing the credential or an unbounded response body.
func generationErrorDetail(err error, key string) string {
	detail := strings.TrimSpace(err.Error())
	if key != "" {
		detail = strings.ReplaceAll(detail, key, "[redacted]")
	}
	detail = strings.Join(strings.Fields(detail), " ")
	if utf8.RuneCountInString(detail) > 400 {
		detail = string([]rune(detail)[:400]) + "…"
	}
	return detail
}
