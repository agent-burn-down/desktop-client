package credstore

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/agent-burn-down/desktop-client/internal/config"
)

// loggedInConfig is a keychain-backed config with every credential and
// registration field set, alongside the settings logout must keep.
const loggedInConfig = `{"api_url":"https://api.example.com","machine":"laptop",
"receiver_port":9001,"receiver_token":"tok","retention_days":30,
"policy":{"max_batch_size":50},"future_key":{"nested":42},
"collector_key":"","credential_backend":"keychain","collector_id":5,
"user_email":"u@example.com","key_id":7,"key_expires_at":"2027-01-01T00:00:00Z",
"pending_key_id":8,"pending_key_expires_at":"2027-02-01T00:00:00Z",
"old_key_valid_until":"2027-01-02T00:00:00Z","last_rotation_at":"2026-12-01T00:00:00Z",
"rotation_failures":2,"auth_reason":"key_revoked",
"auth_notified_at":"2026-12-01T00:00:00Z","inventory_status":"current",
"inventory_last_upload_at":"2026-12-24T00:00:00Z","inventory_item_count":3}`

func seedRaw(t *testing.T, inner *config.FileStore, raw string) {
	t.Helper()
	if err := os.WriteFile(inner.Path(), []byte(raw), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}
}

func assertCredentialsCleared(t *testing.T, path string) {
	t.Helper()
	got := readPersisted(t, path)
	for field, raw := range got {
		switch field {
		case "collector_key", "user_email":
			if string(raw) != `""` {
				t.Errorf("%s = %s, want empty", field, raw)
			}
		case "collector_id":
			if string(raw) != "0" {
				t.Errorf("%s = %s, want 0", field, raw)
			}
		case "key_expires_at":
			if string(raw) != `""` {
				t.Errorf("%s = %s, want empty", field, raw)
			}
		case "key_id", "pending_key", "pending_key_id", "pending_key_expires_at",
			"old_key_valid_until", "last_rotation_at", "rotation_failures",
			"auth_reason", "auth_notified_at", "credential_backend", "inventory_status",
			"inventory_last_upload_at", "inventory_item_count":
			t.Errorf("%s still present: %s", field, raw)
		}
	}
}

func TestPurgeRemovesBothEntriesAndClearsConfig(t *testing.T) {
	inner := newFileInner(t)
	seedRaw(t, inner, loggedInConfig)
	backend := newFakeBackend()
	backend.data[AccountActiveKey] = "active-secret"
	backend.data[AccountPendingKey] = "pending-secret"

	removed, err := (&Store{inner: inner, backend: backend}).Purge()
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}

	want := []RemovedKey{{Key: "active-secret", ID: 7}, {Key: "pending-secret", ID: 8}}
	if !slices.Equal(removed, want) {
		t.Errorf("removed = %+v, want %+v", removed, want)
	}
	if len(backend.data) != 0 {
		t.Errorf("backend still holds %v", backend.data)
	}
	assertCredentialsCleared(t, inner.Path())
	cfg, err := inner.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.APIURL != "https://api.example.com" || cfg.Machine != "laptop" ||
		cfg.ReceiverPort != 9001 || cfg.ReceiverToken != "tok" || cfg.RetentionDays != 30 ||
		cfg.Policy.MaxBatchSize != 50 {
		t.Errorf("settings not preserved: %+v", cfg)
	}
	if _, ok := readPersisted(t, inner.Path())["future_key"]; !ok {
		t.Error("unknown field was dropped")
	}
}

