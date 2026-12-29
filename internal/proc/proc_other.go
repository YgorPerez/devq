//go:build !windows

// Package proc starts other programs without showing a window.
package proc

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// Hide keeps cmd from opening a console window, which only Windows does.
func Hide(*exec.Cmd) {}

// StartTied starts cmd. It ends when this process ends, however that is.
func StartTied(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	started := make(chan error)
	go func() {
		// Linux sends the signal when the thread that started cmd ends, so this
		// thread stays.
		runtime.LockOSThread()
		err := cmd.Start()
		started <- err
		if err == nil {
			select {}
		}
	}()
	return <-started
}

// OutputTied runs the program and returns what it prints. Its errors go to this
// process's stderr. Once it has ended, whoever still holds its output has this
// long to let go. Only Windows ties the program to this process.
func OutputTied(program string, args []string, delay time.Duration) (out []byte, untied, err error) {
	cmd := exec.Command(program, args...)
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = delay
	if out, err = cmd.Output(); errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return out, nil, err
}

// StartDetached starts what make returns so that it outlives this process and
// its terminal.
func StartDetached(make func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := make()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}

// Become replaces this process with the program. It returns only when that fails.
func Become(program string, args []string) (int, error) {
	err := syscall.Exec(program, append([]string{program}, args...), os.Environ())
	return 0, &os.PathError{Op: "run", Path: program, Err: err}
}
