package normalize

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/agent-burn-down/desktop-client/internal/api"
)

// openCodeSpan builds a span as OpenCode 2.7.0 exports it: session.id on the
// span itself and integers as bare JSON numbers rather than strings.
func openCodeSpan(name string, attrs ...any) map[string]any {
	return map[string]any{
		"traceId":           "d59b16",
		"name":              name,
		"startTimeUnixNano": "1798664900000000000",
		"endTimeUnixNano":   "1798664900367000000",
		"status":            map[string]any{"code": float64(1)},
		"attributes":        append([]any{strAttr("session.id", "ses_1")}, attrs...),
	}
}

func openCodeBatch(spans ...map[string]any) map[string]any {
	return traceBatch("effect", "opencode", spans...)
}

func numAttr(key string, val float64) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": val}}
}

func normalizeOne(t *testing.T, span map[string]any) api.NormalizedEvent {
	t.Helper()
	events, dropped := NormalizeTraceBatch(openCodeBatch(span), "", nil)
	if len(events) != 1 || dropped != 0 {
		t.Fatalf("events=%d dropped=%d, want 1/0", len(events), dropped)
	}
	return events[0]
}

func TestOpenCodeRequestSubtractsCachedInput(t *testing.T) {
	ev := normalizeOne(t, openCodeSpan("SessionStep.attempt",
		strAttr("gen_ai.provider.name", "ollama"),
		strAttr("gen_ai.request.model", "qwen3-coder:30b"),
		numAttr("gen_ai.usage.input_tokens", 6550),
		numAttr("gen_ai.usage.output_tokens", 118),
		numAttr("gen_ai.usage.cache_read.input_tokens", 6400),
		numAttr("gen_ai.usage.cache_creation.input_tokens", 50),
		numAttr("opencode.usage.cost_usd", 0)))

	if *ev.EventName != "opencode.api_request" || *ev.SessionID != "ses_1" ||
		*ev.Model != "qwen3-coder:30b" {
		t.Fatalf("identity = %q %q %q", *ev.EventName, *ev.SessionID, *ev.Model)
	}
	if *ev.InputTokens != 100 || *ev.OutputTokens != 118 ||
		*ev.CacheReadTokens != 6400 || *ev.CacheCreateTokens != 50 {
		t.Fatalf("tokens = %d/%d/%d/%d, want 100/118/6400/50", *ev.InputTokens,
			*ev.OutputTokens, *ev.CacheReadTokens, *ev.CacheCreateTokens)
	}
	if *ev.Timestamp != "2026-12-30T21:08:20Z" || ev.ErrorMessage != nil {
		t.Fatalf("timestamp=%q error=%v", *ev.Timestamp, ev.ErrorMessage)
	}
}

func TestOpenCodeRequestInputEdges(t *testing.T) {
	ev := normalizeOne(t, openCodeSpan("SessionStep.attempt",
		numAttr("gen_ai.usage.input_tokens", 5),
		numAttr("gen_ai.usage.cache_read.input_tokens", 9)))
	if *ev.InputTokens != 0 {
		t.Errorf("input = %d, want 0 when cached exceeds total", *ev.InputTokens)
	}
	ev = normalizeOne(t, openCodeSpan("SessionStep.attempt"))
	if ev.InputTokens != nil || ev.OutputTokens != nil || ev.CostUSD != nil {
		t.Errorf("missing usage must stay null: %+v", ev)
	}
}

func TestOpenCodeCost(t *testing.T) {
	double := func(v float64) map[string]any {
		return map[string]any{"key": "opencode.usage.cost_usd",
			"value": map[string]any{"doubleValue": v}}
	}
	zero := numAttr("opencode.usage.cost_usd", 0)
	free, paid := 0.0, 0.0125
	tests := []struct {
		name, provider string
		cost           map[string]any
		want           *float64
	}{
		{"local model is really free", "ollama", zero, &free},
		{"openai subscription is unpriced", "openai", zero, nil},
		{"anthropic subscription is unpriced", "anthropic", zero, nil},
		{"reported cost passes through", "anthropic", double(paid), &paid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeOne(t, openCodeSpan("SessionStep.attempt",
				strAttr("gen_ai.provider.name", tt.provider), tt.cost)).CostUSD
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
				t.Errorf("cost = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOpenCodeToolResult(t *testing.T) {
	ev := normalizeOne(t, openCodeSpan("Tool.execute", strAttr("gen_ai.tool.name", "shell")))
	if *ev.EventName != "opencode.tool_result" || *ev.ToolName != "shell" ||
		!*ev.ToolSuccess || *ev.ToolDurationMs != 367 {
		t.Fatalf("tool event = %+v", ev)
	}
}

func TestOpenCodeRequestErrorUsesLabel(t *testing.T) {
	span := openCodeSpan("SessionStep.attempt", strAttr("error.type", "RateLimit"))
	if got := normalizeOne(t, span).ErrorMessage; got == nil || *got != "RateLimit" {
		t.Fatalf("error = %v, want RateLimit", got)
	}
}

// TestOpenCodeContentNeverEscapes covers the places OpenCode puts free text: a
// failed tool's status and exception, and spans describing shell commands.
func TestOpenCodeContentNeverEscapes(t *testing.T) {
	const secret = "SECRET-CONTENT"
	failed := openCodeSpan("Tool.execute", strAttr("gen_ai.tool.name", "question"),
		strAttr("opencode.shell.command", secret))
	failed["status"] = map[string]any{"code": float64(2), "message": secret}
	failed["events"] = []any{map[string]any{"name": "exception", "attributes": []any{
		strAttr("exception.message", secret), strAttr("exception.stacktrace", secret)}}}
	shell := openCodeSpan("Shell.create", strAttr("opencode.shell.command", secret))
	stream := openCodeSpan("LLM.stream", strAttr("gen_ai.request.model", "m"))

	events, dropped := NormalizeTraceBatch(openCodeBatch(failed, shell, stream), "", nil)
	if len(events) != 1 || dropped != 2 {
		t.Fatalf("events=%d dropped=%d, want 1/2", len(events), dropped)
	}
	if *events[0].ToolSuccess || *events[0].ErrorMessage != "error" {
		t.Errorf("failed tool = success %v error %q", *events[0].ToolSuccess, *events[0].ErrorMessage)
	}
	out, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), secret) {
		t.Errorf("free text escaped: %s", out)
	}
}

// TestOpenCodeRequiresServiceName proves another program built on the same
// tracing library is not taken for OpenCode, even with matching span names.
func TestOpenCodeRequiresServiceName(t *testing.T) {
	batch := traceBatch("effect", "some-app", openCodeSpan("SessionStep.attempt"))
	if events, dropped := NormalizeTraceBatch(batch, "", nil); len(events) != 0 || dropped != 1 {
		t.Fatalf("events=%d dropped=%d, want 0/1", len(events), dropped)
	}
}
