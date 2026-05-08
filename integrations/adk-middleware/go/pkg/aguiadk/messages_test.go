package aguiadk

import (
	"encoding/json"
	"testing"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
)

func TestNextRunnerContent_StringContent(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "1", Role: types.RoleUser, Content: "Hello there"},
		},
	}
	got, err := NextRunnerContent(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || len(got.Parts) != 1 || got.Parts[0].Text != "Hello there" {
		t.Fatalf("unexpected content: %+v", got)
	}
	if got.Role != "user" {
		t.Errorf("role: got %q want %q", got.Role, "user")
	}
}

func TestNextRunnerContent_PicksLastUserAfterAssistant(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "1", Role: types.RoleUser, Content: "first"},
			{ID: "2", Role: types.RoleAssistant, Content: "reply"},
			{ID: "3", Role: types.RoleUser, Content: "second"},
		},
	}
	got, _ := NextRunnerContent(input)
	if got == nil || got.Parts[0].Text != "second" {
		t.Fatalf("expected 'second', got %+v", got)
	}
}

func TestNextRunnerContent_NoUserMessage(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "1", Role: types.RoleAssistant, Content: "hi"},
		},
	}
	got, err := NextRunnerContent(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
}

func TestNextRunnerContent_EmptyInput(t *testing.T) {
	if got, _ := NextRunnerContent(nil); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
	if got, _ := NextRunnerContent(&types.RunAgentInput{}); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
}

func TestNextRunnerContent_MultimodalArrayFromJSON(t *testing.T) {
	// Simulate the shape that comes off the wire: Content unmarshals to []any.
	raw := []byte(`{
		"threadId": "t",
		"runId": "r",
		"state": null,
		"messages": [{
			"id": "1",
			"role": "user",
			"content": [
				{"type": "text", "text": "Look at this:"},
				{"type": "binary", "mimeType": "image/png", "url": "https://x/y.png"},
				{"type": "text", "text": "what is it?"}
			]
		}],
		"tools": [],
		"context": [],
		"forwardedProps": null
	}`)
	var input types.RunAgentInput
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got, err := NextRunnerContent(&input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || len(got.Parts) != 2 {
		t.Fatalf("expected 2 text parts (binary skipped), got %+v", got)
	}
	if got.Parts[0].Text != "Look at this:" || got.Parts[1].Text != "what is it?" {
		t.Errorf("unexpected parts: %+v %+v", got.Parts[0], got.Parts[1])
	}
}

func TestNextRunnerContent_TrailingToolMessageBecomesFunctionResponse(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "u1", Role: types.RoleUser, Content: "what's the weather?"},
			{ID: "a1", Role: types.RoleAssistant, ToolCalls: []types.ToolCall{
				{ID: "adk-call-1", Type: types.ToolCallTypeFunction, Function: types.FunctionCall{Name: "get_weather", Arguments: "{}"}},
			}},
			{ID: "t1", Role: types.RoleTool, ToolCallID: "adk-call-1", Content: `{"temp": 72}`},
		},
	}
	got, err := NextRunnerContent(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || len(got.Parts) != 1 {
		t.Fatalf("expected one part, got %+v", got)
	}
	if got.Role != "user" {
		t.Errorf("role: got %q want %q", got.Role, "user")
	}
	fr := got.Parts[0].FunctionResponse
	if fr == nil {
		t.Fatalf("expected FunctionResponse part, got %+v", got.Parts[0])
	}
	if fr.ID != "adk-call-1" {
		t.Errorf("FunctionResponse ID: %q", fr.ID)
	}
	out, ok := fr.Response["output"].(map[string]any)
	if !ok {
		t.Fatalf("expected structured output, got %T (%v)", fr.Response["output"], fr.Response)
	}
	if temp, _ := out["temp"].(float64); temp != 72 {
		t.Errorf("nested temp: %v", out["temp"])
	}
}

func TestNextRunnerContent_TwoTrailingToolMessages(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "u1", Role: types.RoleUser, Content: "do two things"},
			{ID: "a1", Role: types.RoleAssistant, ToolCalls: []types.ToolCall{
				{ID: "c1", Type: types.ToolCallTypeFunction, Function: types.FunctionCall{Name: "thing_1", Arguments: "{}"}},
				{ID: "c2", Type: types.ToolCallTypeFunction, Function: types.FunctionCall{Name: "thing_2", Arguments: "{}"}},
			}},
			{ID: "t1", Role: types.RoleTool, ToolCallID: "c1", Content: "first"},
			{ID: "t2", Role: types.RoleTool, ToolCallID: "c2", Content: "second"},
		},
	}
	got, err := NextRunnerContent(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || len(got.Parts) != 2 {
		t.Fatalf("expected 2 parts, got %+v", got)
	}
	if got.Parts[0].FunctionResponse.ID != "c1" || got.Parts[1].FunctionResponse.ID != "c2" {
		t.Errorf("ids: %q %q", got.Parts[0].FunctionResponse.ID, got.Parts[1].FunctionResponse.ID)
	}
}

