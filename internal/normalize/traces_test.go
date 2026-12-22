package normalize

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func strAttr(key, val string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": val}}
}

func intAttr(key, val string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": val}}
}

// traceBatch wraps spans in a single resourceSpans/scopeSpans envelope with
// the given scope and service names, as Copilot CLI's OTLP/HTTP JSON exporter
// sends them.
func traceBatch(scope, service string, spans ...map[string]any) map[string]any {
	list := make([]any, len(spans))
	for i, s := range spans {
		list[i] = s
	}
	return map[string]any{"resourceSpans": []any{map[string]any{
		"resource": map[string]any{"attributes": []any{strAttr("service.name", service)}},
		"scopeSpans": []any{map[string]any{
			"scope": map[string]any{"name": scope},
			"spans": list,
		}},
	}}}
}

func copilotBatch(spans ...map[string]any) map[string]any {
	return traceBatch("github.copilot", "github-copilot", spans...)
}

func chatSpan(traceID string, attrs ...any) map[string]any {
	return map[string]any{
		"traceId":           traceID,
		"spanId":            "c1",
		"name":              "chat claude-sonnet-4.5",
		"startTimeUnixNano": "1765200000000000000",
		"endTimeUnixNano":   "1765200002000000000",
		"attributes":        append([]any{strAttr("gen_ai.operation.name", "chat")}, attrs...),
	}
}

func toolSpan(traceID string, attrs ...any) map[string]any {
	return map[string]any{
		"traceId":           traceID,
		"spanId":            "t1",
		"name":              "execute_tool view",
		"startTimeUnixNano": "1765200003000000000",
		"endTimeUnixNano":   "1765200003250000000",
		"attributes": append([]any{
			strAttr("gen_ai.operation.name", "execute_tool"),
			strAttr("gen_ai.tool.name", "view"),
		}, attrs...),
	}
}

func TestNormalizeTraceBatchChatSpan(t *testing.T) {
	batch := copilotBatch(chatSpan("tr1",
		strAttr("gen_ai.conversation.id", "sess-1"),
		strAttr("gen_ai.response.model", "claude-sonnet-4.5"),
		intAttr("gen_ai.usage.input_tokens", "1200"),
		intAttr("gen_ai.usage.output_tokens", "300"),
		intAttr("gen_ai.usage.cache_read.input_tokens", "800"),
		intAttr("gen_ai.usage.cache_write.input_tokens", "50"),
		intAttr("gen_ai.usage.reasoning.output_tokens", "120"),
	))
	events, dropped := NormalizeTraceBatch(batch, "", nil)
	if dropped != 0 || len(events) != 1 {
		t.Fatalf("got %d events, %d dropped; want 1, 0", len(events), dropped)
	}
	ev := events[0]
	assertStr(t, "event_name", ev.EventName, "copilot.api_request")
	assertStr(t, "session_id", ev.SessionID, "sess-1")
	assertStr(t, "model", ev.Model, "claude-sonnet-4.5")
	assertStr(t, "timestamp", ev.Timestamp, "2025-12-08T13:20:02Z")
	assertInt(t, "input", ev.InputTokens, 1200)
	assertInt(t, "output", ev.OutputTokens, 300)
	assertInt(t, "cache_read", ev.CacheReadTokens, 800)
	assertInt(t, "cache_create", ev.CacheCreateTokens, 50)
	if ev.CostUSD != nil {
		t.Errorf("cost_usd = %v; github.copilot.cost is a multiplier, not USD", *ev.CostUSD)
	}
	if ev.ErrorMessage != nil {
		t.Errorf("error_message = %q, want nil", *ev.ErrorMessage)
	}
}

func TestNormalizeTraceBatchChatModelFallsBackToSpanName(t *testing.T) {
	events, _ := NormalizeTraceBatch(copilotBatch(chatSpan("tr1")), "", nil)
	assertStr(t, "model", events[0].Model, "claude-sonnet-4.5")
}

