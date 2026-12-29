//go:build !windows

package guard

import (
	"os"
	"syscall"
)

// become replaces this process with the program, so streams, signals and the
// exit code are its own. It returns only when that fails.
func become(program string) (int, error) {
	err := syscall.Exec(program, os.Args, os.Environ())
	return 0, &os.PathError{Op: "run", Path: program, Err: err}
}
