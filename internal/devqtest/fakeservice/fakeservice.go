// Package fakeservice is what the fake Task Scheduler and the fake systemd
// share. Both really start the watcher, as the system would, and keep its PID.
package fakeservice

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/YgorPerez/devq/internal/proc"
)

// Folder holds what the fake knows between two calls.
func Folder() string { return os.Getenv("FAKE_SERVICE") }

// Log notes the call, and fails it with the text in FAKE_SERVICE_FAILS.
func Log() {
	f, err := os.OpenFile(Folder()+".log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		Fail(err)
	}
	fmt.Fprintln(f, strings.Join(os.Args[1:], " "))
	f.Close()
	if why := os.Getenv("FAKE_SERVICE_FAILS"); why != "" {
		Fail(errors.New(why))
	}
}

// Start starts the program so that it outlives this one.
func Start(env []string, program string, args ...string) {
	cmd, err := proc.StartDetached(func() *exec.Cmd {
		cmd := exec.Command(program, args...)
		cmd.Env = env
		return cmd
	})
	if err != nil {
		Fail(err)
	}
	f, err := os.OpenFile(Folder()+".pids", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		Fail(err)
	}
	fmt.Fprintln(f, cmd.Process.Pid)
	f.Close()
}

// Fail ends the fake as a failed call.
func Fail(err error) {
	fmt.Fprintln(os.Stderr, "ERROR:", err)
	os.Exit(1)
}
