package aguiadk

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/genai"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/events"
	"google.golang.org/adk/session"
)

// Translator converts adk-go session events into AG-UI events for a single
// run. It is stateful (tracks the currently-open assistant text message,
// emitted call IDs, and long-running call IDs) and must not be shared
// across runs.
//
// Phase 2 scope: text + function calls (TOOL_CALL_START/ARGS/END) +
// function responses (TOOL_CALL_RESULT). State deltas, reasoning, and
// predictive state still land in a later phase.
type Translator struct {
	openMessageID string
	emittedText   string

	// Reasoning (genai.Part.Thought=true) message in flight.
	openReasoningID string
	emittedThought  string

	// emittedCallIDs deduplicates TOOL_CALL_* emissions when the same
	// FunctionCall surfaces in both a partial and the final consolidated
	// event from adk-go.
	emittedCallIDs map[string]bool

	// longRunningIDs tracks call IDs that adk-go has flagged as long
	// running. These have a synthetic empty FunctionResponse event
	// (because our Run() returns nil) which we suppress so the UI
	// doesn't see a fake result.
	longRunningIDs map[string]bool

	// predictStateByTool indexes PredictStateMapping entries by tool
	// name. Nil if no mappings were configured.
	predictStateByTool map[string][]PredictStateMapping

	// emittedPredictState dedupes "PredictState" CUSTOM events to one
	// per tool name per run.
	emittedPredictState map[string]bool
}

// NewTranslator returns a fresh translator with no open message and
// no predictive-state mappings.
func NewTranslator() *Translator {
	return NewTranslatorWithPredictState(nil)
}

// NewTranslatorWithPredictState returns a fresh translator configured
// with the given predictive-state mappings. Pass nil for none.
func NewTranslatorWithPredictState(predictState []PredictStateMapping) *Translator {
	return &Translator{
		emittedCallIDs:      map[string]bool{},
		longRunningIDs:      map[string]bool{},
		predictStateByTool:  indexPredictState(predictState),
		emittedPredictState: map[string]bool{},
	}
}

// Translate maps a single adk-go event to zero or more AG-UI events.
//
// Within an event, parts are emitted in this order: text first (as delta
// updates to an open message), then any function calls or function
// responses with the text message closed beforehand. This matches how
// Gemini emits events that mix a final text reply with a tool call.
//
// Events authored by "user" are echoes of the input message and are skipped.
func (t *Translator) Translate(ev *session.Event) []events.Event {
	if ev == nil || ev.Author == "user" {
		return nil
	}

	out := make([]events.Event, 0, 4)

	// Record long-running call IDs so we can suppress the synthetic
	// empty FunctionResponse adk-go fabricates after our Run() returns.
	for _, id := range ev.LongRunningToolIDs {
		t.longRunningIDs[id] = true
	}

	// 0. State delta — emit before everything else so the UI sees state
	// changes alongside (or just before) the events that triggered them.
	if patches := stateDeltaPatches(ev.Actions.StateDelta); len(patches) > 0 {
		out = append(out, events.NewStateDeltaEvent(patches))
	}

	// 0b. Reasoning (Thought parts). Emit before regular text so the UI
	// can render the chain-of-thought, then transition to the answer.
	out = append(out, t.translateReasoning(ev)...)

	// 1. Text deltas / message lifecycle. translateText also closes any
	// open reasoning message before opening a text one.
	out = append(out, t.maybeCloseReasoningForVisible(ev)...)
	out = append(out, t.translateText(ev)...)

	// 2. Function calls and responses. Either implicitly close any open
	// text message because text + tool-call output should not interleave
	// in the UI.
	if ev.LLMResponse.Content != nil {
		for _, p := range ev.LLMResponse.Content.Parts {
			if p == nil {
				continue
			}
			switch {
			case p.FunctionCall != nil:
				if t.emittedCallIDs[p.FunctionCall.ID] {
					// Skip duplicate (partial + final consolidated event).
					continue
				}
				out = append(out, t.flushOpenText()...)
				if predict := t.predictStateEvent(p.FunctionCall.Name); predict != nil {
					out = append(out, predict)
				}
				out = append(out, toolCallEvents(p.FunctionCall)...)
				if p.FunctionCall.ID != "" {
					t.emittedCallIDs[p.FunctionCall.ID] = true
				}
			case p.FunctionResponse != nil:
				if t.longRunningIDs[p.FunctionResponse.ID] {
					// adk-go fabricates this empty response for long-running
					// tools whose Run() returned nil. The real result will
					// arrive on the next runner.Run via a tool message.
					continue
				}
				out = append(out, t.flushOpenText()...)
				out = append(out, toolResultEvents(p.FunctionResponse)...)
			}
		}
	}

	// 3. Close the text message on the final event of the turn, if it's
	// still open after tool events haven't already closed it.
	if !ev.LLMResponse.Partial && t.openMessageID != "" {
		out = append(out, events.NewTextMessageEndEvent(t.openMessageID))
		t.resetText()
	}

	if len(out) == 0 {
		return nil
	}
	return out
}

