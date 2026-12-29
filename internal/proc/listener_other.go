//go:build !windows

package proc

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Listener returns the process that listens on this port of 127.0.0.1, or on all
// addresses, and the file of its program. The PID is 0 when there is none.
func Listener(port int) (pid int, program string, err error) {
	socket := ""
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(table)
		if err != nil && table == "/proc/net/tcp" {
			return 0, "", fmt.Errorf("cannot see who listens on the port %d: %w", port, err)
		}
		for line := range strings.Lines(string(data)) {
			// number, local address:port, remote address:port, state, ..., inode
			f := strings.Fields(line)
			if len(f) > 9 && f[3] == "0A" && strings.HasSuffix(f[1], fmt.Sprintf(":%04X", port)) {
				socket = "socket:[" + f[9] + "]"
			}
		}
	}
	if socket == "" {
		return 0, "", nil
	}
	files, err := filepath.Glob("/proc/[0-9]*/fd/*")
	if err != nil {
		return 0, "", err
	}
	for _, file := range files {
		if to, err := os.Readlink(file); err != nil || to != socket {
			continue // most are other users' and cannot be read
		}
		process := filepath.Dir(filepath.Dir(file))
		if pid, err = strconv.Atoi(filepath.Base(process)); err != nil {
			return 0, "", err
		}
		program, err = os.Readlink(filepath.Join(process, "exe"))
		return pid, program, err
	}
	return 0, "", fmt.Errorf("another user's process listens on the port %d", port)
}
