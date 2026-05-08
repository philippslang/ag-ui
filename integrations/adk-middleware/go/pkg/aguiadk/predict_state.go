package aguiadk

// PredictStateMapping declares how the UI should optimistically update
// state from a tool call's arguments before the tool actually runs.
//
// When the agent emits a function call for ToolName, the middleware
// emits a "PredictState" CUSTOM event listing the mapping(s). The UI
// reads the streaming tool args, picks out ToolArgument, and applies
// it to StateKey for a snappy preview.
//
// JSON tags use snake_case to match the wire format the Python sibling
// emits — UIs can interop with both middlewares.
type PredictStateMapping struct {
	StateKey     string `json:"state_key"`
	Tool         string `json:"tool"`
	ToolArgument string `json:"tool_argument"`
}

// indexPredictState groups mappings by tool name. Returns nil if the
// input is empty so callers can fast-path the no-config case.
func indexPredictState(mappings []PredictStateMapping) map[string][]PredictStateMapping {
	if len(mappings) == 0 {
		return nil
	}
	out := make(map[string][]PredictStateMapping, len(mappings))
	for _, m := range mappings {
		if m.Tool == "" {
			continue
		}
		out[m.Tool] = append(out[m.Tool], m)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
