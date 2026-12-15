// Package openai_responses implements the API-key based OpenAI Responses protocol.
package openai_responses

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/responses"

	"github.com/sipeed/picoclaw/pkg/providers/common"
	orc "github.com/sipeed/picoclaw/pkg/providers/openai_responses_common"
	"github.com/sipeed/picoclaw/pkg/providers/protocoltypes"
)

// Config configures a Responses API provider.
type Config struct {
	APIKey         string
	APIBase        string
	Model          string
	Proxy          string
	UserAgent      string
	RequestTimeout int
	ExtraBody      map[string]any
	CustomHeaders  map[string]string
	SessionHeader  string
}

// Provider calls an OpenAI-compatible /responses endpoint with an API key.
type Provider struct {
	cfg      Config
	endpoint string
	client   *http.Client
	// native reports whether api_base is OpenAI's own API or Azure OpenAI.
	// Hosted tools and prompt caching are only sent to those endpoints,
	// because other gateways reject the extra request fields.
	native bool
}

// NewProvider validates the endpoint and builds a provider.
func NewProvider(cfg Config) (*Provider, error) {
	base, err := url.Parse(strings.TrimSpace(cfg.APIBase))
	if err != nil || base.Hostname() == "" {
		return nil, fmt.Errorf("openai-responses: invalid api_base")
	}
	if base.Scheme != "http" && base.Scheme != "https" {
		return nil, fmt.Errorf("openai-responses: api_base must use http or https")
	}
	if base.User != nil {
		return nil, fmt.Errorf("openai-responses: api_base must not include credentials")
	}
	if base.Fragment != "" {
		return nil, fmt.Errorf("openai-responses: api_base must not include a fragment")
	}

	if strings.HasSuffix(strings.TrimRight(base.Path, "/"), "/responses") {
		base.Path = strings.TrimRight(base.Path, "/")
	} else {
		base = base.JoinPath("responses")
	}

	client := common.NewHTTPClient(cfg.Proxy)
	if cfg.RequestTimeout > 0 {
		client.Timeout = time.Duration(cfg.RequestTimeout) * time.Second
	}
	// Bound the wait for headers even when streaming has no overall deadline.
	if tr, ok := client.Transport.(*http.Transport); ok && tr.ResponseHeaderTimeout == 0 {
		tr.ResponseHeaderTimeout = max(client.Timeout, common.DefaultStreamingReadIdleTimeout)
	}
	// Never forward the request body, credentials or custom headers to a redirect.
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	cfg.SessionHeader = strings.TrimSpace(cfg.SessionHeader)
	return &Provider{
		cfg:      cfg,
		endpoint: base.String(),
		client:   client,
		native:   isNativeEndpoint(cfg.APIBase),
	}, nil
}

// isNativeEndpoint reports whether api_base belongs to OpenAI or Azure OpenAI.
func isNativeEndpoint(apiBase string) bool {
	u, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.azure.com")
}

// GetDefaultModel returns the configured model identifier.
func (p *Provider) GetDefaultModel() string { return p.cfg.Model }

// SupportsThinking reports that reasoning effort is forwarded to the endpoint.
func (p *Provider) SupportsThinking() bool { return true }

// SupportsNativeSearch reports whether the endpoint accepts hosted web search.
func (p *Provider) SupportsNativeSearch() bool { return p.native }

// Chat sends one non-streaming request.
func (p *Provider) Chat(
	ctx context.Context,
	messages []protocoltypes.Message,
	tools []protocoltypes.ToolDefinition,
	model string,
	options map[string]any,
) (*protocoltypes.LLMResponse, error) {
	return p.request(ctx, messages, tools, model, options, false, nil)
}

// ChatStream sends a streaming request and reports the accumulated text.
func (p *Provider) ChatStream(
	ctx context.Context,
	messages []protocoltypes.Message,
	tools []protocoltypes.ToolDefinition,
	model string,
	options map[string]any,
	onChunk func(accumulated string),
) (*protocoltypes.LLMResponse, error) {
	last := ""
	return p.ChatStreamEvents(
		ctx, messages, tools, model, options,
		func(chunk protocoltypes.StreamChunk) {
			if onChunk != nil && chunk.Content != last {
				last = chunk.Content
				onChunk(last)
			}
		},
	)
}

