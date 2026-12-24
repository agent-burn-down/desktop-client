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
// keys it held, active first, even on an error, so they can still be revoked.
// It does not revoke them on the server.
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
	if cfg.CredentialBackend == BackendKeychain && s.backend.Name() != BackendKeychain {
		return nil, fmt.Errorf("the collector key is in the OS keychain, which cannot be "+
			"reached here; unset %s if it is set, then try again", config.EnvConfigDir)
	}
	keys := s.storedKeys(cfg)
	err := errors.Join(s.backend.Delete(AccountActiveKey), s.backend.Delete(AccountPendingKey))
	if err != nil {
		return keys, fmt.Errorf("delete collector key from %s: %w", s.backend.Name(), err)
	}
	if missing {
		return keys, nil
	}
	if loadErr != nil {
		return keys, fmt.Errorf("clear the config file, which may still hold the key: %w", loadErr)
	}
	clearCredentials(cfg)
	if err := s.inner.Save(cfg); err != nil {
		return keys, fmt.Errorf("clear the config file: %w", err)
	}
	return keys, nil
}

// storedKeys reports the active and pending keys held by cfg or the backend.
func (s *Store) storedKeys(cfg *config.Config) []RemovedKey {
	migrated := cfg.CredentialBackend == BackendKeychain
	active := s.keysFor(AccountActiveKey, cfg.CollectorKey, cfg.KeyID, migrated)
	pending := s.keysFor(AccountPendingKey, cfg.PendingKey, cfg.PendingKeyID,
		cfg.PendingKeyID != 0)
	return append(active, pending...)
}

// keysFor reports the keys held for one account. A downgrade can leave an older
// key in the backend beside the file's, and then id could belong to either, so
// neither is given one. An unreadable entry is reported without its key, since
// it cannot be shown to be absent.
func (s *Store) keysFor(account Account, plaintext string, id int64, expected bool) []RemovedKey {
	secret, found, err := s.backend.Get(account)
	if plaintext == "" {
		if found || err != nil || expected {
			return []RemovedKey{{Key: secret, ID: id}}
		}
		return nil
	}
	if found && secret != plaintext {
		return []RemovedKey{{Key: plaintext}, {Key: secret}}
	}
	return []RemovedKey{{Key: plaintext, ID: id}}
}

// clearCredentials blanks every credential and registration field, keeping the
// machine's settings.
func clearCredentials(cfg *config.Config) {
	cfg.CollectorKey, cfg.PendingKey, cfg.CredentialBackend = "", "", ""
	cfg.KeyID, cfg.PendingKeyID, cfg.CollectorID = 0, 0, 0
	cfg.KeyExpiresAt, cfg.PendingKeyExpires, cfg.OldKeyValidUntil = "", "", ""
	cfg.LastRotationAt, cfg.RotationFailures = "", 0
	cfg.AuthReason, cfg.AuthNotifiedAt, cfg.UserEmail = "", "", ""
	cfg.InventoryStatus, cfg.InventoryLastUploadAt, cfg.InventoryItemCount = "", "", 0
}
