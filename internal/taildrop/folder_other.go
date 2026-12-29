//go:build !windows

package taildrop

import (
	"os"
	"path/filepath"
)

const defaultSocket = "/var/run/tailscale/tailscaled.sock"

func downloads() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Downloads"), err
}
