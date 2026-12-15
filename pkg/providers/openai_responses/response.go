package openai_responses

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/openai/openai-go/v3/packages/ssestream"
	"github.com/openai/openai-go/v3/responses"

	orc "github.com/sipeed/picoclaw/pkg/providers/openai_responses_common"
	"github.com/sipeed/picoclaw/pkg/providers/protocoltypes"
)

// finish converts a completed response into the internal representation.
// A response that is not completed fails instead of returning partial work.
func finish(r *responses.Response) (*protocoltypes.LLMResponse, error) {
	if r.Error.Code != "" || r.Error.Message != "" {
		return nil, fmt.Errorf("openai-responses: %s: %s", r.Error.Code, r.Error.Message)
	}
	switch r.Status {
	case "completed", "", "incomplete":
	default:
		return nil, fmt.Errorf("openai-responses: unexpected response status %q", r.Status)
	}

	out := orc.ParseResponseFromStruct(r)
	if r.Status == "incomplete" {
		// An output limit can interrupt a function call, so never run it.
		out.ToolCalls = nil
		if r.IncompleteDetails.Reason == "content_filter" {
			out.FinishReason = "content_filter"
		}
		return out, nil
	}

	var reasoning []protocoltypes.ResponsesReasoning
	seen := make(map[string]bool, len(out.ToolCalls))

	for _, item := range r.Output {
		switch item.Type {
		case "reasoning":
			if item.EncryptedContent != "" {
				reasoning = append(reasoning, protocoltypes.ResponsesReasoning{
					ID:               item.ID,
					EncryptedContent: item.EncryptedContent,
				})
			}
		case "function_call":
			if item.CallID == "" || item.Name == "" || seen[item.CallID] {
				return nil, fmt.Errorf("openai-responses: invalid function call")
			}
			if item.Status != "" && item.Status != "completed" {
				return nil, fmt.Errorf("openai-responses: incomplete function call %q", item.Name)
			}
			arguments := strings.TrimSpace(item.Arguments)
			if !strings.HasPrefix(arguments, "{") || !json.Valid([]byte(arguments)) {
				return nil, fmt.Errorf(
					"openai-responses: invalid function arguments for %q", item.Name,
				)
			}
			if len(out.ToolCalls) <= len(seen) {
				return nil, fmt.Errorf("openai-responses: unmatched function call %q", item.Name)
			}

			toolCall := &out.ToolCalls[len(seen)]
			seen[item.CallID] = true
			toolCall.Type = "function"
			toolCall.Function = &protocoltypes.FunctionCall{
				Name:      item.Name,
				Arguments: arguments,
			}
			if len(reasoning) > 0 {
				toolCall.ExtraContent = &protocoltypes.ExtraContent{
					ResponsesReasoning: reasoning,
				}
				reasoning = nil
			}
		}
	}

	return out, nil
}

// streamEvent covers the event fields PicoClaw consumes. Only a terminal
// response event commits a streamed turn.
type streamEvent struct {
	Type        string                            `json:"type"`
	OutputIndex int                               `json:"output_index"`
	Delta       string                            `json:"delta"`
	Arguments   string                            `json:"arguments"`
	Item        responses.ResponseOutputItemUnion `json:"item"`
	Response    *responses.Response               `json:"response"`
	Code        string                            `json:"code"`
	Message     string                            `json:"message"`
	Error       responses.ResponseError           `json:"error"`
}

// readStream decodes server-sent events. Some gateways omit response.output
// on completion, so finalized output items are retained by index.
func readStream(
	res *http.Response,
	onChunk func(protocoltypes.StreamChunk),
) (*protocoltypes.LLMResponse, error) {
	decoder := ssestream.NewDecoder(res)

	var text, reasoning strings.Builder
	items := make(map[int]responses.ResponseOutputItemUnion)
	arguments := make(map[int]*strings.Builder)
	var last protocoltypes.StreamChunk

	emit := func(chunk protocoltypes.StreamChunk) {
		if onChunk != nil && last != chunk {
			last = chunk
			onChunk(chunk)
		}
	}

	for decoder.Next() {
		event := decoder.Event()
		if len(event.Data) == 0 {
			continue
		}
		if strings.TrimSpace(string(event.Data)) == "[DONE]" {
			break
		}

		var parsed streamEvent
		if err := json.Unmarshal(event.Data, &parsed); err != nil {
			return nil, fmt.Errorf("openai-responses: decoding event: %w", err)
		}
		if parsed.Type == "" {
			parsed.Type = event.Type
		}
		index := parsed.OutputIndex

		switch parsed.Type {
		case "response.output_text.delta", "response.refusal.delta":
			text.WriteString(parsed.Delta)
			emit(protocoltypes.StreamChunk{
				Content:          text.String(),
				ReasoningContent: reasoning.String(),
			})
		case "response.reasoning_summary_text.delta":
			reasoning.WriteString(parsed.Delta)
			emit(protocoltypes.StreamChunk{
				Content:          text.String(),
				ReasoningContent: reasoning.String(),
			})
		case "response.output_item.added":
			if parsed.Item.Type == "function_call" {
				items[index] = parsed.Item
			}
		case "response.function_call_arguments.delta":
			if arguments[index] == nil {
				arguments[index] = &strings.Builder{}
			}
			arguments[index].WriteString(parsed.Delta)
		case "response.function_call_arguments.done":
			item := items[index]
			item.Arguments = parsed.Arguments
			if item.Arguments == "" && arguments[index] != nil {
				item.Arguments = arguments[index].String()
			}
			item.Status = "completed"
			items[index] = item
		case "response.output_item.done":
			items[index] = parsed.Item
		case "error", "response.failed", "response.cancelled":
			if parsed.Response != nil {
				parsed.Error = parsed.Response.Error
			}
			if parsed.Error.Message != "" {
				parsed.Message = parsed.Error.Message
				parsed.Code = string(parsed.Error.Code)
			}
			return nil, fmt.Errorf(
				"openai-responses: %s %s: %s", parsed.Type, parsed.Code, parsed.Message,
			)
		case "response.completed", "response.incomplete":
			response := parsed.Response
			if response == nil {
				return nil, fmt.Errorf("openai-responses: missing terminal response")
			}
			if parsed.Type == "response.incomplete" {
				response.Status = "incomplete"
			}
			if len(response.Output) == 0 {
				for _, key := range slices.Sorted(maps.Keys(items)) {
					response.Output = append(response.Output, items[key])
				}
			}

			out, err := finish(response)
			if err != nil {
				return nil, err
			}
			if out.Content == "" {
				out.Content = text.String()
			}
			if out.ReasoningContent == "" {
				out.ReasoningContent = reasoning.String()
			}
			emit(protocoltypes.StreamChunk{
				Content:          out.Content,
				ReasoningContent: out.ReasoningContent,
			})
			return out, nil
		}
	}

	if err := decoder.Err(); err != nil {
		return nil, fmt.Errorf("openai-responses: reading stream: %w", err)
	}
	return nil, fmt.Errorf("openai-responses: stream ended before a terminal response event")
}
