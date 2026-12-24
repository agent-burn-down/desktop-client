package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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
// through handler. Config holds the collector's port, as `serve` saves it.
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
	if err := store.Save(&config.Config{ReceiverPort: port}); err != nil {
		t.Fatal(err)
	}
	stubPlatformService(t, &fakeSetupService{
		status: platform.Status{State: state, PID: 42}})
	shortenCollectorWait(t, 500*time.Millisecond)
}

// shortenCollectorWait makes the collector startup wait give up after timeout.
func shortenCollectorWait(t *testing.T, timeout time.Duration) {
	t.Helper()
	originalTimeout, originalPoll := collectorStartTimeout, collectorStartPoll
	collectorStartTimeout, collectorStartPoll = timeout, 5*time.Millisecond
	t.Cleanup(func() {
		collectorStartTimeout, collectorStartPoll = originalTimeout, originalPoll
	})
}

// stoppedService stubs a service that never reports running, so the wait always
// times out, even if a real collector is listening on the probed port.
func stoppedService(t *testing.T) *fakeSetupService {
	t.Helper()
	t.Setenv(config.EnvConfigDir, t.TempDir())
	svc := &fakeSetupService{status: platform.Status{State: platform.StateStopped}}
	stubPlatformService(t, svc)
	shortenCollectorWait(t, 20*time.Millisecond)
	return svc
}

func TestServiceInstallChoosesPort(t *testing.T) {
	tests := []struct {
		name      string
		installed int // port in the service definition; 0 means none
		saved     int // 0 means no config saved
		args      []string
		want      int
	}{
		{name: "installed port beats saved port", installed: 8766, saved: 8765, want: 8766},
		{name: "installed port with nothing saved", installed: 8766, want: 8766},
		{name: "flag beats installed port", installed: 8766, saved: 8767,
			args: []string{"--port", "9000"}, want: 9000},
		{name: "flag naming the default beats installed port", installed: 8766,
			args: []string{"--port", "8765"}, want: 8765},
		{name: "saved port", saved: 8766, want: 8766},
		{name: "default when nothing saved", want: 8765},
		{name: "default when saved port is out of range", saved: 70000, want: 8765},
		{name: "flag beats saved port", saved: 8766, args: []string{"--port", "9000"}, want: 9000},
		{name: "flag naming the default beats saved port", saved: 8766,
			args: []string{"--port", "8765"}, want: 8765},
		{name: "lowest port", args: []string{"--port", "1"}, want: 1},
		{name: "highest port", args: []string{"--port", "65535"}, want: 65535},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := stoppedService(t)
			svc.installedPort = tc.installed
			if tc.saved != 0 {
				saveReceiverPort(t, tc.saved)
			}

			_, err := runCmd(t, append([]string{"service", "install"}, tc.args...)...)

			if !slices.Equal(svc.installed, []int{tc.want}) {
				t.Errorf("installed ports = %v, want [%d]", svc.installed, tc.want)
			}
			probed := fmt.Sprintf("127.0.0.1:%d after", tc.want)
			if err == nil || !strings.Contains(err.Error(), probed) {
				t.Errorf("err = %v, want a timeout naming %q", err, probed)
			}
		})
	}
}

func TestServiceInstallAcceptsRepo(t *testing.T) {
	svc := stoppedService(t)
	_, err := runCmd(t, "service", "install", "--repo", "team/repo")
	if err == nil || !strings.Contains(err.Error(), "service loaded, but its collector is not running") {
		t.Fatalf("err = %v, want the collector timeout after installing the service", err)
	}
	if len(svc.installedRepos) != 1 || svc.installedRepos[0] != "team/repo" {
		t.Fatalf("installed repositories = %v, want [team/repo]", svc.installedRepos)
	}
}

func TestServiceInstallRejectsInvalidPort(t *testing.T) {
	for _, port := range []string{"0", "-1", "65536"} {
		t.Run(port, func(t *testing.T) {
			svc := stoppedService(t)
			saveReceiverPort(t, 8766)

			_, err := runCmd(t, "service", "install", "--port="+port)

			if err == nil || !strings.Contains(err.Error(), "invalid --port "+port) {
				t.Errorf("err = %v, want invalid --port %s", err, port)
			}
			if len(svc.installed) != 0 {
				t.Errorf("installed ports = %v, want no Install call", svc.installed)
			}
		})
	}
}

func TestServiceInstallProbesFlagPortNotSavedPort(t *testing.T) {
	var probes atomic.Int32
	serviceWithHealthz(t, platform.StateRunning, func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	port, ok := persistedPort()
	if !ok {
		t.Fatal("no saved port")
	}
	closed, _ := fakeReceiver()
	saveReceiverPort(t, serverPort(t, closed))
	closed.Close()

	if _, err := runCmd(t, "service", "install", "--port", strconv.Itoa(port)); err != nil {
		t.Fatalf("service install: %v", err)
	}
	if probes.Load() != 1 {
		t.Errorf("probes = %d, want 1 on the flag's port", probes.Load())
	}
}

// With no port readable from the service definition, the saved port is all there
// is, and the service saves its own only once bound, after the wait has begun.
func TestServiceStartFollowsSavedPortChange(t *testing.T) {
	var probes atomic.Int32
	current := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(current.Close)
	currentPort := serverPort(t, current)
	// The previously saved port: on its first probe the saved port moves.
	serviceWithHealthz(t, platform.StateRunning, func(w http.ResponseWriter, _ *http.Request) {
		store, err := config.NewFileStore()
		if err == nil {
			err = store.Save(&config.Config{ReceiverPort: currentPort})
		}
		if err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	if _, err := runCmd(t, "service", "start"); err != nil {
		t.Fatalf("service start: %v", err)
	}
	if probes.Load() != 1 {
		t.Errorf("probes on the new port = %d, want 1", probes.Load())
	}
}

// A manual `serve` elsewhere leaves its port saved, and could answer there
// before the service has bound its own.
func TestServiceStartProbesInstalledPortNotSavedPort(t *testing.T) {
	var installedProbes, savedProbes atomic.Int32
	installed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		installedProbes.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(installed.Close)
	serviceWithHealthz(t, platform.StateRunning, func(w http.ResponseWriter, _ *http.Request) {
		savedProbes.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	stubPlatformService(t, &fakeSetupService{
		status:        platform.Status{State: platform.StateRunning, PID: 42},
		installedPort: serverPort(t, installed),
	})

	if _, err := runCmd(t, "service", "start"); err != nil {
		t.Fatalf("service start: %v", err)
	}
	if installedProbes.Load() != 1 || savedProbes.Load() != 0 {
		t.Errorf("probes = %d installed, %d saved; want 1, 0",
			installedProbes.Load(), savedProbes.Load())
	}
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
