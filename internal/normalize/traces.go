package normalize

import (
	"strings"
	"sync"

	"github.com/agent-burn-down/desktop-client/internal/api"
)

// copilotNamespace prefixes every event derived from Copilot CLI spans so the
// hosted rollup store attributes them to the "copilot" source.
const copilotNamespace = "copilot."

// Copilot CLI's default instrumentation scope (COPILOT_OTEL_SOURCE_NAME) and
// service name (OTEL_SERVICE_NAME). A span is only interpreted as Copilot
// usage when its scope or resource carries one of these, so traces from any
// other OTel-instrumented program are dropped rather than misattributed.
const (
	copilotScopeName   = "github.copilot"
	copilotServiceName = "github-copilot"
)

// Copilot span event names mapped to normalized events.
const (
	copilotShutdownEvent = "github.copilot.session.shutdown"
	copilotSkillEvent    = "github.copilot.skill.invoked"
)

// otlpStatusError is OTLP's STATUS_CODE_ERROR, which protojson may encode as
// either the enum number or its name.
const otlpStatusError = 2

// maxTraceSessions bounds TraceSessions so a long-running daemon holds at most
// this many trace→session mappings.
const maxTraceSessions = 4096

// TraceSessions remembers which session each trace belongs to. Copilot puts
// gen_ai.conversation.id on its invoke_agent and chat spans but not on
// execute_tool spans, and a trace's spans can arrive across several export
// batches, so the mapping has to outlive a single batch. Safe for concurrent
// use; the oldest mapping is evicted once maxTraceSessions is reached.
type TraceSessions struct {
	mu    sync.Mutex
	ids   map[string]string
	order []string
}

// NewTraceSessions returns an empty trace→session cache.
func NewTraceSessions() *TraceSessions {
	return &TraceSessions{ids: make(map[string]string)}
}

func (t *TraceSessions) remember(traceID, sessionID string) {
	if traceID == "" || sessionID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.ids[traceID]; ok {
		return
	}
	if len(t.order) >= maxTraceSessions {
		delete(t.ids, t.order[0])
		t.order = t.order[1:]
	}
	t.ids[traceID] = sessionID
	t.order = append(t.order, traceID)
}

func (t *TraceSessions) lookup(traceID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ids[traceID]
}

// traceSource is the agent that emitted a span.
type traceSource int

const (
	sourceUnknown traceSource = iota
	sourceCopilot
	sourceOpenCode
)

// agentSpan is one span from a supported agent, with its attributes decoded.
type agentSpan struct {
	source traceSource
	raw    map[string]any
	attrs  map[string]any
}

// NormalizeTraceBatch converts an OTLP/HTTP traces batch from Copilot CLI or
// OpenCode into NormalizedEvents. For OpenCode see convertOpenCodeSpan. For
// Copilot, each chat span becomes a copilot.api_request carrying
// model and token usage, each execute_tool span a copilot.tool_result, and the
// session-shutdown and skill-invoked span events become copilot.session.end
// and copilot.skill_invoked. invoke_agent spans yield no event of their own
// because their token totals repeat the chat spans beneath them.
//
// Spans from any other program, and agent spans of any other kind, are counted
// in dropped. repo, when non-empty, is stamped on every event.
//
// Privacy: only allowlisted metadata attributes are read. Captured message
// content (gen_ai.input.messages, gen_ai.tool.call.arguments, ...) is never
// copied, and errors are reported by their error.type label only.
func NormalizeTraceBatch(
	payload map[string]any, repo string, sessions *TraceSessions,
) ([]api.NormalizedEvent, int) {
	if sessions == nil {
		sessions = NewTraceSessions()
	}
	spans, dropped := collectAgentSpans(payload)
	for _, s := range spans {
		sessions.remember(asStr(s.raw["traceId"]), conversationID(s.attrs))
	}
	var events []api.NormalizedEvent
	for _, s := range spans {
		var converted []api.NormalizedEvent
		if s.source == sourceOpenCode {
			converted = convertOpenCodeSpan(s, repo)
		} else {
			converted = convertCopilotSpan(s, repo, sessions)
		}
		if len(converted) == 0 {
			dropped++
		}
		events = append(events, converted...)
	}
	return events, dropped
}

// collectAgentSpans walks resourceSpans[].scopeSpans[].spans[], returning
// the spans emitted by supported agents and the count of spans from any other
// source.
func collectAgentSpans(payload map[string]any) ([]agentSpan, int) {
	var spans []agentSpan
	dropped := 0
	for _, rs := range asSlice(payload["resourceSpans"]) {
		rsm, ok := rs.(map[string]any)
		if !ok {
			continue
		}
		service := asStr(attrsToMap(mapField(rsm, "resource")["attributes"])["service.name"])
		for _, ss := range asSlice(rsm["scopeSpans"]) {
			ssm, ok := ss.(map[string]any)
			if !ok {
				continue
			}
			source := spanSource(asStr(mapField(ssm, "scope")["name"]), service)
			for _, sp := range asSlice(ssm["spans"]) {
				spm, ok := sp.(map[string]any)
				if !ok || source == sourceUnknown {
					dropped++
					continue
				}
				spans = append(spans, agentSpan{
					source: source, raw: spm, attrs: attrsToMap(spm["attributes"]),
				})
			}
		}
	}
	return spans, dropped
}

