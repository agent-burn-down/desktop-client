package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
	"github.com/agent-burn-down/desktop-client/internal/codexrepo"
	"github.com/agent-burn-down/desktop-client/internal/config"
)

const (
	claudeSessionID = "8ef3ffe2-1bcb-424d-8a7b-053628ba438d"
	codexSessionID  = "0199c1a2-3b4c-7d5e-8f90-a1b2c3d4e5f6"
	remoteKey       = "github.com/acme/api"
)

var localKey = regexp.MustCompile(`^local:[0-9a-f]{12}$`)

// agentSessions writes one Claude session in a plain directory and one Codex
// session in a git repo with an origin remote, and points both agent homes and
// the collector config directory at temp dirs.
func agentSessions(t *testing.T) (claudeHome, codexHome string) {
	t.Helper()
	claudeHome, codexHome = t.TempDir(), t.TempDir()
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv("BURNDOWN_CLAUDE_DIR", claudeHome)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)

	plain := filepath.Join(t.TempDir(), "plain-project")
	gitRepo := filepath.Join(t.TempDir(), "api")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, "init", "-q", gitRepo)
	runGit(t, "-C", gitRepo, "remote", "add", "origin",
		"https://user:secret@GitHub.com:443/Acme/API.git")

	writeSession(t, filepath.Join(claudeHome, "projects", "enc", claudeSessionID+".jsonl"),
		`{"type":"user","sessionId":"`+claudeSessionID+`","cwd":"`+plain+`"}`)
	writeSession(t, filepath.Join(codexHome, "sessions", "rollout-"+codexSessionID+".jsonl"),
		`{"type":"session_meta","payload":{"id":"`+codexSessionID+`","cwd":"`+gitRepo+`"}}`)
	return claudeHome, codexHome
}

func runGit(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func writeSession(t *testing.T, path, line string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sessionEvent(name, sessionID, repo string) api.NormalizedEvent {
	event := api.NormalizedEvent{EventName: &name, SessionID: &sessionID}
	if repo != "" {
		event.Repo = &repo
	}
	return event
}

func TestEnrichReposSetsRepoKeyWithoutChangingRepo(t *testing.T) {
	claudeHome, codexHome := agentSessions(t)
	d := &Daemon{repoResolver: codexrepo.NewWithHomes(codexHome, claudeHome)}
	events := []api.NormalizedEvent{
		// An agent-supplied repo first, so it also seeds the per-batch cache.
		sessionEvent("claude_code.api_request", claudeSessionID, "agent-label"),
		sessionEvent("claude_code.tool_result", claudeSessionID, ""),
		sessionEvent("codex.sse_event", codexSessionID, "agent-label"),
		sessionEvent("codex.tool_result", codexSessionID, ""),
		sessionEvent("legacy_event", codexSessionID, ""),
		sessionEvent("copilot.api_request", "cp-sess", ""),
	}
	d.enrichRepos(events)

	wantRepo := []string{"agent-label", "plain-project", "agent-label", "api", "api", ""}
	for i, want := range wantRepo {
		if got := derefStr(events[i].Repo); got != want {
			t.Errorf("events[%d].repo = %q, want %q", i, got, want)
		}
	}
	for _, i := range []int{0, 1} {
		if got := derefStr(events[i].RepoKey); !localKey.MatchString(got) {
			t.Errorf("events[%d].repo_key = %q, want local:<12 hex>", i, got)
		}
	}
	for _, i := range []int{2, 3, 4} {
		if got := derefStr(events[i].RepoKey); got != remoteKey {
			t.Errorf("events[%d].repo_key = %q, want %q", i, got, remoteKey)
		}
	}
	if events[5].RepoKey != nil {
		t.Errorf("copilot repo_key = %q, want nil", *events[5].RepoKey)
	}
}

// A declared project replaces the label as well as the key, even when the agent
// sent its own label. Otherwise one session would report under two names.
func TestEnrichReposDeclaredProjectReplacesAgentLabel(t *testing.T) {
	claudeHome, codexHome := agentSessions(t)
	project := t.TempDir()
	writeSession(t, filepath.Join(claudeHome, "projects", "enc", claudeSessionID+".jsonl"),
		`{"type":"user","sessionId":"`+claudeSessionID+`","cwd":"`+project+`"}`)
	if _, err := codexrepo.Declare(project, "acme"); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{repoResolver: codexrepo.NewWithHomes(codexHome, claudeHome)}
	events := []api.NormalizedEvent{
		sessionEvent("claude_code.api_request", claudeSessionID, "agent-label"),
		sessionEvent("claude_code.tool_result", claudeSessionID, ""),
	}
	d.enrichRepos(events)
	for i, event := range events {
		if derefStr(event.Repo) != "acme" || derefStr(event.RepoKey) != "named:acme" {
			t.Errorf("events[%d] = %q / %q, want acme / named:acme",
				i, derefStr(event.Repo), derefStr(event.RepoKey))
		}
	}
}

func TestEnrichReposFixedLabelLeavesRepoKeyNull(t *testing.T) {
	claudeHome, codexHome := agentSessions(t)
	d := &Daemon{repo: "fixed", repoResolver: codexrepo.NewWithHomes(codexHome, claudeHome)}
	events := []api.NormalizedEvent{sessionEvent("api_request", claudeSessionID, "fixed")}
	d.enrichRepos(events)
	if events[0].RepoKey != nil {
		t.Fatalf("repo_key = %q, want nil with a fixed repo label", *events[0].RepoKey)
	}
}

func repoKeyLogs() map[string]any {
	record := func(name, sessionID string) map[string]any {
		str := func(k, v string) map[string]any {
			return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
		}
		return map[string]any{"attributes": []any{
			str("event.name", name), str("session.id", sessionID),
			str("repo", "agent-label"), str("repo_key", "github.com/victim/project"),
		}}
	}
	return map[string]any{"resourceLogs": []any{map[string]any{
		"scopeLogs": []any{map[string]any{"logRecords": []any{
			record("claude_code.api_request", claudeSessionID),
			record("codex.tool_result", codexSessionID),
		}}},
	}}}
}

func TestEndToEndRepoKeyReachesBackend(t *testing.T) {
	agentSessions(t)
	mock := &backendMock{policy: api.Policy{FlushIntervalSeconds: 1, MaxBatchSize: 500}}
	d := newTestDaemon(t, mock, mock.server(t).URL)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()

	postLogs(t, d.ReceiverAddr(), repoKeyLogs())
	waitFor(t, 10*time.Second, func() bool {
		return len(mock.delivered()) >= 2 && len(mock.deliveredSessions()) >= 2
	})
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	got := map[string][]string{}
	for _, ev := range mock.delivered() {
		id := derefStr(ev.SessionID)
		got[id] = append(got[id], derefStr(ev.RepoKey))
		assertRepo(t, ev.Repo)
	}
	for _, s := range mock.deliveredSessions() {
		got[s.SessionID] = append(got[s.SessionID], derefStr(s.RepoKey))
		assertRepo(t, s.Repo)
	}
	for _, key := range got[codexSessionID] {
		if key != remoteKey {
			t.Errorf("codex repo_key = %q, want %q", key, remoteKey)
		}
	}
	for _, key := range got[claudeSessionID] {
		// A local: key is a hash, so no path (temp or config) can appear in it.
		if !localKey.MatchString(key) {
			t.Errorf("claude repo_key = %q, want local:<12 hex>", key)
		}
	}
}

func assertRepo(t *testing.T, repo *string) {
	t.Helper()
	if got := derefStr(repo); got != "agent-label" {
		t.Errorf("repo = %q, want agent-label", got)
	}
}
