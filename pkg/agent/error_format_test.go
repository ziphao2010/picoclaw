package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/providers/common"
)

type offlineTimeoutError struct{}

func (offlineTimeoutError) Error() string   { return "i/o timeout" }
func (offlineTimeoutError) Timeout() bool   { return true }
func (offlineTimeoutError) Temporary() bool { return true }

func offlineDialError(inner error) error {
	return fmt.Errorf("failed to send request: %w", &net.OpError{
		Op:   "dial",
		Net:  "tcp",
		Addr: &net.TCPAddr{IP: net.IPv4(10, 172, 80, 114), Port: 8082},
		Err:  inner,
	})
}

func TestFormatProcessingError_InvalidAPIKey(t *testing.T) {
	err := errors.New(
		`LLM call failed after retries: API request failed: Status: 401 Body: {"error":{"message":"Incorrect API key provided"}}`,
	)

	got := formatProcessingError(err)
	if !strings.Contains(got, "API key appears to be invalid") {
		t.Fatalf("formatted error missing friendly API key hint: %q", got)
	}
	if !strings.Contains(got, "Original error:") {
		t.Fatalf("formatted error missing original error label: %q", got)
	}
	if !strings.Contains(got, err.Error()) {
		t.Fatalf("formatted error missing original error: %q", got)
	}
}

func TestFormatProcessingError_GenericAuthHTTPError(t *testing.T) {
	err := &common.HTTPError{
		StatusCode:  401,
		BodyPreview: `{"error":"unauthorized"}`,
		ContentType: "application/json",
		APIBase:     "https://api.example.com",
	}

	got := formatProcessingError(err)
	if !strings.Contains(got, "check the API key, token, OAuth login, or provider permissions") {
		t.Fatalf("formatted error missing generic auth hint: %q", got)
	}
	if !strings.Contains(got, "Original error:") {
		t.Fatalf("formatted error missing original error label: %q", got)
	}
}

func TestFormatProcessingError_NonAuth(t *testing.T) {
	err := errors.New("connection reset by peer")
	got := formatProcessingError(err)
	want := "Error processing message: connection reset by peer"
	if got != want {
		t.Fatalf("formatted error = %q, want %q", got, want)
	}
}

func TestFormatProcessingError_ConnectivityUsesChineseHint(t *testing.T) {
	err := wrapLLMCallError(
		offlineDialError(offlineTimeoutError{}),
		"jackod-9b-coder-q8",
		"10.172.80.114:8082",
		nil,
	)

	got := formatProcessingError(err)
	for _, want := range []string{
		"⚠️ 模型「jackod-9b-coder-q8」连不上",
		"10.172.80.114:8082",
		"连接超时",
		"当前没有其它已配置的模型可切换（可用 /list models 查看）",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatted error missing %q: %q", want, got)
		}
	}
	if strings.Contains(got, "Error processing message") {
		t.Fatalf("connectivity error should not use generic English format: %q", got)
	}
}

func TestFormatProcessingError_ServerErrorUsesChineseTimeoutHint(t *testing.T) {
	err := wrapLLMCallError(
		&common.HTTPError{StatusCode: 503, BodyPreview: "unavailable"},
		"jackod-9b-coder-q8",
		"10.172.80.114:8082",
		[]string{"go-glm"},
	)

	got := formatProcessingError(err)
	want := "⚠️ 模型「jackod-9b-coder-q8」暂时不可用：请求超时。\n" +
		"可切换的模型：go-glm\n" +
		"发送 /switch model to go-glm 即可切换"
	if got != want {
		t.Fatalf("formatted error = %q, want %q", got, want)
	}
}

