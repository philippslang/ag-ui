package aguiadk

import (
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/events"
)

// makeEvent builds a synthetic adk-go session event with the given assistant
// text and partial flag.
func makeEvent(text string, partial bool) *session.Event {
	ev := session.NewEvent("inv-1")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{
		Content: &genai.Content{
			Parts: []*genai.Part{{Text: text}},
		},
		Partial: partial,
	}
	return ev
}

func eventTypes(evs []events.Event) []events.EventType {
	out := make([]events.EventType, len(evs))
	for i, e := range evs {
		out[i] = e.Type()
	}
	return out
}

func TestTranslator_StreamingChunks(t *testing.T) {
	tr := NewTranslator()

	got := tr.Translate(makeEvent("He", true))
	if want := []events.EventType{events.EventTypeTextMessageStart, events.EventTypeTextMessageContent}; !equalTypes(eventTypes(got), want) {
		t.Fatalf("first chunk: got %v want %v", eventTypes(got), want)
	}
	if delta := got[1].(*events.TextMessageContentEvent).Delta; delta != "He" {
		t.Errorf("first delta: got %q want %q", delta, "He")
	}

	got = tr.Translate(makeEvent("Hello", true))
	if want := []events.EventType{events.EventTypeTextMessageContent}; !equalTypes(eventTypes(got), want) {
		t.Fatalf("second chunk: got %v want %v", eventTypes(got), want)
	}
	if delta := got[0].(*events.TextMessageContentEvent).Delta; delta != "llo" {
		t.Errorf("second delta: got %q want %q", delta, "llo")
	}

	got = tr.Translate(makeEvent("Hello, world!", false))
	want := []events.EventType{events.EventTypeTextMessageContent, events.EventTypeTextMessageEnd}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("final: got %v want %v", eventTypes(got), want)
	}
	if delta := got[0].(*events.TextMessageContentEvent).Delta; delta != ", world!" {
		t.Errorf("final delta: got %q want %q", delta, ", world!")
	}
}