func TestNormalizeTraceBatchToolSpanInheritsTraceSession(t *testing.T) {
	sessions := NewTraceSessions()
	chat := chatSpan("tr1", strAttr("gen_ai.conversation.id", "sess-1"))
	if _, dropped := NormalizeTraceBatch(copilotBatch(chat), "", sessions); dropped != 0 {
		t.Fatalf("chat batch dropped %d", dropped)
	}
	// The execute_tool span arrives in a later export batch with no
	// conversation id of its own.
	events, dropped := NormalizeTraceBatch(copilotBatch(toolSpan("tr1")), "", sessions)
	if dropped != 0 || len(events) != 1 {
		t.Fatalf("got %d events, %d dropped; want 1, 0", len(events), dropped)
	}
	ev := events[0]
	assertStr(t, "event_name", ev.EventName, "copilot.tool_result")
	assertStr(t, "session_id", ev.SessionID, "sess-1")
	assertStr(t, "tool_name", ev.ToolName, "view")
	if ev.ToolSuccess == nil || !*ev.ToolSuccess {
		t.Errorf("tool_success = %v, want true", ev.ToolSuccess)
	}
	if ev.ToolDurationMs == nil || *ev.ToolDurationMs != 250 {
		t.Errorf("tool_duration_ms = %v, want 250", ev.ToolDurationMs)
	}
}

func TestNormalizeTraceBatchToolSessionResolvedWithinBatch(t *testing.T) {
	// Tool span listed before the chat span that names the session.
	batch := copilotBatch(toolSpan("tr9"), chatSpan("tr9", strAttr("gen_ai.conversation.id", "s9")))
	events, _ := NormalizeTraceBatch(batch, "", nil)
	for _, ev := range events {
		assertStr(t, "session_id", ev.SessionID, "s9")
	}
}

func TestSpanDurationUnknownWhenStartUnset(t *testing.T) {
	span := map[string]any{"startTimeUnixNano": "0", "endTimeUnixNano": "1765200003250000000"}
	if got := spanDurationMs(span); got != nil {
		t.Errorf("duration = %v, want nil when the start time is unset", *got)
	}
}

func TestNormalizeTraceBatchToolFailure(t *testing.T) {
	cases := map[string]map[string]any{
		"error.type attribute": toolSpan("tr1", strAttr("error.type", "ToolTimeout")),
		"status code number":   withStatus(toolSpan("tr1"), float64(2)),
		"status code name":     withStatus(toolSpan("tr1"), "STATUS_CODE_ERROR"),
	}
	for name, span := range cases {
		t.Run(name, func(t *testing.T) {
			events, _ := NormalizeTraceBatch(copilotBatch(span), "", nil)
			ev := events[0]
			if ev.ToolSuccess == nil || *ev.ToolSuccess {
				t.Errorf("tool_success = %v, want false", ev.ToolSuccess)
			}
			if ev.ErrorMessage == nil {
				t.Error("error_message is nil, want an error label")
			}
		})
	}
}

func withStatus(span map[string]any, code any) map[string]any {
	span["status"] = map[string]any{"code": code, "message": "secret tool output"}
	return span
}

func TestNormalizeTraceBatchStatusMessageNeverCopied(t *testing.T) {
	events, _ := NormalizeTraceBatch(copilotBatch(withStatus(toolSpan("tr1"), float64(2))), "", nil)
	assertStr(t, "error_message", events[0].ErrorMessage, "error")
}

func TestNormalizeTraceBatchSpanEvents(t *testing.T) {
	agent := map[string]any{
		"traceId": "tr1",
		"name":    "invoke_agent",
		"attributes": []any{
			strAttr("gen_ai.operation.name", "invoke_agent"),
			strAttr("gen_ai.conversation.id", "sess-1"),
			intAttr("gen_ai.usage.input_tokens", "9999"),
		},
		"events": []any{
			map[string]any{
				"name":         "github.copilot.skill.invoked",
				"timeUnixNano": "1765200001000000000",
				"attributes": []any{
					strAttr("github.copilot.skill.name", "deploy"),
					strAttr("github.copilot.skill.path", "/Users/someone/.copilot/skills/deploy"),
				},
			},
			map[string]any{"name": "github.copilot.session.compaction_start"},
			map[string]any{"name": "github.copilot.session.shutdown", "timeUnixNano": "1765200009000000000"},
		},
	}
	events, dropped := NormalizeTraceBatch(copilotBatch(agent), "", nil)
	if dropped != 0 || len(events) != 2 {
		t.Fatalf("got %d events, %d dropped; want 2, 0", len(events), dropped)
	}
	assertStr(t, "skill event", events[0].EventName, "copilot.skill_invoked")
	assertStr(t, "skill_name", events[0].SkillName, "deploy")
	assertStr(t, "end event", events[1].EventName, "copilot.session.end")
	assertStr(t, "end session", events[1].SessionID, "sess-1")
	for _, ev := range events {
		if ev.InputTokens != nil {
			t.Error("invoke_agent token totals must not be emitted (they repeat chat spans)")
		}
	}
}

