# Plan: Go ADK ↔ AG-UI Middleware

## Context

The repo already ships a Python middleware at [integrations/adk-middleware/python/](integrations/adk-middleware/python/) that wraps Google's Python ADK for the AG-UI protocol (~6,500 LOC, 60 test files). Google now publishes a Go port of ADK at [google.golang.org/adk](https://github.com/google/adk-go), and the user wants to know whether a parallel Go middleware is feasible.

**Verdict: highly feasible.** Every Python-ADK abstraction the middleware leans on has a direct Go counterpart, an AG-UI Go SDK already exists in this repo, and there is precedent for Go integrations.

**Scope choice (per user):** the Go middleware should lean on adk-go's *native* HITL / long-running / confirmation primitives rather than re-porting Python's pending-tool-call workarounds. Some semantic divergence from `ag-ui-adk` is acceptable; AG-UI wire-protocol behavior must still match.

---

## Feasibility findings

### What we get for free

- **AG-UI Go SDK already exists** at [sdks/community/go/](sdks/community/go/): full event types (TEXT_MESSAGE_*, TOOL_CALL_*, RUN_*, STATE_*, REASONING_*), `RunAgentInput`, message/role types, JSON+SSE encoders, validation. Nothing protocol-side needs to be built.
- **Precedent**: [integrations/community/genkit/go/](integrations/community/genkit/go/) shows the exact pattern (framework events → AG-UI events, HTTP/SSE endpoint, examples).
- **adk-go is mature**: v1.2.0, active (~100 commits in last 3 months), Apache-2.0, module path `google.golang.org/adk`, Go 1.25.

### Python-ADK abstractions vs adk-go equivalents

| Need | Python | adk-go | Notes |
|---|---|---|---|
| Agent | `BaseAgent`, `LlmAgent` | `agent.Agent` interface | direct |
| Runner | `Runner.run_async()` async-gen | `runner.Run() iter.Seq2[*Event, error]` | iterator instead of async-gen — simpler |
| Session/State | `BaseSessionService`, `State` | `session.SessionService`, `session.State` | direct |
| Tool / Toolset | `BaseTool`, `BaseToolset` | `tool.Tool`, `tool.Toolset`, `functiontool.New[Args,Result]` | generics replace dynamic wrapping |
| Long-running tools | `is_long_running=True` | `IsLongRunning() bool` + `LongRunningToolIDs` on event | direct |
| HITL confirmation | pending-tool-call tracking in session state | `tool.Context.RequestConfirmation` natively | adk-go is *cleaner* |
| Event payload | `Event` w/ `Content`, `actions.state_delta`, `partial`, `turn_complete` | `session.Event` (embeds `LLMResponse`) w/ `Content`, `Actions`, `Partial`, `TurnComplete` | direct |
| Streaming chunks | `partial=True/False` | same flag | direct |
| State delta / snapshot | `actions.state_delta` (RFC 6902) / `state_snapshot` | same fields on `EventActions` | direct |
| Reasoning / thoughts | `Part.thought=True` | `genai.Part.Thought` | direct (both use google.golang.org/genai types) |

### Reference for event translation

