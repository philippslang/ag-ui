package aguiadk

import (
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
)

func TestEventsToMessages_UserAndAssistantText(t *testing.T) {
	user := session.NewEvent("inv-1")
	user.Author = "user"
	user.LLMResponse = model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{Text: "hi"}}}}

	assistant := session.NewEvent("inv-1")
	assistant.Author = "assistant"
	assistant.LLMResponse = model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{Text: "hello"}}}}

	got := EventsToMessages([]*session.Event{user, assistant})
	if len(got) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(got))
	}
	if got[0].Role != types.RoleUser || got[0].Content != "hi" {
		t.Errorf("user msg: %+v", got[0])
	}
	if got[1].Role != types.RoleAssistant || got[1].Content != "hello" {
		t.Errorf("assistant msg: %+v", got[1])
	}
}

func TestEventsToMessages_SkipsPartialEvents(t *testing.T) {
	partial := session.NewEvent("inv-1")
	partial.Author = "assistant"
	partial.LLMResponse = model.LLMResponse{
		Content: &genai.Content{Parts: []*genai.Part{{Text: "streaming..."}}},
		Partial: true,
	}
	got := EventsToMessages([]*session.Event{partial})
	if len(got) != 0 {
		t.Errorf("partial events should be skipped, got %d msgs", len(got))
	}
}

func TestEventsToMessages_ThoughtBecomesReasoningMessage(t *testing.T) {
	ev := session.NewEvent("inv-1")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{
		Content: &genai.Content{Parts: []*genai.Part{
			{Text: "internal", Thought: true},
			{Text: "answer"},
		}},
	}
	got := EventsToMessages([]*session.Event{ev})
	if len(got) != 2 {
		t.Fatalf("expected reasoning + assistant, got %d", len(got))
	}
	if got[0].Role != types.RoleReasoning || got[0].Content != "internal" {
		t.Errorf("reasoning: %+v", got[0])
	}
	if got[1].Role != types.RoleAssistant || got[1].Content != "answer" {
		t.Errorf("assistant: %+v", got[1])
	}
}

func TestEventsToMessages_FunctionCallBecomesAssistantWithToolCalls(t *testing.T) {
	ev := session.NewEvent("inv-1")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{
		FunctionCall: &genai.FunctionCall{ID: "c1", Name: "set_color", Args: map[string]any{"color": "red"}},
	}}}}
	got := EventsToMessages([]*session.Event{ev})
	if len(got) != 1 || got[0].Role != types.RoleAssistant {
		t.Fatalf("expected one assistant message, got %+v", got)
	}
	if len(got[0].ToolCalls) != 1 {
		t.Fatalf("toolCalls: %+v", got[0].ToolCalls)
	}
	tc := got[0].ToolCalls[0]
	if tc.ID != "c1" || tc.Function.Name != "set_color" || tc.Function.Arguments != `{"color":"red"}` {
		t.Errorf("toolCall: %+v", tc)
	}
}

func TestEventsToMessages_FunctionResponseBecomesToolMessage(t *testing.T) {
	ev := session.NewEvent("inv-1")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{
		FunctionResponse: &genai.FunctionResponse{ID: "c1", Response: map[string]any{"output": "done"}},
	}}}}
	got := EventsToMessages([]*session.Event{ev})
	if len(got) != 1 || got[0].Role != types.RoleTool {
		t.Fatalf("expected tool message, got %+v", got)
	}
	if got[0].ToolCallID != "c1" || got[0].Content != "done" {
		t.Errorf("tool msg: %+v", got[0])
	}
}

func TestEventsToMessages_FunctionResponseStructured(t *testing.T) {
	ev := session.NewEvent("inv-1")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{
		FunctionResponse: &genai.FunctionResponse{ID: "c1", Response: map[string]any{"deleted": 42, "ok": true}},
	}}}}
	got := EventsToMessages([]*session.Event{ev})
	if len(got) != 1 || got[0].Content == "" {
		t.Fatalf("expected non-empty tool content, got %+v", got)
	}
	// Non-{"output":...} payloads JSON-encode the whole map. Order is
	// stable enough between runs that we can substring-check.
	if !contains(got[0].Content.(string), `"deleted":42`) || !contains(got[0].Content.(string), `"ok":true`) {
		t.Errorf("expected structured JSON content, got %q", got[0].Content)
	}
}

func contains(s, sub string) bool {
	return len(sub) <= len(s) && (s == sub || stringContains(s, sub))
}

func stringContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