// ChatStreamEvents sends a streaming request and reports text plus reasoning.
func (p *Provider) ChatStreamEvents(
	ctx context.Context,
	messages []protocoltypes.Message,
	tools []protocoltypes.ToolDefinition,
	model string,
	options map[string]any,
	onChunk func(protocoltypes.StreamChunk),
) (*protocoltypes.LLMResponse, error) {
	return p.request(ctx, messages, tools, model, options, true, onChunk)
}

// inputItems converts internal messages into Responses input items and keeps
// system text separately as instructions. Encrypted reasoning is replayed with
// its tool call and never as human-readable reasoning input.
func inputItems(messages []protocoltypes.Message) (responses.ResponseInputParam, string) {
	items := make(responses.ResponseInputParam, 0, len(messages))
	var instructions []string

	for _, msg := range messages {
		switch msg.Role {
		case "system", "developer":
			if msg.Content != "" {
				instructions = append(instructions, msg.Content)
			}
			continue
		case "assistant":
			for _, tc := range msg.ToolCalls {
				if tc.ExtraContent == nil {
					continue
				}
				for _, reasoning := range tc.ExtraContent.ResponsesReasoning {
					items = append(items, responses.ResponseInputItemUnionParam{
						OfReasoning: &responses.ResponseReasoningItemParam{
							ID:               reasoning.ID,
							EncryptedContent: openai.Opt(reasoning.EncryptedContent),
							Summary:          []responses.ResponseReasoningItemSummaryParam{},
						},
					})
				}
			}
		}

		part, _ := orc.TranslateMessages([]protocoltypes.Message{msg})
		items = append(items, part...)
	}

	return items, strings.Join(instructions, "\n\n")
}

func (p *Provider) requestBody(
	messages []protocoltypes.Message,
	tools []protocoltypes.ToolDefinition,
	model string,
	options map[string]any,
	stream bool,
) map[string]any {
	if model == "" {
		model = p.cfg.Model
	}
	input, instructions := inputItems(messages)

	body := map[string]any{"model": model, "input": input, "store": false}
	if instructions != "" {
		body["instructions"] = instructions
	}

	// Hosted tools are only sent to OpenAI and Azure. Other gateways reject
	// the extra tool type with a 400, so they keep the client-side tool.
	enableWebSearch := p.native && options["native_search"] == true
	if fns := orc.TranslateTools(tools, enableWebSearch); len(fns) > 0 {
		body["tools"] = fns
		// With store=false, tool continuations must carry their own reasoning items.
		body["include"] = []string{"reasoning.encrypted_content"}
	}

	if maxTokens, ok := common.AsInt(options["max_tokens"]); ok && maxTokens > 0 {
		body["max_output_tokens"] = maxTokens
	}
	// Prompt caching is an OpenAI-specific field that other gateways reject.
	if p.native {
		if cacheKey, ok := options["prompt_cache_key"].(string); ok && cacheKey != "" {
			body["prompt_cache_key"] = cacheKey
		}
	}

	reasoning := isReasoningModel(model)
	level := reasoningEffort(options)
	// Only reasoning models accept the reasoning field. Turning thinking off
	// omits the field entirely, because not every model accepts "none".
	if reasoning && level != "" {
		body["reasoning"] = map[string]string{"effort": level}
	}

	// The agent always sets a temperature, but reasoning models reject it.
	if temperature, ok := common.AsFloat(options["temperature"]); ok && !reasoning {
		body["temperature"] = temperature
	}

	maps.Copy(body, p.cfg.ExtraBody)
	body["stream"] = stream
	return body
}

// reasoningEffort converts a configured thinking level into a reasoning effort.
// Disabled or unknown levels return an empty string so the field is omitted.
func reasoningEffort(options map[string]any) string {
	level, _ := options["thinking_level"].(string)
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "minimal", "low", "medium", "high", "xhigh":
		return strings.ToLower(strings.TrimSpace(level))
	default:
		return ""
	}
}

