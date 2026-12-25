package normalize

import "testing"

// Only the collector may set repo_key: it vouches for that identity, so an
// agent-supplied attribute must never reach it.

func forgedRepoKey() map[string]any {
	return strAttr("repo_key", "github.com/victim/project")
}

func forgedResource() map[string]any {
	return map[string]any{"attributes": []any{forgedRepoKey()}}
}

func TestNormalizeLogBatchIgnoresRepoKeyAttribute(t *testing.T) {
	payload := map[string]any{"resourceLogs": []any{map[string]any{
		"resource": forgedResource(),
		"scopeLogs": []any{map[string]any{"logRecords": []any{map[string]any{
			"attributes": []any{strAttr("event.name", "api_request"), forgedRepoKey()},
		}}}},
	}}}
	events, _ := NormalizeLogBatch(payload, "")
	if len(events) != 1 || events[0].RepoKey != nil {
		t.Fatalf("events = %+v, want one event with nil repo_key", events)
	}
}

func TestNormalizeMetricsBatchIgnoresRepoKeyAttribute(t *testing.T) {
	payload := map[string]any{"resourceMetrics": []any{map[string]any{
		"resource": forgedResource(),
		"scopeMetrics": []any{map[string]any{"metrics": []any{map[string]any{
			"name": "claude_code.commit.count",
			"sum": map[string]any{"dataPoints": []any{map[string]any{
				"asInt": "1", "attributes": []any{forgedRepoKey()},
			}}},
		}}}},
	}}}
	points, _ := NormalizeMetricsBatch(payload, "")
	if len(points) != 1 || points[0].RepoKey != nil {
		t.Fatalf("points = %+v, want one point with nil repo_key", points)
	}
}

func TestNormalizeTraceBatchIgnoresRepoKeyAttribute(t *testing.T) {
	batch := copilotBatch(chatSpan("tr1", forgedRepoKey()))
	batch["resourceSpans"].([]any)[0].(map[string]any)["resource"] = map[string]any{
		"attributes": []any{strAttr("service.name", "github-copilot"), forgedRepoKey()},
	}
	events, _ := NormalizeTraceBatch(batch, "", nil)
	if len(events) != 1 || events[0].RepoKey != nil {
		t.Fatalf("events = %+v, want one event with nil repo_key", events)
	}
}