[server/adka2a/v2/](https://github.com/google/adk-go/tree/main/server/adka2a/v2) inside adk-go already converts ADK events to the A2A protocol — different protocol, same shape of problem. Read its `executor.go` and `processor.go` as the Go-idiomatic template before writing the AG-UI translator.

---

## Proposed architecture

Mirror the Python module layout under [integrations/adk-middleware/go/](integrations/adk-middleware/go/):

```
integrations/adk-middleware/go/
  go.mod                           // module github.com/ag-ui-protocol/...
  pkg/agukadk/
    agent.go                       // ADKAgent: implements AG-UI run loop
    translator.go                  // session.Event → AG-UI events  (the meat)
    session_manager.go             // wraps session.SessionService + cleanup
    client_proxy_tool.go           // AG-UI client tool → adk-go tool.Tool (long-running)
    client_proxy_toolset.go        // per-request toolset
    request_state.go               // temp: scoped state wrapper
    serialization.go               // tool arg/result helpers
    config.go                      // PredictState config
  cmd/server/
    main.go                        // net/http or chi server, SSE endpoint
  examples/
    agentic_chat/                  // mirrors the Python examples
    human_in_the_loop/
    predictive_state_updates/
    shared_state/
    tool_based_generative_ui/
    backend_tool_rendering/
  README.md
```

### Critical mapping decisions

1. **Iterator vs async-gen**: `runner.Run()` returns `iter.Seq2[*session.Event, error]`. The translator becomes a single `for ev, err := range it { … }` loop that pushes AG-UI events into a `chan ag.Event` (the SSE writer drains it). No goroutine pool, no asyncio.Queue.

2. **HITL / long-running tools — use adk-go natively, *not* the Python workaround.**
   The Python middleware tracks pending tool calls in session state and reconciles SSE-partial vs persisted call IDs on the next `RunAgentInput` (the `lro_tool_call_id_remap` machinery in [adk_agent.py:615-788](integrations/adk-middleware/python/src/ag_ui_adk/adk_agent.py)). That code exists because the Python ADK's tool-confirmation story landed late.
   adk-go has first-class primitives — adopt them directly:
   - **Client-executed tools** wrap as `tool.Tool` with `IsLongRunning()=true`. adk-go already emits `LongRunningToolIDs` on the event; map those into `TOOL_CALL_*` and stop emitting until the next run brings a `FunctionResponse` for that ID. No remap table needed.
   - **HITL approvals** use `tool.Context.RequestConfirmation` rather than synthetic confirm tools + pending-call lists. AG-UI sees a `TOOL_CALL_*` for the confirmation; the next `RunAgentInput` carries the user's decision; `ToolConfirmation()` consumes it on the adk-go side.
   - Drop the `pending_tool_calls` session-state key, the HITL stale-session cleanup, and the LRO id remap entirely.

3. **State injection**: Python wraps the session service with `RequestStateSessionService` to inject `temp:`-prefixed keys per request. In Go, wrap `session.SessionService` with a decorator that overrides `Get`/`AppendEvent` to splice in request-scoped state.

4. **Streaming dedup**: keep the Python issue-#742 logic (suppress duplicate final `TEXT_MESSAGE_*` after streaming) **only if** adk-go exhibits the same double-emit. Verify against a real Gemini run before porting; if the iterator is already deduped, leave it out.

5. **Predictive state**: copy `config.py`'s `PredictState` mapping verbatim; emit `CUSTOM` event before `TOOL_CALL_START`; merge into pre-`RUN_FINISHED` `STATE_SNAPSHOT`.

6. **Transport**: `net/http` + `Accept: text/event-stream` negotiation, manual SSE writer using the AG-UI Go SDK encoders. No FastAPI/sse-starlette analog needed — the SDK's `pkg/encoding/sse` covers it.

---

## Scope phases

**Phase 1 — MVP (feasibility-prover, ~600–900 LOC)**
- `ADKAgent.Run()` iterator → AG-UI event channel
- Event translator: TEXT_MESSAGE_*, TOOL_CALL_* (non-streaming args), RUN_STARTED/FINISHED, STATE_SNAPSHOT
- Single in-memory session service, no cleanup
- One example (`agentic_chat`)
- Verify against the Dojo

**Phase 2 — Tool round-trip (~+300 LOC, smaller than Python because no remap)**
- `ClientProxyTool` with `IsLongRunning()=true`; consume `LongRunningToolIDs` from events
- Streaming TOOL_CALL_ARGS
- HITL example built on `tool.Context.RequestConfirmation`

**Phase 3 — State + reasoning (~+400 LOC)**
- STATE_DELTA (JSON Patch), predictive state, REASONING_*
- `temp:` request-scoped state wrapper
- `predictive_state_updates`, `shared_state` examples

**Phase 4 — Production polish (~+250 LOC)**
- Session cleanup goroutine, per-user limits
- Streaming dedup *only if* observed in adk-go
- Backend-tool rendering example, generative-UI example
- Test suite roughly tracking Python's test layout

Total: ~1,400–1,700 LOC, plus tests + examples. Less than Python both because Go's iterators replace asyncio scaffolding and because adk-go's native HITL/LRO removes ~400 LOC of Python-specific reconciliation code.

---

## Risks / open questions

- **adk-go API stability**: v1.2.0 but still moving fast (~100 commits / 3 months). Pin a minimum version and feature-detect rather than tracking head.
- **Streaming function-call args**: Python relies on ADK 1.24+ `FunctionCall.partial_args`. Need to confirm adk-go exposes the same incremental shape — if not, fall back to emitting `TOOL_CALL_ARGS` once at end.
- **HITL semantic divergence (intentional)**: An AG-UI client written against the Python middleware expects synthetic `confirm_*` tool calls + pending-call replay. The Go middleware will instead surface adk-go's `RequestConfirmation` as a normal `TOOL_CALL_*`. Document this as an intentional difference; the Dojo demos may need a small per-language switch.
- **Module path / publish target**: Python middleware is on PyPI as `ag-ui-adk`. Need to decide Go module name (`github.com/ag-ui-protocol/adk-middleware-go`?) before writing `go.mod`.
- **adka2a/v2 reuse**: adk-go's A2A executor is the closest reference for event translation. Worth deciding whether to vendor/copy patterns from it or import any internal helpers (most are unexported, so likely copy).

---

## Verification

1. `go build ./...` and `go test ./...` from `integrations/adk-middleware/go/`.
2. Run `cmd/server` against the AG-UI Dojo ([apps/dojo/](apps/dojo/)) — point a Dojo demo at the local Go endpoint, exercise each example.
3. Cross-check event traces against the Python middleware on the same input: run both servers, capture SSE for an identical `RunAgentInput`, diff event sequences (modulo IDs/timestamps).
4. HITL: trigger a confirmation tool, ensure the tool result resumes the run.
5. Long-running: kill+resume across two `RunAgentInput` calls with the same `thread_id`, verify state continuity.
