package openai_responses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/providers/common"
	pt "github.com/sipeed/picoclaw/pkg/providers/protocoltypes"
)

func newTestProvider(t *testing.T, handler http.HandlerFunc) *Provider {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	provider, err := NewProvider(Config{
		APIBase:        server.URL + "/v1/",
		APIKey:         "test-key",
		Model:          "test-model",
		UserAgent:      "PicoClaw-test",
		RequestTimeout: 5,
	})
	require.NoError(t, err)
	return provider
}

func TestRequestAndToolRoundTrip(t *testing.T) {
	requests := make(chan map[string]any, 2)
	provider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v1/responses", r.URL.Path)
		assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
		assert.Equal(t, "PicoClaw-test", r.Header.Get("User-Agent"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "sample", r.Header.Get("X-Client"))
		assert.Equal(t, common.SessionHeaderID("room"), r.Header.Get("X-Session"))

		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		requests <- body

		w.Header().Set("Content-Type", "application/json")
		if len(body["input"].([]any)) == 1 {
			fmt.Fprint(w, `{"status":"completed","output":[
				{"type":"reasoning","id":"rs_1","encrypted_content":"opaque",
				 "summary":[{"type":"summary_text","text":"checking"}]},
				{"type":"function_call","id":"fc_1","call_id":"call_a",
				 "name":"weather","arguments":"{\"city\":\"Paris\"}"}],
				"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}`)
			return
		}
		fmt.Fprint(w, `{"status":"completed","output":[
			{"type":"message","content":[{"type":"output_text","text":"Sunny"}]}]}`)
	})
	provider.cfg.CustomHeaders = map[string]string{"X-Client": "sample"}
	provider.cfg.SessionHeader = "X-Session"
	provider.cfg.ExtraBody = map[string]any{"parallel_tool_calls": false, "stream": true}
	assert.Equal(t, 5*time.Second, provider.client.Timeout)

	messages := make([]pt.Message, 0, 5)
	messages = append(messages,
		pt.Message{Role: "system", Content: "part one"},
		pt.Message{Role: "system", Content: "part two"},
		pt.Message{Role: "user", Content: "weather?", Media: []string{"data:image/png;base64,AAAA"}},
	)
	tools := []pt.ToolDefinition{{
		Type: "function",
		Function: pt.ToolFunctionDefinition{
			Name:        "weather",
			Description: "forecast",
			Parameters:  map[string]any{"type": "object"},
		},
	}}
	options := map[string]any{
		"max_tokens":            128,
		"temperature":           0.7,
		"thinking_level":        "high",
		"prompt_cache_key":      "bucket",
		"native_search":         true,
		common.OptionSessionKey: "room",
	}

	out, err := provider.Chat(context.Background(), messages, tools, "gpt-6.3-astra", options)
	require.NoError(t, err)
	body := <-requests

	assert.Equal(t, "gpt-6.3-astra", body["model"])
	assert.Equal(t, "part one\n\npart two", body["instructions"])
	assert.Equal(t, float64(128), body["max_output_tokens"])
	assert.Equal(t, map[string]any{"effort": "high"}, body["reasoning"])
	// Temperatures are dropped for reasoning models and effort requests.
	assert.NotContains(t, body, "temperature")
	for _, key := range []string{"stream", "store", "parallel_tool_calls"} {
		assert.Equal(t, false, body[key])
	}
	for _, key := range []string{"messages", "max_tokens"} {
		assert.NotContains(t, body, key)
	}
	// Stateless tool calls need encrypted reasoning even on compatible gateways.
	assert.Equal(t, []any{"reasoning.encrypted_content"}, body["include"])
	require.Len(t, body["tools"], 1, "hosted web search must stay disabled on third-party endpoints")
	assert.NotContains(t, body, "prompt_cache_key")

	tool := body["tools"].([]any)[0].(map[string]any)
	assert.Equal(t, "weather", tool["name"])
	assert.Equal(t, false, tool["strict"])
	assert.NotContains(t, tool, "function")

	parts := body["input"].([]any)[0].(map[string]any)["content"].([]any)
	assert.Equal(t, "input_image", parts[1].(map[string]any)["type"])

	require.Len(t, out.ToolCalls, 1)
	assert.Equal(t, "call_a", out.ToolCalls[0].ID)
	assert.Equal(t, "Paris", out.ToolCalls[0].Arguments["city"])
	assert.Equal(t, "checking", out.ReasoningContent)
	assert.Equal(t, "tool_calls", out.FinishReason)
	assert.Equal(t, &pt.UsageInfo{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10}, out.Usage)

	messages = append(messages,
		pt.Message{Role: "assistant", ToolCalls: out.ToolCalls},
		pt.Message{Role: "tool", ToolCallID: "call_a", Content: "Sunny"},
	)
	history, err := json.Marshal(messages)
	require.NoError(t, err)
	assert.NotContains(t, string(history), "opaque", "reasoning must not be persisted")

	out, err = provider.Chat(context.Background(), messages, tools, "gpt-6.3-astra", options)
	require.NoError(t, err)
	assert.Equal(t, "Sunny", out.Content)

	items := (<-requests)["input"].([]any)
	require.Len(t, items, 4)
	for index, kind := range []string{"reasoning", "function_call", "function_call_output"} {
		assert.Equal(t, kind, items[index+1].(map[string]any)["type"])
	}
	assert.Equal(t, "opaque", items[1].(map[string]any)["encrypted_content"])
	assert.Equal(t, "call_a", items[2].(map[string]any)["call_id"])
	assert.Equal(t, "call_a", items[3].(map[string]any)["call_id"])
	assert.Equal(t, "Sunny", items[3].(map[string]any)["output"])
}

