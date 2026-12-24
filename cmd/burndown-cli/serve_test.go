package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/platform"
)

func TestServeCommandRegistered(t *testing.T) {
	root := newRootCmd()
	for _, c := range root.Commands() {
		if c.Name() == "serve" {
			return
		}
	}
	t.Fatal("serve subcommand not registered on root")
}

func TestLoadServeConfigMissing(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())
	store, err := config.NewFileStore()
	if err != nil {
		t.Fatal(err)
	}
	_, err = loadServeConfig(store)
	if err == nil || !strings.Contains(err.Error(), "burndown-cli login") {
		t.Fatalf("missing-config error = %v, want a login hint", err)
	}
}

func TestLoadServeConfigIncomplete(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())
	store, err := config.NewFileStore()
	if err != nil {
		t.Fatal(err)
	}
	// Registered API URL but no collector id yet: not serve-ready.
	if err := store.Save(&config.Config{APIURL: "https://x", CollectorKey: "yaahc_k"}); err != nil {
		t.Fatal(err)
	}
	_, err = loadServeConfig(store)
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("incomplete-config error = %v, want an 'incomplete' hint", err)
	}
}

// No serve test may raise a real desktop notification.
func init() { notifyUser = func(string) error { return nil } }

// TestServeAttributesRealisticCodexOTel proves the production runServe path,
// without a static repository override, resolves conversation.id from local
// Codex 0.144.4-style session metadata before the event reaches the backend.
func TestServeAttributesRealisticCodexOTel(t *testing.T) {
	t.Run("automatic", func(t *testing.T) {
		assertServeRepo(t, "", "serve-path-repo")
	})
	t.Run("explicit override", func(t *testing.T) {
		assertServeRepo(t, "configured-repo", "configured-repo")
	})
}

func assertServeRepo(t *testing.T, repoOverride, wantRepo string) {
	t.Helper()

	const conversationID = "019f6448-f7ea-72a0-a1c1-afaf3eabbad0"
	codexHome := t.TempDir()
	repo := filepath.Join(t.TempDir(), "serve-path-repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(codexHome, "sessions", "2026", "07", "14",
		"rollout-2026-07-14T22-38-51-"+conversationID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(sessionPath), 0o700); err != nil {
		t.Fatal(err)
	}
	session := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"cwd\":%q}}\n", conversationID, repo)
	if err := os.WriteFile(sessionPath, []byte(session), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)

	var (
		mu        sync.Mutex
		delivered []api.NormalizedEvent
		wireBody  string
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/ingest/v1/heartbeat", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.HeartbeatOut{
			OK: true, Policy: api.Policy{FlushIntervalSeconds: 1, MaxBatchSize: 100},
		})
	})
	mux.HandleFunc("/ingest/v1/events", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Events []api.NormalizedEvent `json:"events"`
		}
		var raw bytes.Buffer
		body := http.MaxBytesReader(w, r.Body, 1024*1024)
		if _, err := raw.ReadFrom(body); err != nil {
			t.Errorf("read ingest body: %v", err)
		}
		if err := json.Unmarshal(raw.Bytes(), &req); err != nil {
			t.Errorf("decode ingest body: %v", err)
		}
		mu.Lock()
		delivered = append(delivered, req.Events...)
		wireBody += raw.String()
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(api.Counts{Accepted: len(req.Events)})
	})
	backend := httptest.NewServer(mux)
	defer backend.Close()

	configDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, configDir)
	store, err := config.NewFileStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(&config.Config{
		APIURL: backend.URL, CollectorKey: testKey, CollectorID: 43,
		Policy: api.Policy{FlushIntervalSeconds: 1, MaxBatchSize: 100},
	}); err != nil {
		t.Fatal(err)
	}

	port := unusedPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	root := newRootCmd()
	args := []string{"serve", "--port", strconv.Itoa(port)}
	if repoOverride != "" {
		args = append(args, "--repo", repoOverride)
	}
	root.SetArgs(args)
	go func() { done <- root.ExecuteContext(ctx) }()
	waitHTTP(t, "http://127.0.0.1:"+fmt.Sprint(port)+"/healthz")

	payload := realisticCodexOTel(conversationID)
	body, _ := json.Marshal(payload)
	resp, err := http.Post("http://127.0.0.1:"+fmt.Sprint(port)+"/v1/logs", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("runServe: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 1 {
		t.Fatalf("delivered %d events, want 1", len(delivered))
	}
	event := delivered[0]
	if event.Repo == nil || *event.Repo != wantRepo {
		t.Fatalf("repo = %v, want %q", event.Repo, wantRepo)
	}
	if event.EventName == nil || *event.EventName != "codex.api_error" {
		t.Fatalf("event_name = %v, want codex.api_error", event.EventName)
	}
	if event.ErrorMessage == nil || *event.ErrorMessage != "request failed" {
		t.Fatalf("error_message = %v, want request failed", event.ErrorMessage)
	}
	for _, secret := range []string{"SECRET-PROMPT", "SECRET-COMPLETION", "SECRET-TOOL-PAYLOAD"} {
		if strings.Contains(wireBody, secret) {
			t.Fatalf("ingest body leaked %q", secret)
		}
	}
}

