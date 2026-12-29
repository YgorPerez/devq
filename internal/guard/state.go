package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/filelock"
)

const (
	liftedFile = "guard-off.json"   // when the guard of each lifted device comes back
	filesFile  = "guard-files.json" // the adb files with a guard, by path
)

func readLifted() (map[string]time.Time, error) {
	lifted := map[string]time.Time{}
	return lifted, readState(liftedFile, &lifted)
}

// Lift takes the guard off the device until then. A time that has passed puts
// it back.
func Lift(name string, until time.Time) error {
	return change(liftedFile, func(lifted map[string]time.Time) { lifted[name] = until })
}

func change[V any](name string, change func(map[string]V)) error {
	dir, err := dirs.Settings()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return filelock.Do(filepath.Join(dir, name+".lock"), func() error {
		state := map[string]V{}
		if err := readState(name, &state); err != nil {
			return err
		}
		change(state)
		data, err := json.MarshalIndent(state, "", "  ")
		if err != nil {
			return err
		}
		return WriteFile(filepath.Join(dir, name), append(data, '\n'), 0o600)
	})
}

func readState(name string, state any) error {
	dir, err := dirs.Settings()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	data, err := ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, state); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// ReadFile reads a file that WriteFile may be replacing right now.
func ReadFile(path string) (data []byte, err error) {
	err = patiently(func() (err error) { data, err = os.ReadFile(path); return err })
	return data, err
}

// WriteFile puts the content at path whole or not at all.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), mode); err != nil {
		return err
	}
	return patiently(func() error { return os.Rename(f.Name(), path) })
}

// patiently repeats what Windows refuses while another program, often the virus
// scanner, has the file open.
func patiently(f func() error) error {
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		err := f()
		if err == nil || !busy(err) || time.Since(start) > 3*time.Second {
			return err
		}
	}
}
