//go:build !windows

package singleton

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// lockPath is a variable so tests can isolate themselves from a real instance.
// It sits beside the config document rather than in the temporary directory,
// which macOS purges of files left unopened for three days: the guard of a
// long-running instance would go with it.
var lockPath = defaultLockPath()

func defaultLockPath() string {
	root, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(root, "meterAI", "meterAI.lock")
}

// Acquire takes the single-instance guard using an advisory flock. Unlike a
// PID file, the lock is released by the kernel when the process dies, so a
// crash cannot strand it.
func Acquire() (Release, error) {
	if lockPath == "" {
		return nil, errors.New("locate the OS config directory for the lock file")
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	// O_NOFOLLOW: the file is never anything but a lock, so a symlink planted in
	// its place has no reason to be followed.
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("lock %q: %w", lockPath, err)
	}
	return func() error {
		// Closing the descriptor drops the flock; unlocking first makes the
		// intent explicit and surfaces an error if the descriptor was already
		// invalidated.
		if err := unix.Flock(int(file.Fd()), unix.LOCK_UN); err != nil {
			_ = file.Close()
			return fmt.Errorf("unlock %q: %w", lockPath, err)
		}
		return file.Close()
	}, nil
}