func TestNativeEndpointFeatures(t *testing.T) {
	provider, err := NewProvider(Config{
		APIBase: "https://api.openai.com/v1",
		APIKey:  "test-key",
		Model:   "gpt-5.4",
	})
	require.NoError(t, err)
	require.True(t, provider.SupportsNativeSearch())

	raw := provider.requestBody(nil, []pt.ToolDefinition{{
		Type:     "function",
		Function: pt.ToolFunctionDefinition{Name: "lookup", Parameters: map[string]any{}},
	}}, "gpt-5.4", map[string]any{
		"native_search":    true,
		"prompt_cache_key": "bucket",
	}, false)
	encoded, err := json.Marshal(raw)
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(encoded, &body))

	assert.Equal(t, []any{"reasoning.encrypted_content"}, body["include"])
	assert.Equal(t, "bucket", body["prompt_cache_key"])
	kinds := make([]string, 0, len(body["tools"].([]any)))
	for _, tool := range body["tools"].([]any) {
		kinds = append(kinds, tool.(map[string]any)["type"].(string))
	}
	assert.Contains(t, kinds, "web_search")

	azure, err := NewProvider(Config{APIBase: "https://demo.OpenAI.Azure.com/openai/v1"})
	require.NoError(t, err)
	assert.True(t, azure.SupportsNativeSearch())

	thirdParty, err := NewProvider(Config{APIBase: "https://api.xingchiapi.com/v1"})
	require.NoError(t, err)
	assert.False(t, thirdParty.SupportsNativeSearch())
	assert.Equal(t, "https://api.xingchiapi.com/v1/responses", thirdParty.endpoint)
}

func TestReasoningOnlyForReasoningModels(t *testing.T) {
	provider, err := NewProvider(Config{APIBase: "https://api.openai.com/v1", Model: "gpt-4o"})
	require.NoError(t, err)

	for _, tc := range []struct {
		model         string
		level         string
		wantReasoning bool
		wantTemp      bool
	}{
		{"gpt-4o", "high", false, true},
		{"openai/gpt-5.4", "high", true, false},
		{"gpt-5.4", "off", false, false},
		{"o3-mini", "low", true, false},
	} {
		raw := provider.requestBody(nil, nil, tc.model, map[string]any{
			"thinking_level": tc.level,
			"temperature":    0.3,
		}, false)
		encoded, err := json.Marshal(raw)
		require.NoError(t, err)
		var body map[string]any
		require.NoError(t, json.Unmarshal(encoded, &body))

		assert.Equal(t, tc.wantReasoning, body["reasoning"] != nil, tc.model)
		assert.Equal(t, tc.wantTemp, body["temperature"] != nil, tc.model)
	}
}

