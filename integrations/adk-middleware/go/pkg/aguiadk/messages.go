package aguiadk

import (
	"encoding/json"
	"fmt"

	"google.golang.org/genai"

	"google.golang.org/adk/tool/toolconfirmation"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
)

// NextRunnerContent picks the right *genai.Content to feed into
// runner.Run for an AG-UI run input.
//
//   - If the trailing messages (after the last user/assistant turn) are
//     "tool" role messages, they are converted to FunctionResponse parts
//     so the runner can resume an in-flight long-running tool call.
//   - Otherwise, the most recent user message is converted to a plain
//     text content.
//   - If nothing new is present, returns nil so the caller finishes the
//     run cleanly without invoking the agent.
//
// MVP scope: multimodal binary parts on user messages are skipped.
func NextRunnerContent(input *types.RunAgentInput) (*genai.Content, error) {
	if input == nil || len(input.Messages) == 0 {
		return nil, nil
	}

	// Collect contiguous trailing tool messages.
	tail := input.Messages
	toolStart := len(tail)
	for i := len(tail) - 1; i >= 0; i-- {
		if tail[i].Role == types.RoleTool {
			toolStart = i
			continue
		}
		break
	}
	if toolStart < len(tail) {
		// Build a callID → name map from prior assistant messages so we
		// can populate FunctionResponse.Name (genai requires it). The
		// name is also used to choose the response payload shape:
		// confirmation responses go in raw, regular tool results get
		// wrapped in {"output": ...}.
		nameByCallID := callIDToNameMap(tail[:toolStart])
		parts, err := toolMessagesToFunctionResponses(tail[toolStart:], nameByCallID)
		if err != nil {
			return nil, err
		}
		if len(parts) == 0 {
			return nil, nil
		}
		// Per Gemini conventions, function responses are delivered as
		// user-role content.
		return &genai.Content{Role: "user", Parts: parts}, nil
	}

	// Otherwise take the last user message.
	for i := len(tail) - 1; i >= 0; i-- {
		msg := tail[i]
		if msg.Role != types.RoleUser {
			continue
		}
		parts, err := userContentToParts(msg.Content)
		if err != nil {
			return nil, fmt.Errorf("message %s: %w", msg.ID, err)
		}
		if len(parts) == 0 {
			return nil, nil
		}
		return &genai.Content{Role: "user", Parts: parts}, nil
	}
	return nil, nil
}

// toolMessagesToFunctionResponses converts a slice of "tool" role
// AG-UI messages into genai FunctionResponse parts. Each tool message
// must carry a ToolCallID; nameByCallID supplies the function name for
// each call, which genai requires.
//
// For regular tool calls the response payload is wrapped as
// {"output": <content>}. For HITL confirmation responses
// (name == "adk_request_confirmation") the payload is passed through
// as a parsed JSON object so adk-go's request-confirmation processor
// can decode it into a toolconfirmation.ToolConfirmation.
func toolMessagesToFunctionResponses(msgs []types.Message, nameByCallID map[string]string) ([]*genai.Part, error) {
	parts := make([]*genai.Part, 0, len(msgs))
	for _, m := range msgs {
		if m.Role != types.RoleTool {
			continue
		}
		if m.ToolCallID == "" {
			return nil, fmt.Errorf("aguiadk: tool message %q missing toolCallId", m.ID)
		}
		name := nameByCallID[m.ToolCallID]
		if name == "" {
			return nil, fmt.Errorf("aguiadk: tool message %q references unknown call %q (no matching assistant toolCalls in history)", m.ID, m.ToolCallID)
		}

		var response map[string]any
		if name == toolconfirmation.FunctionCallName {
			r, err := confirmationResponsePayload(m)
			if err != nil {
				return nil, err
			}
			response = r
		} else {
			response = toolResponsePayload(m)
		}

		parts = append(parts, &genai.Part{
			FunctionResponse: &genai.FunctionResponse{
				ID:       m.ToolCallID,
				Name:     name,
				Response: response,
			},
		})
	}
	return parts, nil
}

