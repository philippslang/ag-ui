package aguiadk

import (
	"encoding/json"
	"fmt"

	"google.golang.org/genai"

	"google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
)

// stateKeyClientTools is the session-state key under which the middleware
// stashes AG-UI client tools for the duration of one invocation. Using
// the temp: prefix scopes the entry to the current invocation per
// adk-go's session.KeyPrefixTemp semantics.
const stateKeyClientTools = "temp:aguiadk_client_tools"

// clientProxyTool wraps a single AG-UI client-side tool as an adk-go
// tool.Tool. It is long-running: Run returns immediately and marks the
// invocation as SkipSummarization so the runner exits after the LLM
// emits the function call. The actual tool result arrives on a
// subsequent run via a "tool" role message and is fed back as a
// FunctionResponse part.
type clientProxyTool struct {
	name        string
	description string
	parameters  any // raw JSON Schema from AG-UI Tool.Parameters
}

func (t *clientProxyTool) Name() string         { return t.name }
func (t *clientProxyTool) Description() string  { return t.description }
func (t *clientProxyTool) IsLongRunning() bool  { return true }

// Declaration satisfies the adk-go internal runnableTool interface
// (Tool + Declaration + Run). Because adk-go uses ParametersJsonSchema
// (raw JSON schema) we can pass AG-UI's Tool.Parameters straight through
// without converting to a typed *genai.Schema.
func (t *clientProxyTool) Declaration() *genai.FunctionDeclaration {
	decl := &genai.FunctionDeclaration{
		Name:        t.name,
		Description: t.description,
	}
	if t.parameters != nil {
		decl.ParametersJsonSchema = t.parameters
	}
	return decl
}

// Run is invoked synchronously by adk-go when the LLM emits a function
// call for this tool. We do not have the result yet — that comes from
// the AG-UI client on the next run. We mark the invocation as
// SkipSummarization which causes the runner's outer loop to treat the
// function-response event as final and exit, preventing the LLM from
// being called with an empty response.
func (t *clientProxyTool) Run(ctx tool.Context, args any) (map[string]any, error) {
	if actions := ctx.Actions(); actions != nil {
		actions.SkipSummarization = true
	}
	return nil, nil
}

// ProcessRequest implements the adk-go RequestProcessor interface used by
// LlmAgent.toolPreprocess. It registers this tool with the LLM request
// so the model can pick it. The body mirrors
// internal/toolinternal/toolutils.PackTool (which we cannot import).
func (t *clientProxyTool) ProcessRequest(ctx tool.Context, req *model.LLMRequest) error {
	if req.Tools == nil {
		req.Tools = make(map[string]any)
	}
	if _, ok := req.Tools[t.name]; ok {
		return fmt.Errorf("aguiadk: duplicate tool %q", t.name)
	}
	req.Tools[t.name] = t

	if req.Config == nil {
		req.Config = &genai.GenerateContentConfig{}
	}
	decl := t.Declaration()

	var bucket *genai.Tool
	for _, gt := range req.Config.Tools {
		if gt != nil && gt.FunctionDeclarations != nil {
			bucket = gt
			break
		}
	}
	if bucket == nil {
		req.Config.Tools = append(req.Config.Tools, &genai.Tool{
			FunctionDeclarations: []*genai.FunctionDeclaration{decl},
		})
	} else {
		bucket.FunctionDeclarations = append(bucket.FunctionDeclarations, decl)
	}
	return nil
}

// ClientProxyToolset is an adk-go Toolset that exposes whatever AG-UI
// client tools were attached to the current run. The middleware writes
// the tool list into session state under stateKeyClientTools just before
// invoking the runner; this toolset reads it back per invocation.
type ClientProxyToolset struct{}

// NewClientProxyToolset returns a toolset that should be added to the
// adk-go LlmAgent's Toolsets list at construction time. It is
// stateless and safe to share across runs.
func NewClientProxyToolset() *ClientProxyToolset {
	return &ClientProxyToolset{}
}

// Name implements tool.Toolset.
func (ts *ClientProxyToolset) Name() string { return "aguiadk-client-tools" }

// Tools implements tool.Toolset. It reads the JSON-encoded tool list
// from session state and wraps each entry as a clientProxyTool.
func (ts *ClientProxyToolset) Tools(ctx agent.ReadonlyContext) ([]tool.Tool, error) {
	state := ctx.ReadonlyState()
	if state == nil {
		return nil, nil
	}
	raw, err := state.Get(stateKeyClientTools)
	if err != nil {
		// No tools attached for this invocation — that's fine.
		return nil, nil
	}
	encoded, ok := raw.(string)
	if !ok || encoded == "" {
		return nil, nil
	}

	var declared []toolDecl
	if err := json.Unmarshal([]byte(encoded), &declared); err != nil {
		return nil, fmt.Errorf("aguiadk: decode client tools: %w", err)
	}

	out := make([]tool.Tool, 0, len(declared))
	for _, d := range declared {
		out = append(out, &clientProxyTool{
			name:        d.Name,
			description: d.Description,
			parameters:  d.Parameters,
		})
	}
	return out, nil
}

// toolDecl is the JSON shape we round-trip through session state. It
// mirrors types.Tool but keeps Parameters as a raw JSON value so we
// don't lose schema fidelity.
type toolDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// encodeToolsForState marshals an AG-UI tool list to the JSON shape
// stored in session state. It returns an empty string if there's
// nothing to send so the caller can skip writing the state key.
func encodeToolsForState(tools []toolFromAGUI) (string, error) {
	if len(tools) == 0 {
		return "", nil
	}
	out := make([]toolDecl, 0, len(tools))
	for _, t := range tools {
		var params json.RawMessage
		if t.Parameters != nil {
			b, err := json.Marshal(t.Parameters)
			if err != nil {
				return "", fmt.Errorf("aguiadk: marshal tool %q parameters: %w", t.Name, err)
			}
			params = b
		}
		out = append(out, toolDecl{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  params,
		})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("aguiadk: marshal client tools: %w", err)
	}
	return string(b), nil
}

// toolFromAGUI is the minimal subset of types.Tool the encoder needs.
// Defined here to avoid a struct copy when the caller has its own
// representation; agent.go converts types.Tool → toolFromAGUI inline.
type toolFromAGUI struct {
	Name        string
	Description string
	Parameters  any
}
