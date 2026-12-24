package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/credstore"
	"github.com/agent-burn-down/desktop-client/internal/platform"
)

const logoutKey = "abd_abcdefghij_SECRET_TAIL"

// logoutEnv isolates a logout run: a temp config dir (which also forces the
// file backend, so the real keychain is never touched), a fake service, and a
// fake /healthz probe so no real collector is contacted.
func logoutEnv(t *testing.T, svc *logoutService, answering bool) {
	t.Helper()
	t.Setenv(config.EnvConfigDir, t.TempDir())
	stubPlatformService(t, svc)
	original := probeCollector
	probeCollector = func(context.Context, int) (*healthz, error) {
		if answering {
			return &healthz{OK: true}, nil
		}
		return nil, errors.New("connection refused")
	}
	t.Cleanup(func() { probeCollector = original })
}

type logoutService struct {
	fakeSetupService
	stopErr error
	stops   int
}

func (s *logoutService) Stop() error {
	s.stops++
	return s.stopErr
}

func serviceIn(state platform.State) *logoutService {
	return &logoutService{fakeSetupService: fakeSetupService{
		status: platform.Status{State: state}}}
}

func seedLogin(t *testing.T) *config.FileStore {
	t.Helper()
	store, err := config.NewFileStore()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{CollectorKey: logoutKey, KeyID: 7, ReceiverPort: 9001}
	if err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	return store
}

func storedKey(t *testing.T, store *config.FileStore) string {
	t.Helper()
	cfg, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.CollectorKey
}

func assertContains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output missing %q:\n%s", w, out)
		}
	}
}

func assertOmits(t *testing.T, out string, banned ...string) {
	t.Helper()
	for _, b := range banned {
		if strings.Contains(out, b) {
			t.Errorf("output should not contain %q:\n%s", b, out)
		}
	}
}

func TestLogoutRemovesKeyAndSaysItStaysValid(t *testing.T) {
	svc := serviceIn(platform.StateRunning)
	logoutEnv(t, svc, false)
	store := seedLogin(t)

	out, err := runCmd(t, "logout")
	if err != nil {
		t.Fatalf("logout: %v", err)
	}

	if got := storedKey(t, store); got != "" {
		t.Errorf("collector key still stored: %q", got)
	}
	if svc.stops != 1 {
		t.Errorf("Stop calls = %d, want 1", svc.stops)
	}
	assertContains(t, out, "Stopped the collector service", "abd_abcdefghij", "key id 7",
		"still valid on the server", "90 days", "org admin", "burndown-cli login",
		"burndown-cli service start", "burndown-cli service uninstall")
	assertOmits(t, out, logoutKey, "SECRET_TAIL", "warning")
}

func TestLogoutWithoutARunningService(t *testing.T) {
	// A loaded job between crash restarts reports as stopped, and launchd could
	// relaunch it during the purge, so only a missing service skips Stop.
	stops := map[platform.State]int{platform.StateStopped: 1, platform.StateNotInstalled: 0}
	for state, want := range stops {
		t.Run(string(state), func(t *testing.T) {
			svc := serviceIn(state)
			logoutEnv(t, svc, false)
			store := seedLogin(t)

			out, err := runCmd(t, "logout")
			if err != nil {
				t.Fatalf("logout: %v", err)
			}
			if svc.stops != want || storedKey(t, store) != "" {
				t.Errorf("stops = %d, want %d; key = %q", svc.stops, want, storedKey(t, store))
			}
			assertOmits(t, out, "Stopped the collector service")
			if got := strings.Contains(out, "service uninstall"); got != (want == 1) {
				t.Errorf("uninstall note shown = %t for a %s service:\n%s", got, state, out)
			}
		})
	}
}

func TestLogoutWorksWithoutServiceSupport(t *testing.T) {
	logoutEnv(t, serviceIn(platform.StateRunning), false)
	newPlatformService = func() (platform.Service, error) { return nil, platform.ErrUnsupported }
	store := seedLogin(t)

	if _, err := runCmd(t, "logout"); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if got := storedKey(t, store); got != "" {
		t.Errorf("collector key still stored: %q", got)
	}
}

func TestLogoutKeepsKeyWhenServiceCannotBeStopped(t *testing.T) {
	boom := errors.New("boom")
	tests := map[string]func(*logoutService){
		"stop fails":   func(s *logoutService) { s.stopErr = boom },
		"status fails": func(s *logoutService) { s.statusErr = boom },
	}
	for name, breakService := range tests {
		t.Run(name, func(t *testing.T) {
			svc := serviceIn(platform.StateRunning)
			breakService(svc)
			logoutEnv(t, svc, false)
			store := seedLogin(t)

			out, err := runCmd(t, "logout")

			if !errors.Is(err, boom) || !strings.Contains(err.Error(), "not removed") {
				t.Errorf("err = %v, want a clear failure wrapping %v", err, boom)
			}
			if got := storedKey(t, store); got != logoutKey {
				t.Errorf("key = %q, want it left in place", got)
			}
			assertOmits(t, out, "Removed", logoutKey)
		})
	}
}

func TestLogoutWarnsWhenACollectorStillAnswers(t *testing.T) {
	logoutEnv(t, serviceIn(platform.StateNotInstalled), true)
	store := seedLogin(t)

	out, err := runCmd(t, "logout")
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	if got := storedKey(t, store); got != "" {
		t.Errorf("collector key still stored: %q", got)
	}
	assertContains(t, out, "warning", "127.0.0.1:9001", "still holds the key")
}

func TestLogoutWithNothingStored(t *testing.T) {
	logoutEnv(t, serviceIn(platform.StateNotInstalled), false)

	for range 2 {
		out, err := runCmd(t, "logout")
		if err != nil {
			t.Fatalf("logout: %v", err)
		}
		assertContains(t, out, "No collector key was stored", "burndown-cli login")
		assertOmits(t, out, "Removed", "still valid")
	}
	path := filepath.Join(os.Getenv(config.EnvConfigDir), "config.json")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("logout should not create a config file: %v", err)
	}
}

type failingPurger struct{ err error }

func (f failingPurger) Purge() ([]credstore.RemovedKey, error) {
	return []credstore.RemovedKey{{Key: logoutKey, ID: 7}}, f.err
}

func TestLogoutDoesNotClaimSuccessWhenPurgeFails(t *testing.T) {
	logoutEnv(t, serviceIn(platform.StateRunning), false)
	boom := errors.New("keychain locked")
	original := openPurger
	openPurger = func() (purger, error) { return failingPurger{boom}, nil }
	t.Cleanup(func() { openPurger = original })

	out, err := runCmd(t, "logout")

	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "logout incomplete") {
		t.Errorf("err = %v, want an incomplete logout wrapping %v", err, boom)
	}
	// A rerun may no longer be able to name the key, so this run must.
	assertContains(t, out, "Stopped the collector service", "abd_abcdefghij", "key id 7")
	assertOmits(t, out, "Removed", "No collector key", "SECRET_TAIL")
}
