package uploader

import (
	"time"

	"github.com/agent-burn-down/desktop-client/internal/config"
)

const (
	// pausedMessage is deliberately fixed: server-supplied text must never reach
	// the OS notification script.
	pausedMessage = "Uploads are paused. Run `burndown-cli login` to resume."
	// notifyInterval is how often the user is reminded while still Degraded.
	notifyInterval = 24 * time.Hour
)

// notifyPaused prompts the user to log in, if a prompt is due. It does not wait
// for the notification, so a slow one cannot stall the upload loop.
func (u *Uploader) notifyPaused() {
	if u.notify == nil || !u.claimNotification() {
		return
	}
	u.notifyWG.Add(1)
	go func() {
		defer u.notifyWG.Done()
		if err := u.notify(pausedMessage); err != nil {
			u.logger.Warn("could not show the uploads-paused notification", "err", err)
		}
	}()
}

// claimNotification reports whether a prompt is due and, if so, records it. The
// time is persisted so restarts do not re-prompt, and also held in memory in
// case the config cannot be saved.
func (u *Uploader) claimNotification() bool {
	// Wall clock only: the monotonic clock stops while a Mac sleeps, which would
	// stretch a daily reminder over several days.
	now := u.now().Round(0)
	u.mu.Lock()
	due := now.Sub(u.notifiedAt) >= notifyInterval
	u.mu.Unlock()
	if !due {
		return false
	}
	notifiedAt := now
	u.mutateConfig(func(cfg *config.Config) {
		last, err := time.Parse(time.RFC3339, cfg.AuthNotifiedAt)
		if err == nil && now.Sub(last) < notifyInterval {
			due, notifiedAt = false, last
			return
		}
		cfg.AuthNotifiedAt = now.Format(time.RFC3339)
	})
	u.mu.Lock()
	u.notifiedAt = notifiedAt
	u.mu.Unlock()
	return due
}