func TestTranslator_NonStreamingSingleEvent(t *testing.T) {
	tr := NewTranslator()
	got := tr.Translate(makeEvent("All at once.", false))
	want := []events.EventType{
		events.EventTypeTextMessageStart,
		events.EventTypeTextMessageContent,
		events.EventTypeTextMessageEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_FinalIdenticalToLastPartial(t *testing.T) {
	// Some streams emit a final non-partial event whose text matches the last
	// partial. We should emit only END.
	tr := NewTranslator()
	tr.Translate(makeEvent("Done.", true))
	got := tr.Translate(makeEvent("Done.", false))
	if want := []events.EventType{events.EventTypeTextMessageEnd}; !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_SkipsUserAuthoredEvents(t *testing.T) {
	tr := NewTranslator()
	ev := makeEvent("hi", false)
	ev.Author = "user"
	if got := tr.Translate(ev); got != nil {
		t.Fatalf("user-authored event should be skipped, got %v", eventTypes(got))
	}
}

func TestTranslator_ThoughtThenAnswerInSameEvent(t *testing.T) {
	// A single event with a thought part followed by a visible answer
	// part: emit reasoning lifecycle, close it, then emit the answer.
	tr := NewTranslator()
	ev := session.NewEvent("inv-2")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{
		Content: &genai.Content{
			Parts: []*genai.Part{
				{Text: "step 1: check; step 2: answer.", Thought: true},
				{Text: "Here's the answer."},
			},
		},
		Partial: false,
	}
	got := tr.Translate(ev)
	want := []events.EventType{
		events.EventTypeReasoningStart,
		events.EventTypeReasoningMessageStart,
		events.EventTypeReasoningMessageContent,
		events.EventTypeReasoningMessageEnd,
		events.EventTypeReasoningEnd,
		events.EventTypeTextMessageStart,
		events.EventTypeTextMessageContent,
		events.EventTypeTextMessageEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_StreamingThoughtThenAnswerAcrossEvents(t *testing.T) {
	tr := NewTranslator()

	// Two partial thought events.
	thought1 := session.NewEvent("inv-r")
	thought1.Author = "assistant"
	thought1.LLMResponse = model.LLMResponse{
		Content: &genai.Content{Parts: []*genai.Part{{Text: "thinking", Thought: true}}},
		Partial: true,
	}
	got := tr.Translate(thought1)
	want := []events.EventType{events.EventTypeReasoningStart, events.EventTypeReasoningMessageStart, events.EventTypeReasoningMessageContent}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("first thought: got %v want %v", eventTypes(got), want)
	}

	thought2 := session.NewEvent("inv-r")
	thought2.Author = "assistant"
	thought2.LLMResponse = model.LLMResponse{
		Content: &genai.Content{Parts: []*genai.Part{{Text: "thinking harder", Thought: true}}},
		Partial: true,
	}
	got = tr.Translate(thought2)
	want = []events.EventType{events.EventTypeReasoningMessageContent}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("second thought: got %v want %v", eventTypes(got), want)
	}
	if delta := got[0].(*events.ReasoningMessageContentEvent).Delta; delta != " harder" {
		t.Errorf("thought delta: %q", delta)
	}

	// Final event with the visible answer — closes reasoning then opens text.
	final := session.NewEvent("inv-r")
	final.Author = "assistant"
	final.LLMResponse = model.LLMResponse{
		Content: &genai.Content{Parts: []*genai.Part{{Text: "answer"}}},
		Partial: false,
	}
	got = tr.Translate(final)
	want = []events.EventType{
		events.EventTypeReasoningMessageEnd,
		events.EventTypeReasoningEnd,
		events.EventTypeTextMessageStart,
		events.EventTypeTextMessageContent,
		events.EventTypeTextMessageEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("final: got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_CloseFlushesOpenReasoning(t *testing.T) {
	tr := NewTranslator()
	ev := session.NewEvent("inv-r")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{
		Content: &genai.Content{Parts: []*genai.Part{{Text: "stuck thinking", Thought: true}}},
		Partial: true,
	}
	tr.Translate(ev)
	got := tr.Close()
	want := []events.EventType{events.EventTypeReasoningMessageEnd, events.EventTypeReasoningEnd}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_CloseFlushesOpenMessage(t *testing.T) {
	tr := NewTranslator()
	tr.Translate(makeEvent("partial only", true))
	got := tr.Close()
	if want := []events.EventType{events.EventTypeTextMessageEnd}; !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
	if got := tr.Close(); got != nil {
		t.Fatalf("second Close should be no-op, got %v", eventTypes(got))
	}
}

func TestTranslator_NoTextNoOpenMessageIsNoop(t *testing.T) {
	tr := NewTranslator()
	ev := session.NewEvent("inv-3")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{Content: &genai.Content{Parts: nil}, Partial: false}
	if got := tr.Translate(ev); got != nil {
		t.Fatalf("expected no events, got %v", eventTypes(got))
	}
}

// makeToolCallEvent builds a synthetic event whose content is a single
// function-call part.
func makeToolCallEvent(callID, name string, args map[string]any) *session.Event {
	ev := session.NewEvent("inv-tc")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{
		Content: &genai.Content{
			Parts: []*genai.Part{{
				FunctionCall: &genai.FunctionCall{ID: callID, Name: name, Args: args},
			}},
		},
		Partial: false,
	}
	return ev
}

func TestTranslator_FunctionCallEmitsToolCallEvents(t *testing.T) {
	tr := NewTranslator()
	got := tr.Translate(makeToolCallEvent("adk-call-1", "get_weather", map[string]any{"city": "Tokyo"}))
	want := []events.EventType{
		events.EventTypeToolCallStart,
		events.EventTypeToolCallArgs,
		events.EventTypeToolCallEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
	start := got[0].(*events.ToolCallStartEvent)
	if start.ToolCallID != "adk-call-1" || start.ToolCallName != "get_weather" {
		t.Errorf("start: %+v", start)
	}
	args := got[1].(*events.ToolCallArgsEvent)
	if args.ToolCallID != "adk-call-1" || args.Delta != `{"city":"Tokyo"}` {
		t.Errorf("args: %+v", args)
	}
}

func TestTranslator_TextThenFunctionCallInSameEvent(t *testing.T) {
	// Gemini sometimes returns a final non-partial event with both a text
	// reply and a function call. The text message must close before the
	// tool events fire, even though Partial is false (so there's no
	// dangling open message at the end).
	tr := NewTranslator()
	ev := session.NewEvent("inv-mix")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{
		Content: &genai.Content{
			Parts: []*genai.Part{
				{Text: "Looking that up..."},
				{FunctionCall: &genai.FunctionCall{ID: "adk-call-2", Name: "lookup", Args: map[string]any{"q": "weather"}}},
			},
		},
		Partial: false,
	}
	got := tr.Translate(ev)
	want := []events.EventType{
		events.EventTypeTextMessageStart,
		events.EventTypeTextMessageContent,
		events.EventTypeTextMessageEnd, // closed before tool events
		events.EventTypeToolCallStart,
		events.EventTypeToolCallArgs,
		events.EventTypeToolCallEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_FunctionResponseEmitsToolCallResult(t *testing.T) {
	tr := NewTranslator()
	ev := session.NewEvent("inv-fr")
	ev.Author = "assistant"
	ev.LLMResponse = model.LLMResponse{
		Content: &genai.Content{
			Parts: []*genai.Part{{
				FunctionResponse: &genai.FunctionResponse{
					ID:       "adk-call-3",
					Name:     "lookup",
					Response: map[string]any{"output": "sunny"},
				},
			}},
		},
		Partial: false,
	}
	got := tr.Translate(ev)
	if want := []events.EventType{events.EventTypeToolCallResult}; !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
	res := got[0].(*events.ToolCallResultEvent)
	if res.ToolCallID != "adk-call-3" || res.Content != `{"output":"sunny"}` {
		t.Errorf("result: %+v", res)
	}
}

func TestTranslator_FunctionCallWithEmptyArgs(t *testing.T) {
	tr := NewTranslator()
	got := tr.Translate(makeToolCallEvent("adk-call-4", "ping", nil))
	if len(got) != 3 {
		t.Fatalf("expected 3 events, got %d (%v)", len(got), eventTypes(got))
	}
	if args := got[1].(*events.ToolCallArgsEvent).Delta; args != "{}" {
		t.Errorf("args: got %q want %q", args, "{}")
	}
}

func TestTranslator_StateDeltaEmitsJSONPatch(t *testing.T) {
	tr := NewTranslator()
	ev := session.NewEvent("inv-state")
	ev.Author = "assistant"
	ev.Actions.StateDelta = map[string]any{
		"counter":  42,
		"username": "alice",
		"app:cfg":  "ignore-me",
		"temp:tok": "ignore-me",
	}
	got := tr.Translate(ev)
	if len(got) != 1 {
		t.Fatalf("expected 1 event, got %d (%v)", len(got), eventTypes(got))
	}
	delta := got[0].(*events.StateDeltaEvent).Delta
	if len(delta) != 2 {
		t.Fatalf("expected 2 patches (prefixed keys filtered), got %+v", delta)
	}
	if delta[0].Path != "/counter" || delta[1].Path != "/username" {
		t.Errorf("paths: %q %q (expected sorted)", delta[0].Path, delta[1].Path)
	}
	if delta[0].Op != "add" || delta[1].Op != "add" {
		t.Errorf("ops: %q %q", delta[0].Op, delta[1].Op)
	}
	if v, _ := delta[0].Value.(int); v != 42 {
		t.Errorf("counter value: %v", delta[0].Value)
	}
}

func TestTranslator_StateDeltaNilValueBecomesRemove(t *testing.T) {
	tr := NewTranslator()
	ev := session.NewEvent("inv-state")
	ev.Author = "assistant"
	ev.Actions.StateDelta = map[string]any{"obsolete": nil}
	got := tr.Translate(ev)
	if len(got) != 1 {
		t.Fatalf("expected 1 event, got %d", len(got))
	}
	op := got[0].(*events.StateDeltaEvent).Delta[0]
	if op.Op != "remove" || op.Path != "/obsolete" {
		t.Errorf("op: %+v", op)
	}
}

func TestTranslator_StateDeltaJSONPointerEscaping(t *testing.T) {
	tr := NewTranslator()
	ev := session.NewEvent("inv-state")
	ev.Author = "assistant"
	ev.Actions.StateDelta = map[string]any{
		"a/b": 1, // / -> ~1
		"c~d": 2, // ~ -> ~0
	}
	got := tr.Translate(ev)
	delta := got[0].(*events.StateDeltaEvent).Delta
	if delta[0].Path != "/a~1b" || delta[1].Path != "/c~0d" {
		t.Errorf("escaped paths: %q %q", delta[0].Path, delta[1].Path)
	}
}

func TestTranslator_StateDeltaWithTextEmitsBoth(t *testing.T) {
	tr := NewTranslator()
	ev := session.NewEvent("inv-state-text")
	ev.Author = "assistant"
	ev.Actions.StateDelta = map[string]any{"x": 1}
	ev.LLMResponse = model.LLMResponse{
		Content: &genai.Content{Parts: []*genai.Part{{Text: "hi"}}},
		Partial: false,
	}
	got := tr.Translate(ev)
	want := []events.EventType{
		events.EventTypeStateDelta,
		events.EventTypeTextMessageStart,
		events.EventTypeTextMessageContent,
		events.EventTypeTextMessageEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_PredictStateEmittedBeforeFirstToolCall(t *testing.T) {
	tr := NewTranslatorWithPredictState([]PredictStateMapping{
		{StateKey: "city", Tool: "set_city", ToolArgument: "city"},
	})
	got := tr.Translate(makeToolCallEvent("call-1", "set_city", map[string]any{"city": "Paris"}))
	want := []events.EventType{
		events.EventTypeCustom, // PredictState
		events.EventTypeToolCallStart,
		events.EventTypeToolCallArgs,
		events.EventTypeToolCallEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
	custom := got[0].(*events.CustomEvent)
	if custom.Name != "PredictState" {
		t.Errorf("custom name: %q", custom.Name)
	}
	mappings, ok := custom.Value.([]PredictStateMapping)
	if !ok || len(mappings) != 1 || mappings[0].StateKey != "city" {
		t.Errorf("custom value shape: %+v", custom.Value)
	}
}

func TestTranslator_PredictStateEmittedOnlyOncePerToolPerRun(t *testing.T) {
	tr := NewTranslatorWithPredictState([]PredictStateMapping{
		{StateKey: "city", Tool: "set_city", ToolArgument: "city"},
	})
	tr.Translate(makeToolCallEvent("call-1", "set_city", map[string]any{"city": "Paris"}))
	got := tr.Translate(makeToolCallEvent("call-2", "set_city", map[string]any{"city": "Berlin"}))
	want := []events.EventType{
		events.EventTypeToolCallStart,
		events.EventTypeToolCallArgs,
		events.EventTypeToolCallEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("second call should not re-emit PredictState: got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_PredictStateNotEmittedForUnmappedTools(t *testing.T) {
	tr := NewTranslatorWithPredictState([]PredictStateMapping{
		{StateKey: "city", Tool: "set_city", ToolArgument: "city"},
	})
	got := tr.Translate(makeToolCallEvent("call-1", "other_tool", nil))
	want := []events.EventType{
		events.EventTypeToolCallStart,
		events.EventTypeToolCallArgs,
		events.EventTypeToolCallEnd,
	}
	if !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
}

func TestTranslator_DeduplicatesRepeatedFunctionCall(t *testing.T) {
	tr := NewTranslator()
	tr.Translate(makeToolCallEvent("dup-id", "set_color", map[string]any{"c": "red"}))
	got := tr.Translate(makeToolCallEvent("dup-id", "set_color", map[string]any{"c": "red"}))
	if got != nil {
		t.Fatalf("second emission of same call ID should be skipped, got %v", eventTypes(got))
	}
}

func TestTranslator_SuppressesEmptyResultForLongRunningCall(t *testing.T) {
	tr := NewTranslator()

	// First, the model-response event with the FunctionCall *and*
	// LongRunningToolIDs flagged.
	callEv := makeToolCallEvent("lr-1", "client_tool", map[string]any{})
	callEv.LongRunningToolIDs = []string{"lr-1"}
	got := tr.Translate(callEv)
	if want := []events.EventType{events.EventTypeToolCallStart, events.EventTypeToolCallArgs, events.EventTypeToolCallEnd}; !equalTypes(eventTypes(got), want) {
		t.Fatalf("call event: got %v want %v", eventTypes(got), want)
	}

	// Then the synthetic empty FunctionResponse adk-go fabricates for
	// long-running tools whose Run() returned nil. We expect this to be
	// suppressed entirely.
	respEv := session.NewEvent("inv-lr")
	respEv.Author = "assistant"
	respEv.LLMResponse = model.LLMResponse{
		Content: &genai.Content{
			Parts: []*genai.Part{{
				FunctionResponse: &genai.FunctionResponse{ID: "lr-1", Name: "client_tool"},
			}},
		},
	}
	if got := tr.Translate(respEv); got != nil {
		t.Fatalf("long-running empty response should be suppressed, got %v", eventTypes(got))
	}
}

func TestTranslator_PassesThroughNonLongRunningToolResult(t *testing.T) {
	// A backend tool that genuinely returns an empty result still emits
	// TOOL_CALL_RESULT — only long-running tools get suppressed.
	tr := NewTranslator()
	respEv := session.NewEvent("inv-br")
	respEv.Author = "assistant"
	respEv.LLMResponse = model.LLMResponse{
		Content: &genai.Content{
			Parts: []*genai.Part{{
				FunctionResponse: &genai.FunctionResponse{ID: "br-1", Name: "backend_tool", Response: map[string]any{"output": "ok"}},
			}},
		},
	}
	got := tr.Translate(respEv)
	if want := []events.EventType{events.EventTypeToolCallResult}; !equalTypes(eventTypes(got), want) {
		t.Fatalf("got %v want %v", eventTypes(got), want)
	}
}

func equalTypes(a, b []events.EventType) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