func TestStreamingIgnoresOverallTimeout(t *testing.T) {
	// A slow first byte must not be killed by the non-streaming timeout.
	provider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(80 * time.Millisecond)
		events(
			`{"type":"response.completed","response":{"status":"completed","output":`+
				`[{"type":"message","content":[{"type":"output_text","text":"A"}]}]}}`,
		)(w, r)
	})
	provider.client.Timeout = 40 * time.Millisecond

	_, err := provider.Chat(context.Background(), nil, nil, "", nil)
	require.Error(t, err, "non-streaming requests respect the overall timeout")

	out, err := provider.ChatStream(context.Background(), nil, nil, "", nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "A", out.Content)
}

func TestNewProviderValidation(t *testing.T) {
	for _, apiBase := range []string{"", "not a url", "ftp://example.com/v1"} {
		_, err := NewProvider(Config{APIBase: apiBase})
		require.Error(t, err, apiBase)
	}

	full, err := NewProvider(Config{APIBase: " https://example.com/v1/responses/ "})
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/v1/responses", full.endpoint)
}

func events(lines ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		for _, line := range lines {
			// Each physical line in a multi-line SSE event needs its own data field.
			fmt.Fprintf(w, "data: %s\n\n", strings.ReplaceAll(line, "\n", "\ndata: "))
		}
	}
}

func TestStreamCumulativeAndTerminal(t *testing.T) {
	provider := newTestProvider(t, events(
		`{"type":"response.created","response":{"status":"in_progress"}}`,
		`{"type":"response.reasoning_summary_text.delta","delta":"summary"}`,
		`{"type":"response.output_text.delta","delta":"A"}`,
		`{"type":"response.output_text.delta","delta":"B"}`,
		`{"type":"response.output_text.done","text":"AB"}`,
		`{"type":"response.completed","response":{"status":"completed","output":[
			{"type":"message","content":[{"type":"output_text","text":"AB"}]}],
			"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`,
		"[DONE]",
	))

	var chunks []pt.StreamChunk
	out, err := provider.ChatStreamEvents(
		context.Background(), nil, nil, "", nil,
		func(chunk pt.StreamChunk) { chunks = append(chunks, chunk) },
	)
	require.NoError(t, err)
	assert.Equal(t, []pt.StreamChunk{
		{ReasoningContent: "summary"},
		{Content: "A", ReasoningContent: "summary"},
		{Content: "AB", ReasoningContent: "summary"},
	}, chunks)
	assert.Equal(t, "AB", out.Content)
	assert.Equal(t, "summary", out.ReasoningContent)
	require.NotNil(t, out.Usage)
	assert.Equal(t, 3, out.Usage.TotalTokens)

	var texts []string
	_, err = provider.ChatStream(
		context.Background(), nil, nil, "", nil,
		func(text string) { texts = append(texts, text) },
	)
	require.NoError(t, err)
	assert.Equal(t, []string{"A", "AB"}, texts)
}

func TestStreamParallelCallsAndEmptyTerminalOutput(t *testing.T) {
	provider := newTestProvider(t, events(
		`{"type":"response.output_item.added","output_index":1,
		 "item":{"type":"function_call","name":"second","call_id":"call_2"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{"}`,
		`{"type":"response.output_item.done","output_index":0,
		 "item":{"type":"function_call","call_id":"call_1","name":"first","arguments":"{}"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"}"}`,
		`{"type":"response.function_call_arguments.done","output_index":1}`,
		`{"type":"response.completed","response":{"status":"completed","output":[]}}`,
	))

	out, err := provider.ChatStream(context.Background(), nil, nil, "", nil, nil)
	require.NoError(t, err)
	require.Len(t, out.ToolCalls, 2)
	assert.Equal(t, "call_1", out.ToolCalls[0].ID)
	assert.Equal(t, "call_2", out.ToolCalls[1].ID)
	assert.Equal(t, "tool_calls", out.FinishReason)
}

