package aguiadk

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/adk/agent"
	"google.golang.org/adk/runner"
	"google.golang.org/adk/session"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/events"
	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
)

// ThreadState is the response shape for StateHandler. JSON tags match
// the Python sibling's /agents/state endpoint so UI clients can target
// either backend.
type ThreadState struct {
	ThreadID     string          `json:"threadId"`
	ThreadExists bool            `json:"threadExists"`
	State        map[string]any  `json:"state"`
	Messages     []types.Message `json:"messages"`
	Error        string          `json:"error,omitempty"`
}

// threadState looks up a thread's session and returns its filtered
// state plus message history. Unconfigured (no SessionService /
// AppName) or missing-session cases come back as ThreadExists=false.
func (a *ADKAgent) threadState(ctx context.Context, threadID string) ThreadState {
	out := ThreadState{
		ThreadID: threadID,
		State:    map[string]any{},
		Messages: []types.Message{},
	}
	if threadID == "" {
		out.Error = "threadId is required"
		return out
	}
	if a.cfg.SessionService == nil || a.cfg.AppName == "" {
		out.Error = "agent not configured for state retrieval (SessionService and AppName must be set)"
		return out
	}
	resp, err := a.cfg.SessionService.Get(ctx, &session.GetRequest{
		AppName:   a.cfg.AppName,
		UserID:    a.cfg.UserID,
		SessionID: threadID,
	})
	if err != nil || resp == nil || resp.Session == nil {
		return out
	}

	out.ThreadExists = true
	if state := resp.Session.State(); state != nil {
		for k, v := range state.All() {
			if strings.HasPrefix(k, "app:") || strings.HasPrefix(k, "user:") || strings.HasPrefix(k, "temp:") {
				continue
			}
			out.State[k] = v
		}
	}
	if evs := resp.Session.Events(); evs != nil {
		all := make([]*session.Event, 0, evs.Len())
		for ev := range evs.All() {
			all = append(all, ev)
		}
		out.Messages = EventsToMessages(all)
	}
	return out
}

// snapshotEvent returns a STATE_SNAPSHOT event built from the current
// session state, or nil if either the middleware is not configured for
// snapshots or the session has no surface-visible state. Prefixed keys
// (app: / user: / temp:) are filtered out, matching the behavior of
// stateDeltaPatches.
func (a *ADKAgent) snapshotEvent(ctx context.Context, threadID string) events.Event {
	if a.cfg.SessionService == nil || a.cfg.AppName == "" {
		return nil
	}
	resp, err := a.cfg.SessionService.Get(ctx, &session.GetRequest{
		AppName:   a.cfg.AppName,
		UserID:    a.cfg.UserID,
		SessionID: threadID,
	})
	if err != nil || resp == nil || resp.Session == nil {
		// Session doesn't exist yet (first run on this thread) — nothing
		// to snapshot.
		return nil
	}
	state := resp.Session.State()
	if state == nil {
		return nil
	}
	snapshot := map[string]any{}
	for k, v := range state.All() {
		if strings.HasPrefix(k, "app:") || strings.HasPrefix(k, "user:") || strings.HasPrefix(k, "temp:") {
			continue
		}
		snapshot[k] = v
	}
	if len(snapshot) == 0 {
		return nil
	}
	return events.NewStateSnapshotEvent(snapshot)
}

// buildRunOptions translates AG-UI request fields that need to reach the
// adk-go runner via session state into runner.RunOption values. Today
// this is just the client tools list, attached as a state delta on the
// user-message event.
func buildRunOptions(input *types.RunAgentInput) ([]runner.RunOption, error) {
	if len(input.Tools) == 0 {
		return nil, nil
	}
	tools := make([]toolFromAGUI, 0, len(input.Tools))
	for _, t := range input.Tools {
		tools = append(tools, toolFromAGUI{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.Parameters,
		})
	}
	encoded, err := encodeToolsForState(tools)
	if err != nil {
		return nil, err
	}
	if encoded == "" {
		return nil, nil
	}
	return []runner.RunOption{
		runner.WithStateDelta(map[string]any{
			stateKeyClientTools: encoded,
		}),
	}, nil
}

// DefaultUserID is used when the run input does not carry a user identifier.
// The Python middleware uses a similar fallback for unauthenticated demos.
const DefaultUserID = "ag-ui-user"