// confirmationResponsePayload decodes the AG-UI tool message content
// into a Response shape the adk-go request-confirmation processor
// understands. The expected client payload is an object with a
// "confirmed" boolean (and optionally "hint", "payload"). String
// content is parsed as JSON; map content is used as-is.
func confirmationResponsePayload(m types.Message) (map[string]any, error) {
	switch c := m.Content.(type) {
	case string:
		if c == "" {
			return nil, fmt.Errorf("aguiadk: tool confirmation %q has empty content", m.ID)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(c), &parsed); err != nil {
			return nil, fmt.Errorf("aguiadk: tool confirmation %q content is not a JSON object: %w", m.ID, err)
		}
		return parsed, nil
	case map[string]any:
		return c, nil
	case nil:
		return nil, fmt.Errorf("aguiadk: tool confirmation %q has nil content", m.ID)
	default:
		return nil, fmt.Errorf("aguiadk: tool confirmation %q has unsupported content shape %T", m.ID, c)
	}
}

// callIDToNameMap walks prior messages and returns a map of
// toolCallId → tool name extracted from any assistant message's
// ToolCalls. Used to fill in FunctionResponse.Name when feeding
// tool results back into the runner.
func callIDToNameMap(history []types.Message) map[string]string {
	out := map[string]string{}
	for _, m := range history {
		if m.Role != types.RoleAssistant {
			continue
		}
		for _, tc := range m.ToolCalls {
			if tc.ID != "" && tc.Function.Name != "" {
				out[tc.ID] = tc.Function.Name
			}
		}
	}
	return out
}

// toolResponsePayload wraps the tool message content in the
// {"output": ...} envelope genai expects. We try to preserve structured
// JSON output if the content is already a JSON object string; otherwise
// we treat it as a plain string.
func toolResponsePayload(m types.Message) map[string]any {
	out := map[string]any{}
	switch c := m.Content.(type) {
	case nil:
		// nothing
	case string:
		// Try to interpret as JSON; if that succeeds we surface the
		// structured value. Otherwise treat as a plain string.
		if c != "" {
			var parsed any
			if err := json.Unmarshal([]byte(c), &parsed); err == nil {
				out["output"] = parsed
			} else {
				out["output"] = c
			}
		} else {
			out["output"] = ""
		}
	default:
		out["output"] = c
	}
	if m.Error != "" {
		out["error"] = m.Error
	}
	return out
}

// userContentToParts converts the AG-UI Message.Content `any` field into
// genai parts. The field is `any` because AG-UI messages support multiple
// shapes (string, multimodal array, structured object) — see types.Message.
func userContentToParts(content any) ([]*genai.Part, error) {
	switch v := content.(type) {
	case nil:
		return nil, nil
	case string:
		if v == "" {
			return nil, nil
		}
		return []*genai.Part{{Text: v}}, nil
	case []types.InputContent:
		return inputContentSliceToParts(v), nil
	case []any:
		parts := make([]*genai.Part, 0, len(v))
		for _, item := range v {
			frag, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := frag["type"].(string); t == types.InputContentTypeText {
				if text, _ := frag["text"].(string); text != "" {
					parts = append(parts, &genai.Part{Text: text})
				}
			}
			// Binary fragments are intentionally skipped in the MVP.
		}
		return parts, nil
	default:
		return nil, fmt.Errorf("unsupported content shape %T", content)
	}
}

func inputContentSliceToParts(items []types.InputContent) []*genai.Part {
	parts := make([]*genai.Part, 0, len(items))
	for _, item := range items {
		if item.Type == types.InputContentTypeText && item.Text != "" {
			parts = append(parts, &genai.Part{Text: item.Text})
		}
		// Binary fragments are intentionally skipped in the MVP.
	}
	return parts
}
