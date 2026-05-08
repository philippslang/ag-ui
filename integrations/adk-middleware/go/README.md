# AG-UI ↔ Go ADK middleware (`aguiadk`)

Bridges Google's [Go ADK](https://google.golang.org/adk) to the
[AG-UI protocol](https://github.com/ag-ui-protocol/ag-ui). Mirrors the
Python sibling at [`integrations/adk-middleware/python`](../python).

> **Status:** Phases 1–4 MVP. Text streaming, tool calls (frontend +
> backend), tool round-trip, state deltas + snapshots, reasoning events,
> HITL via adk-go's native `RequestConfirmation`, and predictive state
> are all wired up and live-verified. Streaming-consolidation parity
> with the Python sibling is the only feature left from the original
> plan — and only worth doing if a real adk-go duplication is observed.

## Layout

```
pkg/aguiadk/        Library code: ADKAgent, translator, message conversion
cmd/server/         Demo HTTP+SSE server backed by Gemini
```

## Local development

The module uses `replace` directives that assume:

- This repo is checked out at any path.
- [`adk-go`](https://github.com/google/adk-go) is checked out as a sibling
  of this repo (e.g. `/some/where/ag-ui` and `/some/where/adk-go`).

Adjust the `replace` line for `google.golang.org/adk` in [`go.mod`](go.mod)
if your layout differs.

```bash
go test ./...
go build ./...
```

## Run the demo server

```bash
GOOGLE_API_KEY=... go run ./cmd/server
```

Then point an AG-UI client (e.g. the [Dojo](../../../apps/dojo)) at
`http://localhost:8000/`.

## Behavior matrix

| AG-UI feature                              | Status |
| ------------------------------------------ | ------ |
| `RUN_STARTED` / `RUN_FINISHED` / `RUN_ERROR` | ✅ done |
| `TEXT_MESSAGE_START` / `CONTENT` / `END`   | ✅ done (with delta dedup against streaming consolidation) |
| Multi-turn session continuity              | ✅ via adk-go in-memory session service |
| `TOOL_CALL_START` / `ARGS` / `END` (backend tools) | ✅ done |
| `TOOL_CALL_RESULT` (backend tools)         | ✅ done |
| Frontend tools (`input.Tools`)             | ✅ wrapped as `ClientProxyToolset`, long-running, with `SkipSummarization` |
| Tool round-trip (UI ↔ agent)               | ✅ done |
| `STATE_DELTA` (RFC 6902 JSON Patch)        | ✅ done |
| `STATE_SNAPSHOT` at run start              | ✅ done (requires `Config.SessionService` + `Config.AppName`) |
| `REASONING_START` / `MESSAGE_*` / `END`    | ✅ unit-tested (live verification deferred) |
| HITL via adk-go `RequestConfirmation`      | ✅ done — round-trip verified for both confirm and reject paths |
| Predictive state (`Config.PredictState` → CUSTOM event before tool call) | ✅ done, wire-format compatible with the Python sibling |
| Streaming-consolidation dedup (Python #742) | ❌ post-MVP — `computeDelta` already de-duplicates identical text across partial+final events; explicit suppression only needed if an adk-go-specific dup is observed in practice |

## Notes on adk-go vs Python ADK

- adk-go's `runner.Run` returns `iter.Seq2[*session.Event, error]` — pull-based
  iterator instead of Python's async generator. The middleware bridges this
  into a buffered channel of AG-UI events.
- HITL will use adk-go's first-class `tool.Context.RequestConfirmation` rather
  than Python's pending-tool-call workaround.
