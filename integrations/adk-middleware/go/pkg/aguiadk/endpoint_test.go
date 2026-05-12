package aguiadk

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
)

// stubExtractor implements just enough of an ExtractState to verify the
// Handler merges its return value into RunAgentInput.State.
func TestHeaderExtractor_PicksMatchingHeaders(t *testing.T) {
	extract := HeaderExtractor("Authorization", "X-Trace-Id")

	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("X-Trace-Id", "abc")
	req.Header.Set("Cookie", "ignored")

	state, err := extract(req, &types.RunAgentInput{})
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	headers, _ := state["headers"].(map[string]any)
	if headers == nil {
		t.Fatalf("expected headers map, got %+v", state)
	}
	if headers["authorization"] != "Bearer x" || headers["x-trace-id"] != "abc" {
		t.Errorf("headers: %+v", headers)
	}
	if _, leaked := headers["cookie"]; leaked {
		t.Errorf("non-listed header leaked into state: %+v", headers)
	}
}

func TestHeaderExtractor_NoMatchesReturnsNil(t *testing.T) {
	extract := HeaderExtractor("Authorization")
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	state, err := extract(req, &types.RunAgentInput{})
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if state != nil {
		t.Errorf("expected nil state, got %+v", state)
	}
}

func TestHandler_RejectsNonPost(t *testing.T) {
	// Build a Handler with a nil-but-unused ADKAgent. We never call
	// agent.Run because the request is rejected before that.
	h := Handler(&ADKAgent{})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status: got %d want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_BadJSONReturns400(t *testing.T) {
	h := Handler(&ADKAgent{})

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not json"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("status: got %d want %d", w.Code, http.StatusBadRequest)
	}
}

func TestMergeState_OverlaysExtractedOnExisting(t *testing.T) {
	got := mergeState(map[string]any{"a": 1, "b": 2}, map[string]any{"b": 99, "c": 3})
	m := got.(map[string]any)
	if m["a"] != 1 || m["b"] != 99 || m["c"] != 3 {
		t.Errorf("merge: %+v", m)
	}
}

func TestMergeState_NoExtractedReturnsExistingUnchanged(t *testing.T) {
	original := map[string]any{"a": 1}
	got := mergeState(original, nil)
	if !sameMap(got, original) {
		t.Errorf("expected unchanged, got %+v", got)
	}
}

func sameMap(a, b any) bool {
	m1, ok1 := a.(map[string]any)
	m2, ok2 := b.(map[string]any)
	if !ok1 || !ok2 || len(m1) != len(m2) {
		return false
	}
	for k, v := range m1 {
		if m2[k] != v {
			return false
		}
	}
	return true
}