func TestNextRunnerContent_NewUserMessageAfterToolResultUsesText(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "u1", Role: types.RoleUser, Content: "first"},
			{ID: "a1", Role: types.RoleAssistant, Content: "..."},
			{ID: "t1", Role: types.RoleTool, ToolCallID: "c1", Content: "ok"},
			{ID: "u2", Role: types.RoleUser, Content: "now do this"},
		},
	}
	got, err := NextRunnerContent(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || len(got.Parts) != 1 || got.Parts[0].Text != "now do this" {
		t.Fatalf("expected user-text content, got %+v", got)
	}
}

func TestNextRunnerContent_ToolMessageMissingToolCallIDIsError(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "t1", Role: types.RoleTool, Content: "ok"},
		},
	}
	if _, err := NextRunnerContent(input); err == nil {
		t.Fatal("expected error for missing toolCallId")
	}
}

func TestNextRunnerContent_ToolMessageWithoutMatchingCallIsError(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "u1", Role: types.RoleUser, Content: "do thing"},
			{ID: "t1", Role: types.RoleTool, ToolCallID: "unknown-id", Content: "ok"},
		},
	}
	if _, err := NextRunnerContent(input); err == nil {
		t.Fatal("expected error when no assistant message references the call")
	}
}

func TestNextRunnerContent_ConfirmationResponsePassesThroughUnwrapped(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "u1", Role: types.RoleUser, Content: "delete the record"},
			{ID: "a1", Role: types.RoleAssistant, ToolCalls: []types.ToolCall{
				{ID: "conf-1", Type: types.ToolCallTypeFunction, Function: types.FunctionCall{Name: "adk_request_confirmation", Arguments: "{}"}},
			}},
			{ID: "t1", Role: types.RoleTool, ToolCallID: "conf-1", Content: `{"confirmed": true, "hint": "delete record 42"}`},
		},
	}
	got, err := NextRunnerContent(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || len(got.Parts) != 1 {
		t.Fatalf("expected one part, got %+v", got)
	}
	fr := got.Parts[0].FunctionResponse
	if fr.Name != "adk_request_confirmation" {
		t.Errorf("name: %q", fr.Name)
	}
	// The payload must NOT be wrapped in {"output": ...} — confirmation
	// responses get passed through so adk-go can decode them.
	if _, wrapped := fr.Response["output"]; wrapped {
		t.Errorf("confirmation response should not be wrapped: %+v", fr.Response)
	}
	if confirmed, _ := fr.Response["confirmed"].(bool); !confirmed {
		t.Errorf("confirmed: %v", fr.Response["confirmed"])
	}
}

func TestNextRunnerContent_ConfirmationResponseInvalidJSONIsError(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "a1", Role: types.RoleAssistant, ToolCalls: []types.ToolCall{
				{ID: "conf-1", Type: types.ToolCallTypeFunction, Function: types.FunctionCall{Name: "adk_request_confirmation", Arguments: "{}"}},
			}},
			{ID: "t1", Role: types.RoleTool, ToolCallID: "conf-1", Content: `not json`},
		},
	}
	if _, err := NextRunnerContent(input); err == nil {
		t.Fatal("expected error for non-JSON confirmation content")
	}
}

func TestNextRunnerContent_PlainStringToolContentBecomesStringOutput(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "a1", Role: types.RoleAssistant, ToolCalls: []types.ToolCall{
				{ID: "c1", Type: types.ToolCallTypeFunction, Function: types.FunctionCall{Name: "echo", Arguments: "{}"}},
			}},
			{ID: "t1", Role: types.RoleTool, ToolCallID: "c1", Content: "plain text result"},
		},
	}
	got, err := NextRunnerContent(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s, _ := got.Parts[0].FunctionResponse.Response["output"].(string); s != "plain text result" {
		t.Errorf("output: %q", got.Parts[0].FunctionResponse.Response["output"])
	}
}

func TestNextRunnerContent_EmptyStringContent(t *testing.T) {
	input := &types.RunAgentInput{
		Messages: []types.Message{
			{ID: "1", Role: types.RoleUser, Content: ""},
		},
	}
	got, err := NextRunnerContent(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil for empty string, got %+v", got)
	}
}
