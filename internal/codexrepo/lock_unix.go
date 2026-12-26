//go:build !windows

package codexrepo

import (
	"os"
	"syscall"
)

// lockFile blocks until it holds an exclusive lock on f. Closing f releases it.
func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}