func realisticCodexOTel(conversationID string) map[string]any {
	attr := func(key, value string) map[string]any {
		return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
	}
	return map[string]any{"resourceLogs": []any{map[string]any{
		"scopeLogs": []any{map[string]any{
			"logRecords": []any{map[string]any{
				"timeUnixNano": "1750000000000000000",
				"attributes": []any{
					attr("event.name", "codex.api_error"),
					attr("conversation.id", conversationID),
					attr("model", "gpt-5"),
					attr("error.message", "request failed"),
					attr("prompt", "SECRET-PROMPT"),
					attr("completion", "SECRET-COMPLETION"),
					attr("tool_input", "SECRET-TOOL-PAYLOAD"),
				},
			}},
		}},
	}}}
}

// TestRunServePersistsReceiverPort proves serve records the port it actually
// started on into config.json, so a later doctor/status without an explicit
// --port can still find the daemon (issue #59).
func TestRunServePersistsReceiverPort(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, configDir)
	store, err := config.NewFileStore()
	if err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(api.HeartbeatOut{OK: true})
	}))
	defer backend.Close()
	if err := store.Save(&config.Config{
		APIURL: backend.URL, CollectorKey: testKey, CollectorID: 1,
	}); err != nil {
		t.Fatal(err)
	}

	port := unusedPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServe(ctx, port, false, "") }()
	waitHTTP(t, "http://127.0.0.1:"+fmt.Sprint(port)+"/healthz")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("runServe: %v", err)
	}

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.ReceiverPort != port {
		t.Errorf("ReceiverPort = %d, want %d", got.ReceiverPort, port)
	}
}

// registeredCollector saves a serve-ready config, with savedPort as the port the
// collector last used, against a backend that accepts everything.
func registeredCollector(t *testing.T, savedPort int) *config.FileStore {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.HeartbeatOut{OK: true})
	}))
	t.Cleanup(backend.Close)
	t.Setenv(config.EnvConfigDir, t.TempDir())
	store, err := config.NewFileStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(&config.Config{
		APIURL: backend.URL, CollectorKey: testKey, CollectorID: 1, ReceiverPort: savedPort,
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

// occupiedPort returns a port something else holds for the rest of the test.
func occupiedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// runServeCmd runs `serve` until port answers, then stops it.
func runServeCmd(t *testing.T, port int, args ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := newRootCmd()
	root.SetArgs(append([]string{"serve"}, args...))
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()
	waitHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func assertSavedPort(t *testing.T, want int) {
	t.Helper()
	if got, ok := persistedPort(); !ok || got != want {
		t.Errorf("saved port = %d, %t; want %d", got, ok, want)
	}
}

func TestServeWithoutPortUsesSavedPort(t *testing.T) {
	port := unusedPort(t)
	registeredCollector(t, port)

	runServeCmd(t, port)

	assertSavedPort(t, port)
}

func TestServeExplicitPortIsSaved(t *testing.T) {
	port := unusedPort(t)
	registeredCollector(t, unusedPort(t))

	runServeCmd(t, port, "--port", strconv.Itoa(port))

	assertSavedPort(t, port)
}

func TestServeFailedBindKeepsSavedPort(t *testing.T) {
	saved := unusedPort(t)
	registeredCollector(t, saved)

	_, err := runCmd(t, "serve", "--port", strconv.Itoa(occupiedPort(t)))

	if err == nil || !strings.Contains(err.Error(), "cannot bind") {
		t.Fatalf("err = %v, want a bind failure", err)
	}
	assertSavedPort(t, saved)
}

// Issue #101: a manual `serve` must not move the service at the next install.
func TestServiceInstallKeepsPortAfterManualServe(t *testing.T) {
	tests := []struct {
		name      string
		installed bool // the service definition names a port
		bindFails bool
	}{
		{name: "manual serve elsewhere", installed: true},
		{name: "failed bind elsewhere", installed: true, bindFails: true},
		{name: "old definition, failed bind elsewhere", bindFails: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			servicePort, manual := unusedPort(t), unusedPort(t)
			registeredCollector(t, servicePort)
			if tc.bindFails {
				manual = occupiedPort(t)
				if _, err := runCmd(t, "serve", "--port", strconv.Itoa(manual)); err == nil {
					t.Fatal("serve on an occupied port succeeded")
				}
			} else {
				runServeCmd(t, manual, "--port", strconv.Itoa(manual))
			}
			svc := &fakeSetupService{status: platform.Status{State: platform.StateStopped}}
			if tc.installed {
				svc.installedPort = servicePort
			}
			stubPlatformService(t, svc)
			shortenCollectorWait(t, 20*time.Millisecond)

			_, _ = runCmd(t, "service", "install")

			if !slices.Equal(svc.installed, []int{servicePort}) {
				t.Errorf("installed ports = %v, want [%d]", svc.installed, servicePort)
			}
		})
	}
}

type readOnlyStore struct{ config.Store }

func (readOnlyStore) Save(*config.Config) error { return errors.New("disk full") }

func TestStartDaemonReleasesPortWhenSaveFails(t *testing.T) {
	store := registeredCollector(t, unusedPort(t))
	cfg, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	port := unusedPort(t)

	d, err := startDaemon(readOnlyStore{store}, cfg, port, false, "")

	if d != nil || err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("startDaemon = %v, %v; want the save error", d, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = ln.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("port %d not released: %v", port, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func unusedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitHTTP(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not become ready", url)
}