// Config configures an ADKAgent.
type Config struct {
	// Runner is the underlying adk-go runner. Required.
	Runner *runner.Runner

	// UserID is used when the run input does not specify one. Defaults to
	// DefaultUserID. The session service receives this together with the
	// AG-UI thread id (used as session id) to look up or create a session.
	UserID string

	// StreamingMode controls how adk-go yields LLM responses. Defaults to
	// agent.StreamingModeSSE so the UI sees text as it's generated.
	StreamingMode agent.StreamingMode

	// SessionService and AppName, when both supplied, enable a
	// STATE_SNAPSHOT event at run start so a UI can recover the current
	// state of an existing thread (useful on reconnect or new tab).
	// They must match the values used to construct Runner. The runner
	// does not expose its session service publicly, so the caller has
	// to thread it through here.
	SessionService session.Service
	AppName        string

	// PredictState declares per-tool predictive-state mappings. When
	// the agent emits a function call for a tool with mappings, the
	// middleware emits a "PredictState" CUSTOM event before the
	// TOOL_CALL_* events so the UI can optimistically update state
	// from streaming tool args. One emission per tool per run.
	PredictState []PredictStateMapping
}

// ADKAgent bridges an adk-go runner to the AG-UI protocol. One instance is
// safe to use across many concurrent runs; per-run state lives on the
// goroutine spawned by Run.
type ADKAgent struct {
	cfg Config
}

// New creates an ADKAgent. Returns an error if the config is incomplete.
func New(cfg Config) (*ADKAgent, error) {
	if cfg.Runner == nil {
		return nil, fmt.Errorf("aguiadk: Runner is required")
	}
	if cfg.UserID == "" {
		cfg.UserID = DefaultUserID
	}
	if cfg.StreamingMode == "" {
		cfg.StreamingMode = agent.StreamingModeSSE
	}
	return &ADKAgent{cfg: cfg}, nil
}

// Run executes one AG-UI run against the underlying adk-go runner and
// returns a channel of AG-UI events. The channel is buffered and closed
// once the run terminates (RUN_FINISHED or RUN_ERROR has been sent).
//
// The caller must drain the channel; abandoning it will block the
// goroutine on the channel send. The provided context cancels both the
// runner iteration and the channel writer.
func (a *ADKAgent) Run(ctx context.Context, input *types.RunAgentInput) <-chan events.Event {
	out := make(chan events.Event, 32)

	go func() {
		defer close(out)

		send := func(ev events.Event) bool {
			select {
			case <-ctx.Done():
				return false
			case out <- ev:
				return true
			}
		}

		if input == nil {
			send(events.NewRunErrorEvent("nil RunAgentInput"))
			return
		}

		if !send(events.NewRunStartedEvent(input.ThreadID, input.RunID)) {
			return
		}

		if snap := a.snapshotEvent(ctx, input.ThreadID); snap != nil {
			if !send(snap) {
				return
			}
		}

		userMsg, err := NextRunnerContent(input)
		if err != nil {
			send(events.NewRunErrorEvent(fmt.Sprintf("build runner content: %v", err)))
			return
		}
		if userMsg == nil {
			// Nothing to do — finish cleanly.
			send(events.NewRunFinishedEvent(input.ThreadID, input.RunID))
			return
		}

		runCfg := agent.RunConfig{StreamingMode: a.cfg.StreamingMode}
		tr := NewTranslatorWithPredictState(a.cfg.PredictState)

		opts, err := buildRunOptions(input)
		if err != nil {
			send(events.NewRunErrorEvent(err.Error()))
			return
		}

		seq := a.cfg.Runner.Run(ctx, a.cfg.UserID, input.ThreadID, userMsg, runCfg, opts...)
		for ev, runErr := range seq {
			if runErr != nil {
				send(events.NewRunErrorEvent(runErr.Error()))
				return
			}
			for _, out := range tr.Translate(ev) {
				if !send(out) {
					return
				}
			}
		}

		// Flush any open assistant message in case the stream ended on a
		// partial event.
		for _, out := range tr.Close() {
			if !send(out) {
				return
			}
		}

		send(events.NewRunFinishedEvent(input.ThreadID, input.RunID))
	}()

	return out
}
