//go:build !windows

package autostart

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/YgorPerez/devq/internal/guard"
)

// Name is the name of the user's systemd service.
const Name = "devq-watch.service"

func unitPath() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "systemd", "user", Name), err
}

// quote writes one word of a unit file. In commands a dollar has a meaning too.
func quote(s string, command bool) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "\n", " ").Replace(s)
	if command {
		s = strings.ReplaceAll(s, "$", "$$")
	}
	return `"` + s + `"`
}

// environ lets systemctl find the user's services from a program that was not
// started in the user's session.
func environ() []string {
	env := os.Environ()
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		if dir := fmt.Sprintf("/run/user/%d", os.Getuid()); exists(dir) {
			env = append(env, "XDG_RUNTIME_DIR="+dir)
		}
	}
	return env
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Set makes the service, and says whether it differs from what was there. The
// service gets the PATH of this call, because systemd's own lacks the folders
// where gh and t3 often are. When the watcher ends, a release that it started
// must go on, so systemd may end only the watcher itself.
func Set(program string) (changed bool, err error) {
	path, err := unitPath()
	if err != nil {
		return false, err
	}
	unit := "# devq install made it, devq uninstall removes it.\n" +
		"[Unit]\nDescription=Wakes the keepers of the test devices\nStartLimitIntervalSec=0\n\n" +
		"[Service]\nExecStart=" + quote(program, true) + " watch\n" +
		"Environment=" + quote("PATH="+servicePath(), false) + "\n" +
		"KillMode=process\nRestart=always\nRestartSec=60\n\n" +
		"[Install]\nWantedBy=default.target\n"
	old, err := os.ReadFile(path)
	if err == nil && string(old) == unit && Check() == nil {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := guard.WriteFile(path, []byte(unit), 0o644); err != nil {
		return false, err
	}
	_, err = run("systemctl", "--user", "daemon-reload")
	if err == nil {
		_, err = run("systemctl", "--user", "enable", Name)
	}
	if err != nil {
		return false, errors.Join(err, os.Remove(path)) // so that the next call tries again
	}
	return true, nil
}

// servicePath is PATH without repeats and missing folders.
func servicePath() string {
	var dirs []string
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) && !seen[dir] && exists(dir) {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, ":")
}

// Start starts the watcher now. It does nothing while the service runs one.
func Start() error {
	_, err := run("systemctl", "--user", "start", Name)
	return err
}

// Check says what keeps the service from starting the watcher.
func Check() error {
	path, err := unitPath()
	if err != nil {
		return err
	}
	if !exists(path) {
		return ErrMissing
	}
	if _, err := run("systemctl", "--user", "is-enabled", Name); err != nil {
		return fmt.Errorf("the service %s is turned off: %w", Name, err)
	}
	return nil
}

// Remove removes the service and says whether there was one.
func Remove() (was bool, err error) {
	path, err := unitPath()
	if err != nil {
		return false, err
	}
	if !exists(path) {
		return false, nil
	}
	if _, err := run("systemctl", "--user", "disable", "--now", Name); err != nil {
		return true, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return true, err
	}
	_, err = run("systemctl", "--user", "daemon-reload")
	return true, err
}
