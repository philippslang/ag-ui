package aguiadk

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"google.golang.org/adk/session"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
)

// EventsToMessages converts a slice of adk-go session events into the
// AG-UI Message list shape a UI expects. It mirrors the Python sibling's
// adk_events_to_messages helper. Use it from a /agents/state endpoint
// or any handler that needs to surface thread history.
//
// Behavior:
//   - Partial events are skipped (only fully consolidated turns are kept).
//   - Thought parts (genai.Part.Thought=true) become a separate
//     reasoning Message ahead of the assistant turn they belong to,
//     instead of leaking into the visible chat content.
//   - Function-response events become tool-role Messages with the
//     response payload serialized to JSON.
//   - Function-call events become assistant Messages with ToolCalls.
//   - Events authored by "user" become user Messages (text-only).
func EventsToMessages(events []*session.Event) []types.Message {
	out := make([]types.Message, 0, len(events))
	for _, ev := range events {
		if ev == nil || ev.LLMResponse.Content == nil || ev.LLMResponse.Partial {
			continue
		}
		content := ev.LLMResponse.Content
		if len(content.Parts) == 0 {
			continue
		}

		var (
			textBuf     strings.Builder
			thoughtBuf  strings.Builder
			fnCalls     []*genFC
			fnResponses []*genFR
		)
		for _, p := range content.Parts {
			if p == nil {
				continue
			}
			switch {
			case p.FunctionCall != nil:
				fnCalls = append(fnCalls, &genFC{
					ID:   p.FunctionCall.ID,
					Name: p.FunctionCall.Name,
					Args: p.FunctionCall.Args,
				})
			case p.FunctionResponse != nil:
				fnResponses = append(fnResponses, &genFR{
					ID:       p.FunctionResponse.ID,
					Response: p.FunctionResponse.Response,
				})
			case p.Text != "":
				if p.Thought {
					thoughtBuf.WriteString(p.Text)
				} else {
					textBuf.WriteString(p.Text)
				}
			}
		}

		// Tool messages: one per FunctionResponse part.
		if len(fnResponses) > 0 {
			for _, fr := range fnResponses {
				tcID := fr.ID
				if tcID == "" {
					tcID = uuid.NewString()
				}
				out = append(out, types.Message{
					ID:         uuid.NewString(),
					Role:       types.RoleTool,
					Content:    serializeFnResponse(fr.Response),
					ToolCallID: tcID,
				})
			}
			continue
		}

		// Skip events with no surface content at all.
		if textBuf.Len() == 0 && thoughtBuf.Len() == 0 && len(fnCalls) == 0 {
			continue
		}

		eventID := ev.ID
		if eventID == "" {
			eventID = uuid.NewString()
		}

		if ev.Author == "user" {
			if textBuf.Len() == 0 {
				continue
			}
			out = append(out, types.Message{
				ID:      eventID,
				Role:    types.RoleUser,
				Content: textBuf.String(),
			})
			continue
		}

		// Assistant turn. Reasoning gets its own message ahead of it.
		if thoughtBuf.Len() > 0 {
			out = append(out, types.Message{
				ID:      eventID + "-reasoning",
				Role:    types.RoleReasoning,
				Content: thoughtBuf.String(),
			})
		}

		toolCalls := translateFunctionCallsToToolCalls(fnCalls)
		if textBuf.Len() == 0 && len(toolCalls) == 0 {
			continue
		}
		assistant := types.Message{
			ID:   eventID,
			Role: types.RoleAssistant,
		}
		if textBuf.Len() > 0 {
			assistant.Content = textBuf.String()
		}
		if len(toolCalls) > 0 {
			assistant.ToolCalls = toolCalls
		}
		out = append(out, assistant)
	}
	return out
}

// genFC and genFR are tiny local mirrors of genai.FunctionCall /
// FunctionResponse used so the conversion logic is testable without
// pulling in the genai package directly. Real callers always go
// through EventsToMessages which builds these from session events.
type genFC struct {
	ID   string
	Name string
	Args map[string]any
}

type genFR struct {
	ID       string
	Response map[string]any
}

func translateFunctionCallsToToolCalls(calls []*genFC) []types.ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]types.ToolCall, 0, len(calls))
	for _, fc := range calls {
		args := "{}"
		if len(fc.Args) > 0 {
			if encoded, err := json.Marshal(fc.Args); err == nil {
				args = string(encoded)
			}
		}
		id := fc.ID
		if id == "" {
			id = uuid.NewString()
		}
		out = append(out, types.ToolCall{
			ID:   id,
			Type: types.ToolCallTypeFunction,
			Function: types.FunctionCall{
				Name:      fc.Name,
				Arguments: args,
			},
		})
	}
	return out
}

// serializeFnResponse renders a FunctionResponse.Response payload as
// the kind of string a tool Message holds. If the payload looks like
// {"output": ...} we surface just the inner value to keep the wire
// less verbose; otherwise the whole map is JSON-encoded.
func serializeFnResponse(resp map[string]any) string {
	if len(resp) == 0 {
		return ""
	}
	if len(resp) == 1 {
		if out, ok := resp["output"]; ok {
			if s, ok := out.(string); ok {
				return s
			}
			b, err := json.Marshal(out)
			if err == nil {
				return string(b)
			}
		}
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return fmt.Sprintf("%v", resp)
	}
	return string(b)
}
