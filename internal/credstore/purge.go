package credstore

import (
	"errors"
	"fmt"
	"os"

	"github.com/agent-burn-down/desktop-client/internal/config"
)

// RemovedKey describes a collector key that Purge removed. Key is the full
// secret and is empty when it could not be read back; ID is zero when unknown.
type RemovedKey struct {
	Key string
	ID  int64
}

// Purge removes the collector credentials from this machine and reports the
// keys it held, active first. It does not revoke them on the server.
//
// Both backend entries are deleted whatever the config file says, so entries
// orphaned by a downgrade or a lost config go too. If a delete fails, the
// config file is left as it was and an error is returned.
func (s *Store) Purge() ([]RemovedKey, error) {
	cfg, loadErr := s.inner.Load()
	missing := errors.Is(loadErr, os.ErrNotExist)
	if loadErr != nil {
		cfg = &config.Config{}
	}
	keys := s.storedKeys(cfg)
	err := errors.Join(s.backend.Delete(AccountActiveKey), s.backend.Delete(AccountPendingKey))
	if err != nil {
		return nil, fmt.Errorf("delete collector key from %s: %w", s.backend.Name(), err)
	}
	if missing {
		return keys, nil
	}
	if loadErr != nil {
		return nil, fmt.Errorf("clear the config file, which may still hold the key: %w", loadErr)
	}
	clearCredentials(cfg)
	if err := s.inner.Save(cfg); err != nil {
		return nil, fmt.Errorf("clear the config file: %w", err)
	}
	return keys, nil
}

// storedKeys reports the active and pending keys held by cfg or the backend.
func (s *Store) storedKeys(cfg *config.Config) []RemovedKey {
	var keys []RemovedKey
	active, found := s.storedKey(AccountActiveKey, cfg.CollectorKey)
	if found || cfg.CredentialBackend == BackendKeychain {
		keys = append(keys, RemovedKey{Key: active, ID: cfg.KeyID})
	}
	pending, found := s.storedKey(AccountPendingKey, cfg.PendingKey)
	if found || cfg.PendingKeyID != 0 {
		keys = append(keys, RemovedKey{Key: pending, ID: cfg.PendingKeyID})
	}
	return keys
}

// storedKey returns plaintext if the file holds it, else the backend's copy. An
// unreadable entry counts as found: it cannot be shown to be absent.
func (s *Store) storedKey(account Account, plaintext string) (string, bool) {
	if plaintext != "" {
		return plaintext, true
	}
	secret, found, err := s.backend.Get(account)
	return secret, found || err != nil
}

// clearCredentials blanks every credential and registration field, keeping the
// machine's settings.
func clearCredentials(cfg *config.Config) {
	cfg.CollectorKey, cfg.PendingKey, cfg.CredentialBackend = "", "", ""
	cfg.KeyID, cfg.PendingKeyID, cfg.CollectorID = 0, 0, 0
	cfg.KeyExpiresAt, cfg.PendingKeyExpires, cfg.OldKeyValidUntil = "", "", ""
	cfg.LastRotationAt, cfg.RotationFailures = "", 0
	cfg.AuthReason, cfg.UserEmail = "", ""
}