func TestNormalizeTraceBatchRejectsForeignAndUnknownSpans(t *testing.T) {
	foreign := traceBatch("opentelemetry.instrumentation.openai", "my-service", chatSpan("tr1"))
	events, dropped := NormalizeTraceBatch(foreign, "", nil)
	if len(events) != 0 || dropped != 1 {
		t.Fatalf("foreign scope: got %d events, %d dropped; want 0, 1", len(events), dropped)
	}
	other := map[string]any{"traceId": "tr1", "name": "plan", "attributes": []any{
		strAttr("gen_ai.operation.name", "plan"),
	}}
	batch := copilotBatch(other)
	scope := batch["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0]
	scope.(map[string]any)["spans"] = append(scope.(map[string]any)["spans"].([]any), "not-a-span")
	events, dropped = NormalizeTraceBatch(batch, "", nil)
	if len(events) != 0 || dropped != 2 {
		t.Fatalf("unknown op: got %d events, %d dropped; want 0, 2", len(events), dropped)
	}
}

func TestNormalizeTraceBatchServiceNameAloneIdentifiesCopilot(t *testing.T) {
	events, _ := NormalizeTraceBatch(traceBatch("custom-scope", "github-copilot", chatSpan("t")), "", nil)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
}

func TestNormalizeTraceBatchRepoOverride(t *testing.T) {
	events, _ := NormalizeTraceBatch(copilotBatch(chatSpan("tr1")), "my-repo", nil)
	assertStr(t, "repo", events[0].Repo, "my-repo")
}

func TestNormalizeTraceBatchNeverCopiesContent(t *testing.T) {
	span := chatSpan("tr1",
		strAttr("gen_ai.input.messages", "PROMPT-SECRET"),
		strAttr("gen_ai.output.messages", "COMPLETION-SECRET"),
		strAttr("gen_ai.system_instructions", "SYSTEM-SECRET"),
	)
	tool := toolSpan("tr1",
		strAttr("gen_ai.tool.call.arguments", "ARGS-SECRET"),
		strAttr("gen_ai.tool.call.result", "RESULT-SECRET"),
	)
	events, _ := NormalizeTraceBatch(copilotBatch(span, tool), "", nil)
	data, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "SECRET") {
		t.Fatalf("captured content leaked into normalized events: %s", data)
	}
}

func TestNormalizeTraceBatchMalformedPayloads(t *testing.T) {
	for _, payload := range []map[string]any{
		{},
		{"resourceSpans": "nope"},
		{"resourceSpans": []any{"x", map[string]any{"scopeSpans": []any{1}}}},
	} {
		events, _ := NormalizeTraceBatch(payload, "", nil)
		if len(events) != 0 {
			t.Errorf("payload %v produced events", payload)
		}
	}
}

func TestTraceSessionsEvictsOldest(t *testing.T) {
	ts := NewTraceSessions()
	for i := 0; i <= maxTraceSessions; i++ {
		ts.remember("trace-"+strconv.Itoa(i), "s")
	}
	if len(ts.ids) != maxTraceSessions || len(ts.order) != maxTraceSessions {
		t.Fatalf("cache size = %d/%d, want %d", len(ts.ids), len(ts.order), maxTraceSessions)
	}
	if ts.lookup("trace-0") != "" || ts.lookup("trace-"+strconv.Itoa(maxTraceSessions)) != "s" {
		t.Fatal("oldest mapping should be evicted and newest retained")
	}
}
