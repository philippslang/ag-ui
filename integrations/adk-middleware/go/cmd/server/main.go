// Command server runs an HTTP/SSE endpoint that bridges an adk-go agentic_chat
// agent to the AG-UI protocol. It is the Go counterpart of the Python example
// at integrations/adk-middleware/python/examples/server/api/agentic_chat.py.
//
// Usage:
//
//	GOOGLE_API_KEY=... go run ./cmd/server
//
// Then point an AG-UI client (e.g. the Dojo) at http://localhost:8000/.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"google.golang.org/adk/agent"
	"google.golang.org/adk/agent/llmagent"
	"google.golang.org/adk/model/gemini"
	"google.golang.org/adk/runner"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"

	"github.com/ag-ui-protocol/ag-ui/integrations/adk-middleware/go/pkg/aguiadk"
	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/encoding/sse"
)

const (
	defaultModel = "gemini-2.5-flash"
	defaultPort  = "8000"
	appName      = "ag-ui-adk-demo"
)

const chatInstruction = `You are a helpful assistant. Help users by answering their questions and assisting with their needs.
- If the user greets you, please greet them back specifically with "Hello".
- If the user greets you and does not make any request, greet them and ask "how can I assist you?"
- If the user makes a statement without making a request, respond conversationally about it, mentioning the topic directly.
- If the user asks a question, answer it using prior context when possible without saying you cannot look it up.
- If the user asks you to remember something (a favorite color, name, etc.), call the remember_fact tool to store it.
- If the user asks you to delete a record by id, call the delete_record tool. It will ask the user to confirm first.
- If the user tells you their name, call the set_user_name tool with that name.`

// SetUserNameArgs is the input for the set_user_name backend tool.
type SetUserNameArgs struct {
	Name string `json:"name" jsonschema:"the user's name"`
}

// SetUserNameResult is the output for set_user_name.
type SetUserNameResult struct {
	OK bool `json:"ok"`
}

// setUserName writes its name argument into session state under the
// fixed key "user_name". It pairs with a PredictStateMapping in the
// middleware config so the UI can update optimistically while the
// tool args are still streaming.
func setUserName(ctx tool.Context, args SetUserNameArgs) (SetUserNameResult, error) {
	ctx.Actions().StateDelta["user_name"] = args.Name
	return SetUserNameResult{OK: true}, nil
}

// RememberArgs is the input for the remember_fact backend tool.
type RememberArgs struct {
	Key   string `json:"key" jsonschema:"a short identifier for the fact, e.g. favoriteColor or name"`
	Value string `json:"value" jsonschema:"the value to remember"`
}

// RememberResult is the output for the remember_fact backend tool.
type RememberResult struct {
	OK bool `json:"ok"`
}

// rememberFact mutates session state under the given key. The key is
// stored unprefixed so the AG-UI translator surfaces it as a STATE_DELTA
// to the client. (Prefixed keys like "app:" / "user:" / "temp:" are
// filtered out — see translator.stateDeltaPatches.)
func rememberFact(ctx tool.Context, args RememberArgs) (RememberResult, error) {
	ctx.Actions().StateDelta[args.Key] = args.Value
	return RememberResult{OK: true}, nil
}

// DeleteRecordArgs is the input for the delete_record HITL tool.
type DeleteRecordArgs struct {
	ID int `json:"id" jsonschema:"the numeric id of the record to delete"`
}

// DeleteRecordResult is the output for delete_record.
type DeleteRecordResult struct {
	Deleted int  `json:"deleted,omitempty"`
	OK      bool `json:"ok"`
}

