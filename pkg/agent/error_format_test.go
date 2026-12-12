package agent

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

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
		t.Fatalf("formatted error missing original error: %q", got)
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
	)

	got := formatProcessingError(err)
	for _, want := range []string{
		"⚠️ 模型「jackod-9b-coder-q8」连不上",
		"10.172.80.114:8082",
		"连接超时",
		"/list models",
		"/switch model to <名称>",
		"会保存为默认，重启后仍生效",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatted error missing %q: %q", want, got)
		}
	}
	if strings.Contains(got, "Error processing message") {
		t.Fatalf("connectivity error should not use generic English format: %q", got)
	}
}

func TestFormatProcessingError_ServerErrorStaysEnglish(t *testing.T) {
	err := wrapLLMCallError(
		&common.HTTPError{StatusCode: 503, BodyPreview: "unavailable"},
		"jackod-9b-coder-q8",
		"10.172.80.114:8082",
	)

	got := formatProcessingError(err)
	if !strings.Contains(got, "Error processing message") {
		t.Fatalf("non-connectivity error should keep generic format: %q", got)
	}
	if strings.Contains(got, "模型「") {
		t.Fatalf("non-connectivity error should not use offline hint: %q", got)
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
