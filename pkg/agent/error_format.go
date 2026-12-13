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

// modelUnavailableError carries the model identity, failure category and the
// other configured models alongside a failed LLM call so the user-facing reply
// can name them without parsing the provider error string.
type modelUnavailableError struct {
	Model        string
	Endpoint     string
	Category     providers.FailoverReason
	Reason       string
	Alternatives []string
	Err          error
}

// modelUnreachableError is a compatibility alias for the connectivity-specific
// name this error used before it covered every failure category.
type modelUnreachableError = modelUnavailableError

func (e *modelUnavailableError) Error() string { return e.Err.Error() }

func (e *modelUnavailableError) Unwrap() error { return e.Err }

// wrapLLMCallError keeps the upstream "LLM call failed after retries" message
// and tags the error with the model, endpoint, failure category and the other
// configured models the user can switch to.
func wrapLLMCallError(err error, modelName, endpoint string, alternatives []string) error {
	wrapped := fmt.Errorf("LLM call failed after retries: %w", err)
	category := classifyModelFailure(err)
	return &modelUnavailableError{
		Model:        strings.TrimSpace(modelName),
		Endpoint:     strings.TrimSpace(endpoint),
		Category:     category,
		Reason:       modelFailureReason(category),
		Alternatives: append([]string(nil), alternatives...),
		Err:          wrapped,
	}
}

// classifyModelFailure maps an LLM call error to a failure category. Dial-stage
// connectivity failures keep their dedicated wording; everything else goes
// through the provider classifier.
func classifyModelFailure(err error) providers.FailoverReason {
	if providers.IsConnectivityError(err) {
		return providers.FailoverNetwork
	}
	failover := providers.ClassifyError(err, "", "")
	if failover == nil {
		return providers.FailoverUnknown
	}
	switch failover.Reason {
	case providers.FailoverAuth,
		providers.FailoverBilling,
		providers.FailoverRateLimit,
		providers.FailoverTimeout,
		providers.FailoverOverloaded,
		providers.FailoverFormat,
		providers.FailoverContextOverflow,
		providers.FailoverNetwork:
		return failover.Reason
	}
	return providers.FailoverUnknown
}

// modelFailureReason returns the short Chinese reason shown to the user for a
// failure category. Connectivity failures only carry "连不上" here because the
// endpoint and underlying cause are composed in formatModelUnavailableError.
func modelFailureReason(category providers.FailoverReason) string {
	switch category {
	case providers.FailoverNetwork:
		return "连不上"
	case providers.FailoverAuth:
		return "鉴权失败（API key 无效或已过期）"
	case providers.FailoverBilling:
		return "额度或余额已用完"
	case providers.FailoverRateLimit:
		return "请求过于频繁，或额度窗口已用完"
	case providers.FailoverTimeout:
		return "请求超时"
	case providers.FailoverOverloaded:
		return "服务端过载或暂不可用"
	case providers.FailoverFormat:
		return "请求被拒绝（参数或格式不被接受）"
	case providers.FailoverContextOverflow:
		return "对话内容超出该模型上限"
	default:
		return "调用失败"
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

	// LLM failures are already described in Chinese with switch hints. Check
	// them before the generic auth classifier so provider 401s do not fall
	// back to the English auth hint.
	var unavailable *modelUnavailableError
	if errors.As(err, &unavailable) {
		return formatModelUnavailableError(unavailable)
	}

	if kind, ok := providers.ClassifyAuthError(err); ok {
		return fmt.Sprintf(
			"Error processing message: %s\n\nOriginal error:\n%s",
			authErrorFriendlyMessage(kind),
			err.Error(),
		)
	}

	return fmt.Sprintf("Error processing message: %v", err)
}

func formatModelUnavailableError(err *modelUnavailableError) string {
	modelName := strings.TrimSpace(err.Model)
	if modelName == "" {
		modelName = "当前模型"
	}

	var b strings.Builder
	if err.Category == providers.FailoverNetwork {
		endpoint := strings.TrimSpace(err.Endpoint)
		if endpoint == "" {
			endpoint = "端点未知"
		}
		fmt.Fprintf(
			&b,
			"⚠️ 模型「%s」连不上（%s：%s），当前网络可能访问不到它。\n",
			modelName,
			endpoint,
			connectivityFailureReason(err.Err),
		)
	} else {
		reason := strings.TrimSpace(err.Reason)
		if reason == "" {
			reason = modelFailureReason(err.Category)
		}
		fmt.Fprintf(&b, "⚠️ 模型「%s」暂时不可用：%s。\n", modelName, reason)
	}

	b.WriteString(formatSwitchableModelsHint(err.Alternatives))

	if err.Category == providers.FailoverFormat || err.Category == providers.FailoverUnknown {
		if summary := singleLineErrorSummary(err.Err); summary != "" {
			b.WriteString("\n错误详情：")
			b.WriteString(summary)
		}
	}
	return b.String()
}

// formatSwitchableModelsHint lists the other configured models and the command
// that switches to them.
func formatSwitchableModelsHint(alternatives []string) string {
	names := make([]string, 0, len(alternatives))
	for _, name := range alternatives {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}

	switch len(names) {
	case 0:
		return "当前没有其它已配置的模型可切换（可用 /list models 查看）"
	case 1:
		return fmt.Sprintf(
			"可切换的模型：%s\n发送 /switch model to %s 即可切换",
			names[0],
			names[0],
		)
	default:
		return fmt.Sprintf(
			"可切换的模型：%s\n发送 /switch model to <名称> 即可切换",
			strings.Join(names, "、"),
		)
	}
}

// modelErrorSummaryLimit bounds the raw error excerpt shown for format and
// unknown failures so a provider JSON body never floods the chat.
const modelErrorSummaryLimit = 120

// singleLineErrorSummary compresses an error into one short line: whitespace
// runs collapse to single spaces, the retry wrapper prefix is dropped, and the
// text is truncated to modelErrorSummaryLimit runes.
func singleLineErrorSummary(err error) string {
	if err == nil {
		return ""
	}
	text := strings.Join(strings.Fields(err.Error()), " ")
	text = strings.TrimSpace(strings.TrimPrefix(text, "LLM call failed after retries:"))
	text = strings.TrimSpace(text)

	runes := []rune(text)
	if len(runes) > modelErrorSummaryLimit {
		return string(runes[:modelErrorSummaryLimit]) + "…"
	}
	return text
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
