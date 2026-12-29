// Package filelock keeps two devq processes from changing the same files at once.
package filelock

import (
	"errors"
	"fmt"
	"time"
)

// ErrLocked says that another process holds the lock file.
var ErrLocked = errors.New("another devq is using it")

const limit = 5 * time.Minute

// Do runs f while no other process holds the lock file at path. The system
// drops the lock when its process ends, however it ends.
func Do(path string, f func() error) error {
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		release, err := tryLock(path)
		if err == nil {
			return errors.Join(f(), release())
		}
		if !errors.Is(err, ErrLocked) || time.Since(start) > limit {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
}

// Try is Do that fails at once when another process holds the lock file.
func Try(path string, f func() error) error {
	release, err := tryLock(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return errors.Join(f(), release())
}
