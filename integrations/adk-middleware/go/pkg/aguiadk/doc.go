// Package aguiadk bridges Google's Go ADK (google.golang.org/adk) to the
// AG-UI protocol. It mirrors the Python middleware at
// integrations/adk-middleware/python and translates adk-go session events
// into AG-UI events streamable over SSE.
//
// Status: experimental, MVP scope.
package aguiadk