// translateReasoning handles thought parts (genai.Part.Thought=true) by
// emitting REASONING_START / REASONING_MESSAGE_START / CONTENT / END
// events parallel to the text lifecycle.
func (t *Translator) translateReasoning(ev *session.Event) []events.Event {
	thought := extractThought(ev)
	if thought == "" && t.openReasoningID == "" {
		return nil
	}
	out := make([]events.Event, 0, 3)

	if thought != "" && t.openReasoningID == "" {
		t.openReasoningID = uuid.NewString()
		out = append(out,
			events.NewReasoningStartEvent(t.openReasoningID),
			events.NewReasoningMessageStartEvent(t.openReasoningID, "assistant"),
		)
	}

	if thought != "" && t.openReasoningID != "" {
		delta := computeDelta(t.emittedThought, thought)
		if delta != "" {
			out = append(out, events.NewReasoningMessageContentEvent(t.openReasoningID, delta))
			t.emittedThought += delta
		}
	}
	return out
}

// maybeCloseReasoningForVisible closes an open reasoning message if the
// event also carries non-thought visible content (text, function call,
// or function response). The model has finished thinking and is now
// emitting the answer.
func (t *Translator) maybeCloseReasoningForVisible(ev *session.Event) []events.Event {
	if t.openReasoningID == "" {
		return nil
	}
	if !hasVisibleContent(ev) {
		return nil
	}
	return t.closeReasoning()
}

func (t *Translator) closeReasoning() []events.Event {
	if t.openReasoningID == "" {
		return nil
	}
	id := t.openReasoningID
	t.openReasoningID = ""
	t.emittedThought = ""
	return []events.Event{
		events.NewReasoningMessageEndEvent(id),
		events.NewReasoningEndEvent(id),
	}
}

func hasVisibleContent(ev *session.Event) bool {
	if ev.LLMResponse.Content == nil {
		return false
	}
	for _, p := range ev.LLMResponse.Content.Parts {
		if p == nil || p.Thought {
			continue
		}
		if p.Text != "" || p.FunctionCall != nil || p.FunctionResponse != nil {
			return true
		}
	}
	return false
}