func TestFormatProcessingError_ModelUnavailableCategories(t *testing.T) {
	alternatives := []string{"alpha", "beta"}
	switchLines := strings.Join([]string{
		"可切换的模型：alpha、beta",
		"发送 /switch model to <名称> 即可切换",
	}, "\n")

	formatBody := `{"error":{"message":"Invalid value: 'temperature' expected number but got string; ` +
		`field 'tools[0].function.parameters.additionalProperties' must be a boolean; ` +
		`field 'response_format.json_schema.name' must match pattern ^[a-zA-Z0-9_-]+$; ` +
		`request id 9f8e7d6c5b4a3210"}}`

	tests := []struct {
		name          string
		err           error
		endpoint      string
		wantFirstLine string
	}{
		{
			name:          "connectivity",
			err:           offlineDialError(offlineTimeoutError{}),
			endpoint:      "10.172.80.114:8082",
			wantFirstLine: "⚠️ 模型「test-model」连不上（10.172.80.114:8082：连接超时），当前网络可能访问不到它。",
		},
		{
			name:          "auth",
			err:           &common.HTTPError{StatusCode: 401, BodyPreview: `{"error":"Incorrect API key provided"}`},
			wantFirstLine: "⚠️ 模型「test-model」暂时不可用：鉴权失败（API key 无效或已过期）。",
		},
		{
			name:          "billing",
			err:           &common.HTTPError{StatusCode: 402, BodyPreview: `{"error":"payment required"}`},
			wantFirstLine: "⚠️ 模型「test-model」暂时不可用：额度或余额已用完。",
		},
		{
			name:          "rate limit",
			err:           &common.HTTPError{StatusCode: 429, BodyPreview: `{"error":"rate limit exceeded"}`},
			wantFirstLine: "⚠️ 模型「test-model」暂时不可用：请求过于频繁，或额度窗口已用完。",
		},
		{
			name:          "timeout",
			err:           &common.HTTPError{StatusCode: 503, BodyPreview: "service unavailable"},
			wantFirstLine: "⚠️ 模型「test-model」暂时不可用：请求超时。",
		},
		{
			name: "overloaded",
			err: &providers.FailoverError{
				Reason:  providers.FailoverOverloaded,
				Wrapped: errors.New("overloaded_error"),
			},
			wantFirstLine: "⚠️ 模型「test-model」暂时不可用：服务端过载或暂不可用。",
		},
		{
			name:          "context overflow",
			err:           errors.New("provider: maximum context length is 8192 tokens"),
			wantFirstLine: "⚠️ 模型「test-model」暂时不可用：对话内容超出该模型上限。",
		},
		{
			name:          "format",
			err:           &common.HTTPError{StatusCode: 400, BodyPreview: "{\n  \"error\": " + formatBody + "\n}"},
			wantFirstLine: "⚠️ 模型「test-model」暂时不可用：请求被拒绝（参数或格式不被接受）。",
		},
		{
			name:          "unknown",
			err:           errors.New("mysterious upstream failure"),
			wantFirstLine: "⚠️ 模型「test-model」暂时不可用：调用失败。",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wrapped := wrapLLMCallError(tt.err, "test-model", tt.endpoint, alternatives)
			got := formatProcessingError(wrapped)
			wantPrefix := tt.wantFirstLine + "\n" + switchLines

			switch tt.name {
			case "format":
				if !strings.HasPrefix(got, wantPrefix+"\n错误详情：") {
					t.Fatalf("formatted error missing detail line: %q", got)
				}
				summary := strings.TrimPrefix(got, wantPrefix+"\n错误详情：")
				if strings.ContainsAny(summary, "\r\n") {
					t.Fatalf("summary must be a single line: %q", summary)
				}
				if strings.Contains(summary, "  ") {
					t.Fatalf("summary whitespace was not collapsed: %q", summary)
				}
				if strings.Contains(summary, "LLM call failed after retries:") {
					t.Fatalf("summary kept the retry prefix: %q", summary)
				}
				if !strings.HasPrefix(summary, "API request failed: Status: 400 Body: {") {
					t.Fatalf("summary should start with the original error text: %q", summary)
				}
				if utf8.RuneCountInString(summary) != 121 || !strings.HasSuffix(summary, "…") {
					t.Fatalf("summary should be truncated to 120 chars plus an ellipsis: %q (%d runes)",
						summary, utf8.RuneCountInString(summary))
				}
			case "unknown":
				want := wantPrefix + "\n错误详情：mysterious upstream failure"
				if got != want {
					t.Fatalf("formatted error = %q, want %q", got, want)
				}
			default:
				if got != wantPrefix {
					t.Fatalf("formatted error = %q, want %q", got, wantPrefix)
				}
			}

			if tt.name == "auth" && strings.Contains(got, "Authentication failed") {
				t.Fatalf("model auth failures must not use the English auth hint: %q", got)
			}
		})
	}
}