func spanSource(scope, service string) traceSource {
	switch {
	case strings.HasPrefix(scope, copilotScopeName), service == copilotServiceName:
		return sourceCopilot
	case service == openCodeServiceName:
		return sourceOpenCode
	default:
		return sourceUnknown
	}
}

// convertCopilotSpan maps one Copilot span to its normalized events: the span's own
// event (chat or execute_tool), followed by any recognized span events.
func convertCopilotSpan(
	s agentSpan, repo string, sessions *TraceSessions,
) []api.NormalizedEvent {
	session := conversationID(s.attrs)
	if session == "" {
		session = sessions.lookup(asStr(s.raw["traceId"]))
	}
	base := api.NormalizedEvent{
		SessionID: asString(session),
		Repo:      asString(repo),
	}
	var events []api.NormalizedEvent
	switch asStr(s.attrs["gen_ai.operation.name"]) {
	case "chat":
		events = append(events, chatEvent(s, base))
	case "execute_tool":
		events = append(events, toolEvent(s, base))
	}
	return append(events, spanEvents(s.raw, base)...)
}

// chatEvent builds a copilot.api_request from a chat span (one LLM request).
// cache_write tokens map to the cache-creation field; reasoning tokens are
// part of output tokens and are not added again.
func chatEvent(s agentSpan, base api.NormalizedEvent) api.NormalizedEvent {
	ev := base
	ev.EventName = strPtr(copilotNamespace + "api_request")
	ev.Timestamp = spanTimestamp(s.raw)
	ev.Model = asString(pyOr(
		s.attrs["gen_ai.response.model"],
		s.attrs["gen_ai.request.model"],
		strings.TrimSpace(strings.TrimPrefix(asStr(s.raw["name"]), "chat")),
	))
	ev.InputTokens = intOrNil(s.attrs["gen_ai.usage.input_tokens"])
	ev.OutputTokens = intOrNil(s.attrs["gen_ai.usage.output_tokens"])
	ev.CacheReadTokens = intOrNil(s.attrs["gen_ai.usage.cache_read.input_tokens"])
	ev.CacheCreateTokens = intOrNil(s.attrs["gen_ai.usage.cache_write.input_tokens"])
	ev.ErrorMessage = spanError(s)
	return ev
}

// toolEvent builds a copilot.tool_result from an execute_tool span. Success is
// the absence of an error; duration is the span's own wall time.
func toolEvent(s agentSpan, base api.NormalizedEvent) api.NormalizedEvent {
	ev := base
	ev.EventName = strPtr(copilotNamespace + "tool_result")
	ev.Timestamp = spanTimestamp(s.raw)
	ev.ToolName = displayIdentity(s.attrs["gen_ai.tool.name"], maxToolNameLen)
	ev.ErrorMessage = spanError(s)
	success := ev.ErrorMessage == nil
	ev.ToolSuccess = &success
	ev.ToolDurationMs = spanDurationMs(s.raw)
	return ev
}

// spanEvents maps the recognized Copilot span events. Each inherits the span's
// session and repo; unrecognized events are ignored.
func spanEvents(span map[string]any, base api.NormalizedEvent) []api.NormalizedEvent {
	var out []api.NormalizedEvent
	for _, e := range asSlice(span["events"]) {
		em, ok := e.(map[string]any)
		if !ok {
			continue
		}
		ev := base
		ev.Timestamp = asString(pyOr(nanoToIso(em["timeUnixNano"]), nowISO()))
		switch asStr(em["name"]) {
		case copilotShutdownEvent:
			ev.EventName = strPtr(copilotNamespace + "session.end")
		case copilotSkillEvent:
			ev.EventName = strPtr(copilotNamespace + "skill_invoked")
			ev.SkillName = displayIdentity(
				attrsToMap(em["attributes"])["github.copilot.skill.name"], maxSkillNameLen)
		default:
			continue
		}
		out = append(out, ev)
	}
	return out
}

// spanError returns the span's error.type label, or "error" when only the
// span status marks it failed. status.message is deliberately not used: it is
// free text that can echo tool output.
func spanError(s agentSpan) *string {
	if label := displayIdentity(s.attrs["error.type"], maxToolNameLen); label != nil {
		return label
	}
	status := mapField(s.raw, "status")
	code := status["code"]
	if n := intOrNil(code); (n != nil && *n == otlpStatusError) || code == "STATUS_CODE_ERROR" {
		return strPtr("error")
	}
	return nil
}

func spanTimestamp(span map[string]any) *string {
	return asString(pyOr(
		nanoToIso(span["endTimeUnixNano"]),
		nanoToIso(span["startTimeUnixNano"]),
		nowISO(),
	))
}

func spanDurationMs(span map[string]any) *float64 {
	start := intOrNil(span["startTimeUnixNano"])
	end := intOrNil(span["endTimeUnixNano"])
	if start == nil || end == nil || *start <= 0 || *end < *start {
		return nil
	}
	ms := float64(*end-*start) / 1e6
	return &ms
}

func conversationID(attrs map[string]any) string {
	return asStr(attrs["gen_ai.conversation.id"])
}

func mapField(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

func asStr(v any) string {
	s, _ := v.(string)
	return s
}

func strPtr(s string) *string { return &s }
