package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/platform"
)

func TestServiceSubcommandsWired(t *testing.T) {
	cmd := newServiceCmd()
	got := map[string]bool{}
	for _, c := range cmd.Commands() {
		got[c.Name()] = true
	}
	for _, want := range []string{"install", "uninstall", "start", "stop", "status"} {
		if !got[want] {
			t.Errorf("service command missing subcommand %q", want)
		}
	}
}

// serviceWithHealthz stubs a running service whose collector answers /healthz
// through handler. Config holds a different port, as a manual `serve --port`
// leaves behind, which the service must ignore.
func serviceWithHealthz(t *testing.T, state platform.State, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.EnvConfigDir, t.TempDir())
	store, err := config.NewFileStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(&config.Config{ReceiverPort: 1}); err != nil {
		t.Fatal(err)
	}
	stubPlatformService(t, &fakeSetupService{
		status: platform.Status{State: state, PID: 42}})

	timeout, poll, original := collectorStartTimeout, collectorStartPoll, servicePort
	servicePort = port
	collectorStartTimeout, collectorStartPoll = 500*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() {
		collectorStartTimeout, collectorStartPoll, servicePort = timeout, poll, original
	})
}

func TestServiceStartWaitsForCollector(t *testing.T) {
	for _, action := range []string{"install", "start"} {
		t.Run(action, func(t *testing.T) {
			var probes atomic.Int32
			serviceWithHealthz(t, platform.StateRunning, func(w http.ResponseWriter, _ *http.Request) {
				if probes.Add(1) < 3 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			})
			out, err := runCmd(t, "service", action)
			if err != nil {
				t.Fatalf("service %s: %v", action, err)
			}
			if probes.Load() != 3 {
				t.Errorf("probes = %d, want 3", probes.Load())
			}
			if !strings.Contains(out, "running (pid 42)") {
				t.Errorf("output = %q, want the running status", out)
			}
		})
	}
}

func TestServiceStartFailsWhenCollectorNeverAnswers(t *testing.T) {
	for _, action := range []string{"install", "start"} {
		t.Run(action, func(t *testing.T) {
			serviceWithHealthz(t, platform.StateRunning, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			out, err := runCmd(t, "service", action)
			if err == nil || !strings.Contains(err.Error(), "burndown-cli doctor") {
				t.Fatalf("err = %v, want a hint to run doctor", err)
			}
			if strings.Contains(out, "Service started") || strings.Contains(out, "Service installed") {
				t.Errorf("reported success: %q", out)
			}
		})
	}
}

func TestServiceStartFailsWhenAnotherCollectorAnswers(t *testing.T) {
	serviceWithHealthz(t, platform.StateStopped, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	if _, err := runCmd(t, "service", "start"); err == nil {
		t.Fatal("expected an error when the service itself is not running")
	}
}