func TestFormatProcessingError_SwitchableModelLines(t *testing.T) {
	const firstLine = "⚠️ 模型「test-model」暂时不可用：鉴权失败（API key 无效或已过期）。"
	tests := []struct {
		name         string
		alternatives []string
		want         string
	}{
		{
			name:         "no alternatives",
			alternatives: nil,
			want:         firstLine + "\n当前没有其它已配置的模型可切换（可用 /list models 查看）",
		},
		{
			name:         "single alternative",
			alternatives: []string{"alpha"},
			want:         firstLine + "\n可切换的模型：alpha\n发送 /switch model to alpha 即可切换",
		},
		{
			name:         "multiple alternatives",
			alternatives: []string{"alpha", "beta"},
			want:         firstLine + "\n可切换的模型：alpha、beta\n发送 /switch model to <名称> 即可切换",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := wrapLLMCallError(&common.HTTPError{StatusCode: 401}, "test-model", "", tt.alternatives)
			if got := formatProcessingError(err); got != tt.want {
				t.Fatalf("formatted error = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSingleLineErrorSummary(t *testing.T) {
	got := singleLineErrorSummary(errors.New("LLM call failed after retries: first line\n\nsecond\tline"))
	if want := "first line second line"; got != want {
		t.Fatalf("singleLineErrorSummary() = %q, want %q", got, want)
	}

	if got := singleLineErrorSummary(nil); got != "" {
		t.Fatalf("singleLineErrorSummary(nil) = %q, want empty", got)
	}

	long := strings.Repeat("错", 130)
	got = singleLineErrorSummary(errors.New(long))
	if utf8.RuneCountInString(got) != 121 || !strings.HasSuffix(got, "…") {
		t.Fatalf("long summary = %q (%d runes), want 120 runes plus ellipsis", got, utf8.RuneCountInString(got))
	}
}

func TestConfiguredModelAliases(t *testing.T) {
	cfg := &config.Config{
		ModelList: []*config.ModelConfig{
			{ModelName: "beta"},
			nil,
			{ModelName: "alpha"},
			{ModelName: "beta"},
			{ModelName: ""},
		},
	}

	got := configuredModelAliases(cfg)
	want := []string{"beta", "alpha"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("configuredModelAliases() = %v, want %v", got, want)
	}

	if got := configuredModelAliases(nil); got != nil {
		t.Fatalf("configuredModelAliases(nil) = %v, want nil", got)
	}
}

func TestSwitchableModelAliases(t *testing.T) {
	cfg := &config.Config{
		ModelList: []*config.ModelConfig{
			{ModelName: "beta"},
			{ModelName: "alpha"},
			{ModelName: "gamma"},
			{ModelName: "alpha"},
		},
	}

	tests := []struct {
		name    string
		current string
		want    []string
	}{
		{name: "excludes current in order", current: "alpha", want: []string{"beta", "gamma"}},
		{name: "keeps everything when current unknown", current: "missing", want: []string{"beta", "alpha", "gamma"}},
		{name: "no current configured", current: "", want: []string{"beta", "alpha", "gamma"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := switchableModelAliases(cfg, tt.current)
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("switchableModelAliases() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCallLLM_ConnectivityErrorListsSwitchableModels(t *testing.T) {
	al, agent, cleanup := newTurnCoordTestLoop(t, &connectivityErrorProvider{})
	defer cleanup()

	cfg := al.GetConfig()
	cfg.ModelList = []*config.ModelConfig{
		{ModelName: "test-model", Model: "test-model"},
		{ModelName: "alpha", Model: "alpha"},
		{ModelName: "beta", Model: "beta"},
	}

	pipeline := NewPipeline(al)
	ts := newTurnState(agent, makeTestProcessOpts("test-switchable-models"), turnEventScope{
		turnID:  "turn-1",
		context: newTurnContext(nil, nil, nil),
	})
	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		t.Fatalf("SetupTurn failed: %v", err)
	}

	_, err = pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1)
	if err == nil {
		t.Fatal("expected connectivity error")
	}

	got := formatProcessingError(err)
	for _, want := range []string{
		"模型「test-model」连不上",
		"可切换的模型：alpha、beta",
		"发送 /switch model to <名称> 即可切换",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("offline hint missing %q: %q", want, got)
		}
	}
}

func TestConnectivityFailureReason(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"dial timeout", offlineDialError(offlineTimeoutError{}), "连接超时"},
		{
			"connection refused",
			offlineDialError(&os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}),
			"连接被拒绝",
		},
		{
			"host unreachable",
			offlineDialError(&os.SyscallError{Syscall: "connect", Err: syscall.EHOSTUNREACH}),
			"网络不可达",
		},
		{
			"dns failure",
			&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "home.example"}},
			"域名解析失败",
		},
		{
			"fallback exhausted uses last attempt",
			&providers.FallbackExhaustedError{Attempts: []providers.FallbackAttempt{
				{Skipped: true, Error: errors.New("cooldown")},
				{Error: offlineDialError(offlineTimeoutError{})},
			}},
			"连接超时",
		},
		{"unknown", errors.New("socket went sideways"), "网络错误"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := connectivityFailureReason(tt.err); got != tt.want {
				t.Fatalf("connectivityFailureReason() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestModelEndpointHostPort(t *testing.T) {
	tests := []struct {
		name    string
		apiBase string
		want    string
	}{
		{"explicit port", "http://10.172.80.114:8082/v1", "10.172.80.114:8082"},
		{"http default port", "http://llama.local/v1", "llama.local:80"},
		{"https default port", "https://api.example.com/v1", "api.example.com:443"},
		{"trailing slash", "https://api.example.com/", "api.example.com:443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.ModelConfig{APIBase: tt.apiBase}
			if got := modelEndpointHostPort(cfg); got != tt.want {
				t.Fatalf("modelEndpointHostPort() = %q, want %q", got, tt.want)
			}
		})
	}

	if got := modelEndpointHostPort(nil); got != "" {
		t.Fatalf("modelEndpointHostPort(nil) = %q, want empty", got)
	}
}
