package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
)

func TestResponsesModelConfiguration(t *testing.T) {
	m := &config.ModelConfig{
		Provider:  "openai-responses",
		ModelName: "astra",
		Model:     "gpt-6.3-astra",
	}
	if hasModelConfiguration(m) {
		t.Fatal("a missing API key at the default endpoint must be unconfigured")
	}

	m.SetAPIKey("test-key")
	if !hasModelConfiguration(m) {
		t.Fatal("expected a valid API key configuration")
	}
	if err := validateIncomingModelConfig(m, nil); err != nil {
		t.Fatalf("validate: %v", err)
	}

	for _, authMethod := range []string{"oauth", "token"} {
		m.AuthMethod = authMethod
		if hasModelConfiguration(m) {
			t.Fatalf("%s must not count as configured", authMethod)
		}
		if err := validateIncomingModelConfig(m, nil); err == nil {
			t.Fatalf("%s must be rejected", authMethod)
		}
	}

	for _, entry := range providers.ModelProviderOptions() {
		if entry.ID != "openai-responses" {
			continue
		}
		if !entry.AuthMethodLocked || entry.DefaultAuthMethod != "" {
			t.Fatal("the provider must be locked to API key authentication")
		}
		if !entry.SupportsFetch || !entry.CreateAllowed || !entry.DefaultModelAllowed {
			t.Fatal("the provider must be creatable and list models")
		}
		return
	}
	t.Fatal("the Responses provider is missing from the model catalog")
}

func responsesModel(t *testing.T, server *httptest.Server, key string) *config.ModelConfig {
	t.Helper()

	m := &config.ModelConfig{
		Provider:  "openai-responses",
		ModelName: "astra",
		Model:     "gpt-6.3-astra",
		APIBase:   server.URL + "/v1",
	}
	if key != "" {
		m.SetAPIKey(key)
	}
	return m
}

func runGenerationCheck(t *testing.T, server *httptest.Server, provider string, wantStatus int) map[string]any {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"provider":          provider,
		"model":             "gpt-6.3-astra",
		"api_base":          server.URL + "/v1",
		"api_key":           "secret-key",
		"verify_generation": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/models/test-inline", strings.NewReader(string(body)))
	new(Handler).handleTestInlineModel(recorder, req)
	if recorder.Code != wantStatus || recorder.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("expected JSON with status %d, got %d: %s", wantStatus, recorder.Code, recorder.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func TestInlineGenerationRejectsOtherProtocols(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("generation verification should only be sent to Responses endpoints")
	}))
	defer server.Close()

	out := runGenerationCheck(t, server, "openai", http.StatusBadRequest)
	if out["success"] != false || out["error"] == nil {
		t.Fatalf("unexpected result: %#v", out)
	}
}

func TestVerifyResponsesGenerationSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			t.Errorf("path = %q, want /v1/responses", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret-key" {
			t.Errorf("authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message",`+
			`"content":[{"type":"output_text","text":"OK"}]}]}`)
	}))
	defer server.Close()

	out := runGenerationCheck(t, server, "openai-responses", http.StatusOK)
	if out["success"] != true || out["status"] != modelStatusAvailable {
		t.Fatalf("unexpected result: %#v", out)
	}
	if _, ok := out["error"]; ok {
		t.Fatalf("unexpected error field: %#v", out)
	}
}

func TestVerifyResponsesGenerationReportsRestriction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":{"code":"client_not_allowed",`+
			`"message":"secret-key"}}`)
	}))
	defer server.Close()

	out := runGenerationCheck(t, server, "openai-responses", http.StatusOK)
	if out["success"] != false || out["status"] != modelStatusUnreachable {
		t.Fatalf("unexpected result: %#v", out)
	}

	detail, _ := out["error"].(string)
	if !strings.Contains(detail, "client_not_allowed") || !strings.Contains(detail, "PicoClaw") {
		t.Fatalf("error should explain the restriction: %q", detail)
	}
	if strings.Contains(detail, "secret-key") {
		t.Fatalf("error leaked the credential: %q", detail)
	}
}

func TestVerifyResponsesGenerationRejectsOAuth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a network call must not happen for stored credentials")
	}))
	defer server.Close()

	m := responsesModel(t, server, "secret-key")
	m.AuthMethod = "oauth"

	recorder := httptest.NewRecorder()
	verifyResponsesGeneration(
		recorder,
		httptest.NewRequest(http.MethodPost, "/api/models/test-inline", nil),
		m,
	)

	var out map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	detail, _ := out["error"].(string)
	if out["success"] != false || !strings.Contains(detail, "API key") {
		t.Fatalf("unexpected result: %#v", out)
	}
}

func TestInlineProbeForwardsCustomHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("X-Gateway-Token"); got != "abc" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if got := r.Header.Get("User-Agent"); got != "PicoClaw-UA-Test/1.0" {
			http.Error(w, "bad user agent", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"gpt-6.3-astra"}]}`)
	}))
	defer server.Close()

	body, err := json.Marshal(map[string]any{
		"provider":       "openai-responses",
		"model":          "gpt-6.3-astra",
		"api_base":       server.URL + "/v1",
		"api_key":        "secret-key",
		"user_agent":     "PicoClaw-UA-Test/1.0",
		"custom_headers": map[string]string{"X-Gateway-Token": "abc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/models/test-inline", strings.NewReader(string(body)))
	new(Handler).handleTestInlineModel(recorder, req)
	var out map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["success"] != true {
		t.Fatalf("probe should send configured custom headers: %#v", out)
	}
}

func TestInlineGenerationForwardsCustomHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("X-Gateway-Token"); got != "abc" {
			t.Errorf("custom header = %q, want abc", got)
		}
		if got := r.Header.Get("User-Agent"); got != "PicoClaw-UA-Test/1.0" {
			t.Errorf("user agent = %q, want PicoClaw-UA-Test/1.0", got)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message",`+
			`"content":[{"type":"output_text","text":"OK"}]}]}`)
	}))
	defer server.Close()

	body, err := json.Marshal(map[string]any{
		"provider":          "openai-responses",
		"model":             "gpt-6.3-astra",
		"api_base":          server.URL + "/v1",
		"api_key":           "secret-key",
		"user_agent":        "PicoClaw-UA-Test/1.0",
		"custom_headers":    map[string]string{"X-Gateway-Token": "abc"},
		"verify_generation": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/models/test-inline", strings.NewReader(string(body)))
	new(Handler).handleTestInlineModel(recorder, req)
	var out map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["success"] != true {
		t.Fatalf("generation check should forward configured custom headers: %#v", out)
	}
}
