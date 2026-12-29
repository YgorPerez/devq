package command

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/filelock"
	"github.com/YgorPerez/devq/internal/guard"
)

// The watcher and devq install talk through three files in dirs.Settings. The
// watcher holds watch.lock while it runs. Install holds watch-stop.lock to ask it
// to end between two passes; the system drops that when install is killed, so
// nothing keeps a later watcher from starting.
const (
	watchLock   = "watch.lock"
	stopLock    = "watch-stop.lock"
	runningFile = "watch-running.json"
)

// running is what a watcher says of itself when it starts.
type running struct {
	PID      int    `json:"pid"`
	Program  string `json:"program"`  // the hash of its file
	Settings string `json:"settings"` // the hash of its settings
}

func hashOf(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func noteRunning(home string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	r, err := wantRunning(home, self)
	if err != nil {
		return err
	}
	r.PID = os.Getpid()
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return guard.WriteFile(filepath.Join(home, runningFile), data, 0o600)
}

// wantRunning is what a watcher of this program with the settings of now says.
func wantRunning(home, program string) (r running, err error) {
	if r.Program, err = hashOf(program); err != nil {
		return r, err
	}
	if r.Settings, err = hashOf(filepath.Join(home, settingsFile)); err != nil {
		return r, err
	}
	// The watcher also reads this one once, when it starts.
	devices, err := hashOf(filepath.Join(home, device.File))
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	r.Settings += " " + devices
	return r, err
}

// lockHeld looks whether another process holds the lock file, and makes none. To
// look is to hold it for an instant, so it looks again before it says yes.
func lockHeld(path string) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	var err error
	for range 3 {
		if err = filelock.Try(path, func() error { return nil }); err == nil {
			return false, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	if errors.Is(err, filelock.ErrLocked) {
		return true, nil
	}
	return false, err
}

func stopAsked(home string) (bool, error) { return lockHeld(filepath.Join(home, stopLock)) }

// watching returns what the running watcher says of itself, or nil when none runs.
func watching(home string) (*running, error) {
	if held, err := lockHeld(filepath.Join(home, watchLock)); err != nil || !held {
		return nil, err
	}
	r := new(running) // empty for a watcher that has just started
	data, err := guard.ReadFile(filepath.Join(home, runningFile))
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	return r, json.Unmarshal(data, r)
}

// whileWatching runs f as this machine's only watcher. A devq that looks whether
// a watcher runs holds the lock for an instant, so one refusal means nothing.
func whileWatching(home string, f func() error) error {
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		began := false
		err := filelock.Try(filepath.Join(home, watchLock), func() error {
			began = true
			return f()
		})
		if began || !errors.Is(err, filelock.ErrLocked) || time.Since(start) > time.Second {
			return err
		}
	}
}

// withoutWatcher ends the watcher, if one runs, after its pass, and runs f while
// none can start.
func withoutWatcher(home string, f func() error) error {
	return filelock.Do(filepath.Join(home, stopLock), func() error {
		err := filelock.Do(filepath.Join(home, watchLock), func() error {
			err := os.Remove(filepath.Join(home, runningFile))
			if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("the watcher does not end: %w", err)
		}
		return f()
	})
}