// deleteRecord demonstrates HITL: on first invocation it asks the user
// to confirm via ctx.RequestConfirmation. adk-go emits a synthetic
// adk_request_confirmation FunctionCall (long-running) so the run
// pauses. On the next run, after the client has sent back a
// FunctionResponse with {"confirmed": bool}, adk-go re-invokes this
// handler with ctx.ToolConfirmation() populated.
func deleteRecord(ctx tool.Context, args DeleteRecordArgs) (DeleteRecordResult, error) {
	if c := ctx.ToolConfirmation(); c != nil {
		if !c.Confirmed {
			return DeleteRecordResult{}, fmt.Errorf("user declined deletion of record %d", args.ID)
		}
		// (Pretend to) delete the record.
		return DeleteRecordResult{Deleted: args.ID, OK: true}, nil
	}
	if err := ctx.RequestConfirmation(
		fmt.Sprintf("About to delete record %d. Approve?", args.ID),
		map[string]any{"id": args.ID},
	); err != nil {
		return DeleteRecordResult{}, err
	}
	ctx.Actions().SkipSummarization = true
	return DeleteRecordResult{}, tool.ErrConfirmationRequired
}

func main() {
	apiKey := os.Getenv("GOOGLE_API_KEY")
	if apiKey == "" {
		log.Fatal("GOOGLE_API_KEY is required")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = defaultPort
	}

	ctx := context.Background()

	model, err := gemini.NewModel(ctx, defaultModel, &genai.ClientConfig{APIKey: apiKey})
	if err != nil {
		log.Fatalf("create gemini model: %v", err)
	}

	rememberTool, err := functiontool.New(functiontool.Config{
		Name:        "remember_fact",
		Description: "Remember a fact about the user under a given key. Use this whenever the user asks you to remember something.",
	}, rememberFact)
	if err != nil {
		log.Fatalf("create remember_fact tool: %v", err)
	}

	deleteRecordTool, err := functiontool.New(functiontool.Config{
		Name:        "delete_record",
		Description: "Delete a record by numeric id. Requires user confirmation before the deletion proceeds.",
	}, deleteRecord)
	if err != nil {
		log.Fatalf("create delete_record tool: %v", err)
	}

	setUserNameTool, err := functiontool.New(functiontool.Config{
		Name:        "set_user_name",
		Description: "Record the user's name. Use this whenever the user tells you their name.",
	}, setUserName)
	if err != nil {
		log.Fatalf("create set_user_name tool: %v", err)
	}

	a, err := llmagent.New(llmagent.Config{
		Name:        "assistant",
		Model:       model,
		Description: "Helpful chat assistant.",
		Instruction: chatInstruction,
		Tools:       []tool.Tool{rememberTool, deleteRecordTool, setUserNameTool},
		Toolsets:    []tool.Toolset{aguiadk.NewClientProxyToolset()},
	})
	if err != nil {
		log.Fatalf("create llmagent: %v", err)
	}

	sessionSvc := session.InMemoryService()

	r, err := runner.New(runner.Config{
		AppName:           appName,
		Agent:             a,
		SessionService:    sessionSvc,
		AutoCreateSession: true,
	})
	if err != nil {
		log.Fatalf("create runner: %v", err)
	}

	mw, err := aguiadk.New(aguiadk.Config{
		Runner:         r,
		StreamingMode:  agent.StreamingModeSSE,
		SessionService: sessionSvc,
		AppName:        appName,
		PredictState: []aguiadk.PredictStateMapping{
			{StateKey: "user_name", Tool: "set_user_name", ToolArgument: "name"},
		},
	})
	if err != nil {
		log.Fatalf("create middleware: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleRun(mw))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})

	log.Printf("aguiadk demo listening on :%s", port)
	if err := http.ListenAndServe(":"+port, mux); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// handleRun decodes a RunAgentInput, invokes the middleware, and streams
// AG-UI events back as Server-Sent Events.
func handleRun(mw *aguiadk.ADKAgent) http.HandlerFunc {
	writer := sse.NewSSEWriter()

	return func(w http.ResponseWriter, r *http.Request) {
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

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)

		accept := r.Header.Get("Accept")
		ctx := r.Context()
		for ev := range mw.Run(ctx, &input) {
			var werr error
			if strings.Contains(accept, "text/event-stream") || accept == "" {
				werr = writer.WriteEvent(ctx, w, ev)
			} else {
				werr = writer.WriteEventWithNegotiation(ctx, w, ev, accept)
			}
			if werr != nil {
				log.Printf("write event: %v", werr)
				return
			}
		}
	}
}
