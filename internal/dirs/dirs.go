// Package dirs says where devq keeps its files on this machine.
package dirs

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/YgorPerez/devq/internal/seam"
)

// Settings is the folder of what must last: the settings, the state of the
// guard, the watcher and the sessions, and the keys. Nobody empties it as they
// would a cache.
func Settings() (string, error) {
	base := os.UserConfigDir
	if runtime.GOOS == "windows" {
		base = os.UserCacheDir // LOCALAPPDATA, which does not roam
	}
	return in(base)
}

// Cache is the folder of the local copy of the queue and of the requests' files.
// On Windows it is the same one.
func Cache() (string, error) { return in(os.UserCacheDir) }

func in(base func() (string, error)) (string, error) {
	if dir := seam.Get("DEVQ_HOME"); dir != "" {
		return filepath.Abs(dir)
	}
	dir, err := base()
	if err != nil {
		return "", fmt.Errorf("no folder for devq's own files: %w", err)
	}
	return filepath.Join(dir, "devq"), nil
}
