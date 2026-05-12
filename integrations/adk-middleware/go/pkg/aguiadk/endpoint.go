package aguiadk

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/encoding/sse"
)

// Handler returns an http.Handler that decodes a RunAgentInput from the
// request body, invokes agent.Run, and streams AG-UI events back as
// Server-Sent Events. Only POST is accepted; other methods return 405.
//
// This is the Go counterpart of the Python sibling's
// add_adk_fastapi_endpoint helper. Mount it on whatever path your
// router uses, e.g.:
//
//	mux.Handle("/", aguiadk.Handler(agent))
//
// The Accept header drives content negotiation: "text/event-stream"
// (the default for browsers / EventSource clients) emits the SSE wire
// format; anything else falls back to the AG-UI Go SDK's encoder
// negotiation.
func Handler(agent *ADKAgent) http.Handler {
	return HandlerWithOptions(agent, HandlerOptions{})
}

// HandlerOptions tunes Handler. The zero value is fine for most uses.
type HandlerOptions struct {
	// Logger receives errors from the streaming pipeline. Nil falls
	// back to slog.Default().
	Logger *slog.Logger

	// ExtractState, when set, runs on each request before the agent is
	// invoked. The map it returns is merged into RunAgentInput.State
	// (request fields win over existing state). Use this to inject
	// per-request data like HTTP headers, auth tokens, or geo info.
	// Returning an error fails the request with 400.
	ExtractState func(*http.Request, *types.RunAgentInput) (map[string]any, error)
}

// HandlerWithOptions is the configurable variant of Handler.
func HandlerWithOptions(agent *ADKAgent, opts HandlerOptions) http.Handler {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	writer := sse.NewSSEWriter().WithLogger(logger)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
			return
		}

		var input types.RunAgentInput
		if err := json.Unmarshal(body, &input); err != nil {
			http.Error(w, "decode RunAgentInput: "+err.Error(), http.StatusBadRequest)
			return
		}

		if opts.ExtractState != nil {
			extracted, err := opts.ExtractState(r, &input)
			if err != nil {
				http.Error(w, "extract state: "+err.Error(), http.StatusBadRequest)
				return
			}
			input.State = mergeState(input.State, extracted)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		// Tell common reverse proxies (nginx, Cloud Run frontend) not to
		// buffer the stream. Without this, idle pings can be coalesced
		// and clients see chunks arrive in bursts.
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		accept := r.Header.Get("Accept")
		ctx := r.Context()
		for ev := range agent.Run(ctx, &input) {
			var werr error
			if accept == "" || strings.Contains(accept, "text/event-stream") {
				werr = writer.WriteEvent(ctx, w, ev)
			} else {
				werr = writer.WriteEventWithNegotiation(ctx, w, ev, accept)
			}
			if werr != nil {
				logger.ErrorContext(ctx, "write SSE event", "err", werr)
				return
			}
		}
	})
}

// mergeState returns a map containing existing entries with extracted
// entries overlaid on top. existing may be a map[string]any (the
// common case after JSON decoding) or nil — anything else passes
// through unchanged.
func mergeState(existing any, extracted map[string]any) any {
	if len(extracted) == 0 {
		return existing
	}
	out := map[string]any{}
	if m, ok := existing.(map[string]any); ok {
		for k, v := range m {
			out[k] = v
		}
	}
	for k, v := range extracted {
		out[k] = v
	}
	return out
}

// StateHandler returns an http.Handler that exposes the current state
// and message history for a thread without starting a new run. It
// mirrors the Python sibling's POST /agents/state endpoint and is
// useful for UIs that join a session mid-flight (e.g. fresh tab,
// reconnect, sidebar history).
//
// The agent's Config must have SessionService and AppName set;
// otherwise the handler responds with threadExists=false plus an
// "error" field explaining the missing config.
//
// Request body:  {"threadId": "..."}
// Response body: {"threadId": "...", "threadExists": bool, "state": {...}, "messages": [...]}
func StateHandler(agent *ADKAgent) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ThreadID string `json:"threadId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "decode body: "+err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")

		resp := agent.threadState(r.Context(), req.ThreadID)
		_ = json.NewEncoder(w).Encode(resp)
	})
}

// HeaderExtractor returns an ExtractState function that copies the
// named HTTP request headers into a "headers" key on the run state,
// e.g. {"headers": {"authorization": "Bearer ..."}}. Useful for
// surfacing auth tokens or trace IDs to the agent without leaking
// raw HTTP plumbing into application code.
func HeaderExtractor(headerNames ...string) func(*http.Request, *types.RunAgentInput) (map[string]any, error) {
	wanted := make([]string, len(headerNames))
	copy(wanted, headerNames)
	return func(r *http.Request, _ *types.RunAgentInput) (map[string]any, error) {
		headers := map[string]any{}
		for _, h := range wanted {
			if v := r.Header.Get(h); v != "" {
				headers[strings.ToLower(h)] = v
			}
		}
		if len(headers) == 0 {
			return nil, nil
		}
		return map[string]any{"headers": headers}, nil
	}
}