func TestStreamFailuresAndIncomplete(t *testing.T) {
	for _, tc := range []struct {
		event string
		want  string
	}{
		{"[DONE]", "terminal"},
		{`{"type":"response.output_text.done","text":"partial"}`, "terminal"},
		{`{"type":"response.failed","response":{"error":` +
			`{"code":"server_error","message":"oops"}}}`, "oops"},
		{`{"type":"error","message":"bad request"}`, "bad request"},
		{
			`{"type":"response.completed","response":{"output":[
			{"type":"function_call","name":"f","call_id":"c","arguments":"{"}]}}`,
			"invalid function arguments",
		},
		{"{", "decoding event"},
	} {
		provider := newTestProvider(t, events(
			`{"type":"response.output_text.delta","delta":"partial"}`, tc.event,
		))
		_, err := provider.ChatStream(context.Background(), nil, nil, "", nil, nil)
		require.ErrorContains(t, err, tc.want)
	}

	provider := newTestProvider(t, events(
		`{"type":"response.output_text.delta","delta":"partial"}`,
		`{"type":"response.incomplete","response":{
			"incomplete_details":{"reason":"max_output_tokens"},
			"output":[{"type":"function_call","name":"f","call_id":"c","arguments":"{"}]}}`,
	))
	out, err := provider.ChatStream(context.Background(), nil, nil, "", nil, nil)
	require.NoError(t, err)
	assert.Empty(t, out.ToolCalls, "an interrupted tool call must not run")
	assert.Equal(t, "length", out.FinishReason)
	assert.Equal(t, "partial", out.Content)
}

func TestHTTPErrorCancellationAndRedirect(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusTemporaryRedirect} {
		provider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/other")
			http.Error(w, "failure", code)
		})
		_, err := provider.Chat(context.Background(), nil, nil, "", nil)

		var httpErr *common.HTTPError
		require.ErrorAs(t, err, &httpErr)
		assert.Equal(t, code, httpErr.StatusCode)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = provider.Chat(ctx, nil, nil, "", nil)
		assert.True(t, errors.Is(err, context.Canceled))
	}
}

func TestRestrictedClientAndWrongProtocol(t *testing.T) {
	provider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":"client_not_allowed","message":"test-key"}}`,
			http.StatusForbidden)
	})
	_, err := provider.Chat(context.Background(), nil, nil, "", nil)

	var httpErr *common.HTTPError
	require.ErrorAs(t, err, &httpErr)
	assert.Equal(t, http.StatusForbidden, httpErr.StatusCode)
	assert.ErrorContains(t, err, "client_not_allowed")
	assert.NotContains(t, err.Error(), "test-key")

	wrong := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"chat completions"}}]}`)
	})
	_, err = wrong.Chat(context.Background(), nil, nil, "", nil)
	require.ErrorContains(t, err, "check the protocol")
}

func TestJSONFallbackRefusalAndOptions(t *testing.T) {
	provider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "text/event-stream", r.Header.Get("Accept"))

		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, true, body["stream"])
		assert.Equal(t, "test-model", body["model"])
		assert.Equal(t, 0.25, body["temperature"])

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"completed","output":[
			{"type":"message","content":[{"type":"refusal","refusal":"declined"}]}]}`)
	})

	var result strings.Builder
	out, err := provider.ChatStream(
		context.Background(), nil, nil, "", map[string]any{"temperature": 0.25},
		func(value string) { result.WriteString(value) },
	)
	require.NoError(t, err)
	assert.Equal(t, "declined", result.String())
	assert.Equal(t, "declined", out.Content)
}

func TestErrorMessagesRedactKey(t *testing.T) {
	stream := newTestProvider(t, events(
		`{"type":"response.output_text.delta","delta":"partial"}`,
		`{"type":"error","code":"bad_key","message":"upstream rejected test-key"}`,
	))
	_, err := stream.ChatStream(context.Background(), nil, nil, "", nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "upstream rejected")
	assert.NotContains(t, err.Error(), "test-key")

	jsonProvider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"error":{"code":"bad_key","message":"rejected test-key"}}`)
	})
	_, err = jsonProvider.Chat(context.Background(), nil, nil, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad_key")
	assert.NotContains(t, err.Error(), "test-key")
}
