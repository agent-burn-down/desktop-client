package normalize

import "testing"

const unsafeRepo = "https://u:TOKEN@github.com/o/r?x=1"

func logRepo(t *testing.T, fixed, key, value string) *string {
	t.Helper()
	events, _ := NormalizeLogBatch(map[string]any{"resourceLogs": []any{map[string]any{
		"scopeLogs": []any{map[string]any{"logRecords": []any{map[string]any{
			"attributes": []any{strAttr("event.name", "api_request"), strAttr(key, value)},
		}}}},
	}}}, fixed)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	return events[0].Repo
}

func metricRepo(t *testing.T, fixed, key, value string) *string {
	t.Helper()
	points, _ := NormalizeMetricsBatch(map[string]any{"resourceMetrics": []any{map[string]any{
		"scopeMetrics": []any{map[string]any{"metrics": []any{map[string]any{
			"name": "claude_code.commit.count",
			"sum": map[string]any{"dataPoints": []any{map[string]any{
				"asInt": "1", "attributes": []any{strAttr(key, value)},
			}}},
		}}}},
	}}}, fixed)
	if len(points) != 1 {
		t.Fatalf("got %d points, want 1", len(points))
	}
	return points[0].Repo
}

func TestAgentRepoAttributeIsChecked(t *testing.T) {
	batches := map[string]func(*testing.T, string, string, string) *string{
		"events": logRepo, "metrics": metricRepo,
	}
	for name, repoOf := range batches {
		t.Run(name, func(t *testing.T) {
			for _, key := range []string{"repo", "repository"} {
				if got := repoOf(t, "", key, unsafeRepo); got != nil {
					t.Errorf("%s: unsafe value kept as %q", key, *got)
				}
				if got := repoOf(t, "", key, "my app"); got == nil || *got != "my app" {
					t.Errorf("%s: repo = %v, want my app", key, got)
				}
				if got := repoOf(t, "fixed", key, unsafeRepo); got == nil || *got != "fixed" {
					t.Errorf("%s: repo = %v, want the fixed label", key, got)
				}
			}
		})
	}
}