func TestPurgeReportsWhatWasStored(t *testing.T) {
	boom := errors.New("keychain locked")
	tests := []struct {
		name    string
		config  string // "" means no config file
		entries map[Account]string
		getErr  error
		want    []RemovedKey
	}{
		{name: "active only", config: `{"credential_backend":"keychain","key_id":7}`,
			entries: map[Account]string{AccountActiveKey: "a"},
			want:    []RemovedKey{{Key: "a", ID: 7}}},
		{name: "pending only", config: `{"pending_key_id":8}`,
			entries: map[Account]string{AccountPendingKey: "p"},
			want:    []RemovedKey{{Key: "p", ID: 8}}},
		{name: "plaintext keys in the file",
			config: `{"collector_key":"a","pending_key":"p","pending_key_id":8}`,
			want:   []RemovedKey{{Key: "a"}, {Key: "p", ID: 8}}},
		{name: "orphans left by a downgrade", config: `{"machine":"m"}`,
			entries: map[Account]string{AccountActiveKey: "a"},
			want:    []RemovedKey{{Key: "a"}}},
		{name: "older key orphaned beside the file's key",
			config:  `{"collector_key":"new","credential_backend":"keychain","key_id":7}`,
			entries: map[Account]string{AccountActiveKey: "old"},
			want:    []RemovedKey{{Key: "new"}, {Key: "old"}}},
		{name: "same key in both places", config: `{"collector_key":"a","key_id":7}`,
			entries: map[Account]string{AccountActiveKey: "a"},
			want:    []RemovedKey{{Key: "a", ID: 7}}},
		{name: "entry missing", config: `{"credential_backend":"keychain","key_id":7}`,
			want: []RemovedKey{{ID: 7}}},
		{name: "entry unreadable", config: `{"credential_backend":"keychain"}`,
			getErr: boom, want: []RemovedKey{{}, {}}},
		{name: "no config, orphaned entry",
			entries: map[Account]string{AccountActiveKey: "a"},
			want:    []RemovedKey{{Key: "a"}}},
		{name: "no config, nothing stored"},
		{name: "logged out config", config: `{"collector_key":"","machine":"m"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inner := newFileInner(t)
			if tc.config != "" {
				seedRaw(t, inner, tc.config)
			}
			backend := newFakeBackend()
			for account, secret := range tc.entries {
				backend.data[account] = secret
			}
			backend.getErr[AccountActiveKey] = tc.getErr
			backend.getErr[AccountPendingKey] = tc.getErr
			s := &Store{inner: inner, backend: backend}

			removed, err := s.Purge()
			if err != nil {
				t.Fatalf("Purge: %v", err)
			}
			if !slices.Equal(removed, tc.want) {
				t.Errorf("removed = %+v, want %+v", removed, tc.want)
			}
			if len(backend.data) != 0 {
				t.Errorf("backend still holds %v", backend.data)
			}
			if _, err := os.Stat(inner.Path()); (err == nil) != (tc.config != "") {
				t.Errorf("config file existence changed: %v", err)
			}

			again, err := s.Purge()
			if err != nil || (tc.getErr == nil && len(again) != 0) {
				t.Errorf("second Purge = (%+v, %v), want nothing removed", again, err)
			}
		})
	}
}

func TestPurgeKeychainDeleteFailureKeepsConfig(t *testing.T) {
	for _, failing := range []Account{AccountActiveKey, AccountPendingKey} {
		t.Run(string(failing), func(t *testing.T) {
			inner := newFileInner(t)
			seedRaw(t, inner, loggedInConfig)
			backend := newFakeBackend()
			backend.data[AccountActiveKey] = "a"
			backend.data[AccountPendingKey] = "p"
			boom := errors.New("keychain locked")
			backend.delErr[failing] = boom

			held, err := (&Store{inner: inner, backend: backend}).Purge()

			want := []RemovedKey{{Key: "a", ID: 7}, {Key: "p", ID: 8}}
			if !errors.Is(err, boom) || !slices.Equal(held, want) {
				t.Errorf("Purge = (%+v, %v), want %+v and the delete error", held, err, want)
			}
			if _, held := backend.data[failing]; !held || len(backend.data) != 1 {
				t.Errorf("want only the failing entry left, got %v", backend.data)
			}
			if raw, _ := os.ReadFile(inner.Path()); string(raw) != loggedInConfig {
				t.Errorf("config changed after a failed delete: %s", raw)
			}
		})
	}
}

func TestPurgeCorruptConfigStillDeletesEntriesButFails(t *testing.T) {
	inner := newFileInner(t)
	seedRaw(t, inner, "{not json")
	backend := newFakeBackend()
	backend.data[AccountActiveKey] = "a"

	held, err := (&Store{inner: inner, backend: backend}).Purge()

	if err == nil {
		t.Fatal("expected an error: the file may still hold a key")
	}
	if !slices.Equal(held, []RemovedKey{{Key: "a"}}) {
		t.Errorf("held = %+v, want the deleted key named", held)
	}
	if len(backend.data) != 0 {
		t.Errorf("backend still holds %v", backend.data)
	}
}

func TestPurgeReportsSaveFailure(t *testing.T) {
	boom := errors.New("disk full")
	inner := &fakeConfigStore{cfg: &config.Config{CollectorKey: "a"}, saveErr: boom}

	held, err := (&Store{inner: inner, backend: newFakeBackend()}).Purge()

	if !errors.Is(err, boom) || !slices.Equal(held, []RemovedKey{{Key: "a"}}) {
		t.Errorf("Purge = (%+v, %v), want the key named and %v", held, err, boom)
	}
}

// BURNDOWN_CONFIG_DIR forces the file backend, even when it names a directory
// whose key is in the keychain.
func TestPurgeRefusesAKeyTheFileBackendCannotReach(t *testing.T) {
	inner := newFileInner(t)
	seedRaw(t, inner, loggedInConfig)

	_, err := (&Store{inner: inner, backend: fileBackend{}, forced: true}).Purge()

	if err == nil || !strings.Contains(err.Error(), config.EnvConfigDir) {
		t.Errorf("err = %v, want a failure naming %s", err, config.EnvConfigDir)
	}
	if raw, _ := os.ReadFile(inner.Path()); string(raw) != loggedInConfig {
		t.Errorf("config changed though the key is still stored: %s", raw)
	}
}