// isReasoningModel reports whether the model accepts reasoning parameters.
// The identifier may carry a vendor prefix, so only the last segment is used.
func isReasoningModel(model string) bool {
	id := strings.ToLower(strings.TrimSpace(model))
	if index := strings.LastIndex(id, "/"); index >= 0 {
		id = id[index+1:]
	}
	for _, prefix := range []string{"gpt-5", "gpt-6", "o1", "o3", "o4"} {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

func (p *Provider) request(
	ctx context.Context,
	messages []protocoltypes.Message,
	tools []protocoltypes.ToolDefinition,
	model string,
	options map[string]any,
	stream bool,
	onChunk func(protocoltypes.StreamChunk),
) (*protocoltypes.LLMResponse, error) {
	payload, err := json.Marshal(p.requestBody(messages, tools, model, options, stream))
	if err != nil {
		return nil, fmt.Errorf("openai-responses: encoding request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	if p.cfg.UserAgent != "" {
		req.Header.Set("User-Agent", p.cfg.UserAgent)
	}
	for key, value := range p.cfg.CustomHeaders {
		req.Header.Set(key, value)
	}
	if p.cfg.SessionHeader != "" {
		sessionKey, _ := options[common.OptionSessionKey].(string)
		req.Header.Set(p.cfg.SessionHeader, common.SessionHeaderID(sessionKey))
	}

	client := p.client
	if stream {
		// A stream stays open while the model generates, so the overall
		// request timeout would cut long reasoning turns. Cancellation is
		// handled by the request context instead.
		client = &http.Client{
			Transport:     p.client.Transport,
			CheckRedirect: p.client.CheckRedirect,
		}
	}

	res, err := client.Do(req)
	if err != nil {
		return nil, p.redactError(fmt.Errorf("openai-responses: %w", err))
	}
	if stream {
		res.Body = common.WithStreamingReadIdleTimeout(res.Body, common.DefaultStreamingReadIdleTimeout)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, p.statusError(res)
	}

	contentType := strings.ToLower(res.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/event-stream") ||
		(stream && !strings.Contains(contentType, "json")) {
		out, streamErr := readStream(res, onChunk)
		if streamErr != nil {
			return nil, p.redactError(streamErr)
		}
		return out, nil
	}

	var result responses.Response
	if decodeErr := json.NewDecoder(res.Body).Decode(&result); decodeErr != nil {
		return nil, p.redactError(fmt.Errorf("openai-responses: decoding response: %w", decodeErr))
	}
	if result.Status == "" && len(result.Output) == 0 && result.Error.Code == "" &&
		result.Error.Message == "" {
		return nil, fmt.Errorf(
			"openai-responses: response has no output, check the protocol and api_base",
		)
	}

	out, err := finish(&result)
	if err != nil {
		return nil, p.redactError(err)
	}
	if onChunk != nil {
		onChunk(protocoltypes.StreamChunk{
			Content:          out.Content,
			ReasoningContent: out.ReasoningContent,
		})
	}
	return out, nil
}

// redactError removes the API key from error text returned after a successful
// HTTP response, where an error payload can echo request credentials.
func (p *Provider) redactError(err error) error {
	if err == nil || p.cfg.APIKey == "" {
		return err
	}
	message := err.Error()
	redacted := strings.ReplaceAll(message, p.cfg.APIKey, "[redacted]")
	if redacted == message {
		return err
	}
	return errors.New(redacted)
}

// statusError maps a failed HTTP response to an error without leaking the key.
func (p *Provider) statusError(res *http.Response) error {
	err := common.HandleErrorResponse(res, p.cfg.APIBase)
	failure, ok := err.(*common.HTTPError)
	if !ok {
		return err
	}
	if p.cfg.APIKey != "" {
		failure.BodyPreview = strings.ReplaceAll(failure.BodyPreview, p.cfg.APIKey, "[redacted]")
	}
	if failure.StatusCode == http.StatusForbidden &&
		strings.Contains(failure.BodyPreview, "client_not_allowed") {
		failure.BodyPreview = "client_not_allowed: this gateway restricts client access. " +
			"Check that it allows PicoClaw to call /responses."
	}
	return failure
}
