package agent

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"syscall"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
)

// modelUnreachableError carries the model identity and endpoint alongside a
// connectivity failure so the user-facing reply can name them without parsing
// the provider error string.
type modelUnreachableError struct {
	Model    string
	Endpoint string
	Err      error
}

func (e *modelUnreachableError) Error() string { return e.Err.Error() }

func (e *modelUnreachableError) Unwrap() error { return e.Err }

// wrapLLMCallError keeps the upstream "LLM call failed after retries" message
// and, for connectivity failures, tags the error with the model and endpoint.
func wrapLLMCallError(err error, modelName, endpoint string) error {
	wrapped := fmt.Errorf("LLM call failed after retries: %w", err)
	if !providers.IsConnectivityError(err) {
		return wrapped
	}
	return &modelUnreachableError{
		Model:    strings.TrimSpace(modelName),
		Endpoint: strings.TrimSpace(endpoint),
		Err:      wrapped,
	}
}

// modelEndpointHostPort formats a model's API base as host:port, defaulting the
// port from the URL scheme when it is omitted.
func modelEndpointHostPort(modelCfg *config.ModelConfig) string {
	apiBase := strings.TrimSpace(providers.ResolveAPIBase(modelCfg))
	if apiBase == "" {
		return ""
	}
	parsed, err := url.Parse(apiBase)
	if err != nil || parsed.Host == "" {
		return apiBase
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		switch strings.ToLower(parsed.Scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	if port == "" {
		return parsed.Host
	}
	return net.JoinHostPort(host, port)
}

func formatProcessingError(err error) string {
	if err == nil {
		return ""
	}

	if kind, ok := providers.ClassifyAuthError(err); ok {
		return fmt.Sprintf(
			"Error processing message: %s\n\nOriginal error:\n%s",
			authErrorFriendlyMessage(kind),
			err.Error(),
		)
	}

	var unreachable *modelUnreachableError
	if errors.As(err, &unreachable) {
		return formatModelUnreachableError(unreachable)
	}

	return fmt.Sprintf("Error processing message: %v", err)
}

func formatModelUnreachableError(err *modelUnreachableError) string {
	modelName := strings.TrimSpace(err.Model)
	if modelName == "" {
		modelName = "当前模型"
	}
	endpoint := strings.TrimSpace(err.Endpoint)
	if endpoint == "" {
		endpoint = "端点未知"
	}

	return fmt.Sprintf(
		"⚠️ 模型「%s」连不上（%s：%s），当前网络可能访问不到它。\n"+
			"可用指令：\n"+
			"/list models —— 查看已配置的模型\n"+
			"/switch model to <名称> —— 切换到其他模型（会保存为默认，重启后仍生效）",
		modelName,
		endpoint,
		connectivityFailureReason(err.Err),
	)
}

// connectivityFailureReason maps a connectivity error chain to a short Chinese
// reason. Dial-stage details take priority over generic timeout markers.
func connectivityFailureReason(err error) string {
	if err == nil {
		return "网络错误"
	}

	var exhausted *providers.FallbackExhaustedError
	if errors.As(err, &exhausted) && exhausted != nil {
		for i := len(exhausted.Attempts) - 1; i >= 0; i-- {
			attempt := exhausted.Attempts[i]
			if attempt.Skipped || attempt.Error == nil {
				continue
			}
			return connectivityFailureReason(attempt.Error)
		}
		return "网络错误"
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "域名解析失败"
	}

	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		switch {
		case opErr.Timeout():
			return "连接超时"
		case errors.Is(opErr.Err, syscall.ECONNREFUSED):
			return "连接被拒绝"
		case errors.Is(opErr.Err, syscall.EHOSTUNREACH),
			errors.Is(opErr.Err, syscall.ENETUNREACH),
			errors.Is(opErr.Err, syscall.ENETDOWN):
			return "网络不可达"
		}
	}

	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "连接被拒绝"
	case errors.Is(err, syscall.EHOSTUNREACH),
		errors.Is(err, syscall.ENETUNREACH),
		errors.Is(err, syscall.ENETDOWN):
		return "网络不可达"
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "连接超时"
	}
	return "网络错误"
}

func authErrorFriendlyMessage(kind providers.AuthErrorKind) string {
	switch kind {
	case providers.AuthErrorInvalidAPIKey:
		return "Authentication failed: the API key appears to be invalid. Check the API key configured for this model or provider."
	case providers.AuthErrorMissingAPIKey:
		return "Authentication failed: no API key is configured for this model or provider. Add an API key in the model settings or config."
	case providers.AuthErrorExpiredToken:
		return "Authentication failed: the saved login or token appears to be expired. Re-authenticate the provider."
	default:
		return "Authentication failed: check the API key, token, OAuth login, or provider permissions for this model."
	}
}
