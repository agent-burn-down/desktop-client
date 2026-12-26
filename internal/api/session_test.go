package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSendSessionsUsesStructuredMetadataContract(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ingest/v1/sessions" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"accepted":1,"dropped":0,"duplicates":0}`))
	}))
	defer srv.Close()

	model := "gpt-5.6-sol"
	summary := SessionSummary{
		SessionID: "session-1", UpdatedAt: "2026-07-15T12:00:00Z",
		StartedAt: "2026-07-15T11:59:00Z", LastActivityAt: "2026-07-15T12:00:00Z",
		Outcome: "running", InputTokens: 10, Models: []SessionModelUsage{{Model: &model, InputTokens: 10}},
		ModelBreakdownComplete: true,
	}
	out, err := newTestClient(t, srv).SendSessions(context.Background(), 5, []SessionSummary{summary})
	if err != nil {
		t.Fatal(err)
	}
	if out.Accepted != 1 || body["collector_id"] != float64(5) {
		t.Fatalf("response/body = %+v %#v", out, body)
	}
	sessions := body["sessions"].([]any)
	wire := sessions[0].(map[string]any)
	if wire["model_breakdown_complete"] != true || wire["title"] != nil || wire["summary"] != nil {
		t.Fatalf("unexpected wire summary: %#v", wire)
	}
}

func TestSendSessionsRejectsOversizedBatch(t *testing.T) {
	c := NewClient("http://127.0.0.1", "key")
	_, err := c.SendSessions(context.Background(), 1, make([]SessionSummary, 501))
	if err == nil {
		t.Fatal("expected oversized batch error")
	}
}

func TestSessionSummarySerializesExactKeySet(t *testing.T) {
	assertExactKeys(t, SessionSummary{}, []string{
		"session_id", "updated_at", "started_at", "last_activity_at", "ended_at", "title",
		"summary", "repo", "repo_key", "workspace_label", "model", "models",
		"model_breakdown_complete", "source", "outcome", "stop_reason", "duration_ms",
		"input_tokens", "output_tokens", "cache_read_tokens", "cache_create_tokens",
		"cost_usd", "tool_calls", "error_count",
	}, "repo_key")
}

// assertExactKeys fails unless wire serializes to exactly want, with nullKey null.
func assertExactKeys(t *testing.T, wire any, want []string, nullKey string) {
	t.Helper()
	data, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != len(want) {
		t.Errorf("got %d keys, want %d: %s", len(got), len(want), data)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("missing key %q", key)
		}
	}
	if string(got[nullKey]) != "null" {
		t.Errorf("%s = %s, want null", nullKey, got[nullKey])
	}
}