// extractThought concatenates all Thought=true text parts of an event.
func extractThought(ev *session.Event) string {
	if ev.LLMResponse.Content == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range ev.LLMResponse.Content.Parts {
		if p == nil || !p.Thought {
			continue
		}
		if p.Text != "" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// translateText handles the text-streaming portion of an event.
func (t *Translator) translateText(ev *session.Event) []events.Event {
	text := extractText(ev)
	if text == "" && t.openMessageID == "" {
		return nil
	}

	out := make([]events.Event, 0, 2)

	if text != "" && t.openMessageID == "" {
		t.openMessageID = uuid.NewString()
		out = append(out, events.NewTextMessageStartEvent(t.openMessageID))
	}

	if text != "" && t.openMessageID != "" {
		delta := computeDelta(t.emittedText, text)
		if delta != "" {
			out = append(out, events.NewTextMessageContentEvent(t.openMessageID, delta))
			t.emittedText += delta
		}
	}

	return out
}

// flushOpenText returns a TEXT_MESSAGE_END for the currently open text
// message (if any) and clears the text state. Used to interleave text
// before tool events.
func (t *Translator) flushOpenText() []events.Event {
	if t.openMessageID == "" {
		return nil
	}
	out := []events.Event{events.NewTextMessageEndEvent(t.openMessageID)}
	t.resetText()
	return out
}

func (t *Translator) resetText() {
	t.openMessageID = ""
	t.emittedText = ""
}

// Close flushes any open assistant message and reasoning message. Call
// once at the end of a run to guarantee TEXT_MESSAGE_END / REASONING_*
// closure events for streams that end without a non-partial event (e.g.
// on early termination).
func (t *Translator) Close() []events.Event {
	out := t.closeReasoning()
	out = append(out, t.flushOpenText()...)
	if len(out) == 0 {
		return nil
	}
	return out
}

// extractText concatenates all text parts of an event's content. Thought
// parts are skipped — reasoning lands in a later phase.
func extractText(ev *session.Event) string {
	if ev.LLMResponse.Content == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range ev.LLMResponse.Content.Parts {
		if p == nil || p.Thought {
			continue
		}
		if p.Text != "" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// computeDelta returns the suffix of newText that hasn't been emitted yet.
// If newText doesn't extend prevText we return "" rather than risk duplicate
// output in the UI.
func computeDelta(prevText, newText string) string {
	if prevText == "" {
		return newText
	}
	if newText == prevText {
		return ""
	}
	if strings.HasPrefix(newText, prevText) {
		return newText[len(prevText):]
	}
	return ""
}

// toolCallEvents emits TOOL_CALL_START, TOOL_CALL_ARGS, TOOL_CALL_END for a
// single function call. Gemini today does not stream partial function-call
// args, so we emit the full args payload as one TOOL_CALL_ARGS frame.
func toolCallEvents(fc *genai.FunctionCall) []events.Event {
	if fc == nil {
		return nil
	}
	id := fc.ID
	if id == "" {
		// Adk-go's runner usually populates IDs (the "adk-" prefix). If we
		// somehow get one without, mint a stable UUID so the UI can still
		// match a future result event.
		id = uuid.NewString()
	}

	args := "{}"
	if len(fc.Args) > 0 {
		if encoded, err := json.Marshal(fc.Args); err == nil {
			args = string(encoded)
		}
	}

	return []events.Event{
		events.NewToolCallStartEvent(id, fc.Name),
		events.NewToolCallArgsEvent(id, args),
		events.NewToolCallEndEvent(id),
	}
}

// predictStateEvent returns a "PredictState" CUSTOM event for the
// given tool name if it has predictive-state mappings configured and
// hasn't been emitted yet during this run. Returns nil otherwise. The
// event payload is a list of mapping objects so the UI can read tool
// args incrementally and apply them to state.
func (t *Translator) predictStateEvent(toolName string) events.Event {
	if len(t.predictStateByTool) == 0 || toolName == "" {
		return nil
	}
	if t.emittedPredictState[toolName] {
		return nil
	}
	mappings := t.predictStateByTool[toolName]
	if len(mappings) == 0 {
		return nil
	}
	t.emittedPredictState[toolName] = true
	return events.NewCustomEvent("PredictState", events.WithValue(mappings))
}

// stateDeltaPatches converts an adk-go EventActions.StateDelta map into a
// list of RFC 6902 JSON Patch operations suitable for an AG-UI
// StateDeltaEvent. Prefixed keys (app:, user:, temp:) are filtered out
// because they are scoped state internal to adk-go and should not leak
// into the UI's state model.
//
// nil values become "remove" ops; everything else becomes "add", which
// per RFC 6902 also replaces an existing value at the target path.
func stateDeltaPatches(delta map[string]any) []events.JSONPatchOperation {
	if len(delta) == 0 {
		return nil
	}
	keys := make([]string, 0, len(delta))
	for k := range delta {
		if strings.HasPrefix(k, "app:") || strings.HasPrefix(k, "user:") || strings.HasPrefix(k, "temp:") {
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil
	}
	// Stable order so the wire output is deterministic and tests are
	// less brittle.
	slices.Sort(keys)

	out := make([]events.JSONPatchOperation, 0, len(keys))
	for _, k := range keys {
		path := "/" + jsonPointerEscape(k)
		v := delta[k]
		if v == nil {
			out = append(out, events.JSONPatchOperation{Op: "remove", Path: path})
			continue
		}
		out = append(out, events.JSONPatchOperation{Op: "add", Path: path, Value: v})
	}
	return out
}

// jsonPointerEscape escapes a JSON Pointer reference token per RFC 6901.
// "~" must become "~0" and "/" must become "~1".
func jsonPointerEscape(s string) string {
	if !strings.ContainsAny(s, "~/") {
		return s
	}
	r := strings.NewReplacer("~", "~0", "/", "~1")
	return r.Replace(s)
}

// toolResultEvents emits TOOL_CALL_RESULT for a function response part.
// adk-go produces these for backend tools the runner has executed; for
// frontend tools (long-running) results arrive as user-supplied tool
// messages on a subsequent run, not as response parts.
func toolResultEvents(fr *genai.FunctionResponse) []events.Event {
	if fr == nil || fr.ID == "" {
		return nil
	}

	content := "{}"
	if len(fr.Response) > 0 {
		if encoded, err := json.Marshal(fr.Response); err == nil {
			content = string(encoded)
		}
	}

	return []events.Event{
		events.NewToolCallResultEvent(uuid.NewString(), fr.ID, content),
	}
}
