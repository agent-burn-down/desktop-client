package normalize

import "github.com/agent-burn-down/desktop-client/internal/api"

// openCodeNamespace prefixes every event derived from OpenCode spans so the
// hosted rollup store attributes them to the "opencode" source.
const openCodeNamespace = "opencode."

// openCodeServiceName is the service.name OpenCode always reports. Its
// instrumentation scope is the generic "effect", so only the service name
// identifies it.
const openCodeServiceName = "opencode"

// The two OpenCode spans that become events. Both are internal span names,
// checked against OpenCode 2.7.0.
const (
	openCodeRequestSpan = "SessionStep.attempt"
	openCodeToolSpan    = "Tool.execute"
)

// convertOpenCodeSpan maps one OpenCode span to its normalized event, or nil.
// OpenCode traces its whole server, and spans such as shell execution carry
// commands and paths, so only the two named spans are ever read. LLM.stream is
// skipped because it is the same request as its SessionStep.attempt parent.
func convertOpenCodeSpan(s agentSpan, repo string) []api.NormalizedEvent {
	base := api.NormalizedEvent{
		Timestamp:    spanTimestamp(s.raw),
		SessionID:    asString(s.attrs["session.id"]),
		Repo:         asString(repo),
		ErrorMessage: spanError(s),
	}
	switch asStr(s.raw["name"]) {
	case openCodeRequestSpan:
		return []api.NormalizedEvent{openCodeRequest(s, base)}
	case openCodeToolSpan:
		return []api.NormalizedEvent{openCodeTool(s, base)}
	default:
		return nil
	}
}

// openCodeRequest builds an opencode.api_request from one LLM request attempt.
func openCodeRequest(s agentSpan, ev api.NormalizedEvent) api.NormalizedEvent {
	ev.EventName = strPtr(openCodeNamespace + "api_request")
	ev.Model = asString(s.attrs["gen_ai.request.model"])
	ev.OutputTokens = intOrNil(s.attrs["gen_ai.usage.output_tokens"])
	ev.CacheReadTokens = intOrNil(s.attrs["gen_ai.usage.cache_read.input_tokens"])
	ev.CacheCreateTokens = intOrNil(s.attrs["gen_ai.usage.cache_creation.input_tokens"])
	ev.InputTokens = uncachedInput(
		intOrNil(s.attrs["gen_ai.usage.input_tokens"]), ev.CacheReadTokens, ev.CacheCreateTokens)
	ev.CostUSD = openCodeCost(s.attrs)
	return ev
}

func openCodeTool(s agentSpan, ev api.NormalizedEvent) api.NormalizedEvent {
	ev.EventName = strPtr(openCodeNamespace + "tool_result")
	ev.ToolName = displayIdentity(s.attrs["gen_ai.tool.name"], maxToolNameLen)
	ev.ToolDurationMs = spanDurationMs(s.raw)
	success := ev.ErrorMessage == nil
	ev.ToolSuccess = &success
	return ev
}

// uncachedInput removes cached tokens from OpenCode's input count, which
// includes them. The backend prices the three counts separately, so leaving
// them in would bill cached tokens twice.
func uncachedInput(input, cacheRead, cacheCreate *int64) *int64 {
	if input == nil {
		return nil
	}
	uncached := *input
	for _, cached := range []*int64{cacheRead, cacheCreate} {
		if cached != nil {
			uncached -= *cached
		}
	}
	uncached = max(uncached, 0)
	return &uncached
}

// openCodeCost returns the cost OpenCode computed. A zero from OpenAI or
// Anthropic means a subscription login rather than a free request, so it is
// left unset and the backend estimates list price as it does for other agents.
// A zero from any other provider, such as Ollama, is a real zero.
func openCodeCost(attrs map[string]any) *float64 {
	cost := floatOrNil(attrs["opencode.usage.cost_usd"])
	if cost == nil || *cost != 0 {
		return cost
	}
	switch asStr(attrs["gen_ai.provider.name"]) {
	case "openai", "anthropic":
		return nil
	default:
		return cost
	}
}
