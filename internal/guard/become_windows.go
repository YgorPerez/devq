package guard

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"unsafe"

	"github.com/YgorPerez/devq/internal/proc"
)

const (
	detachedProcess = 0x00000008

	handleInherit = 1
)

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	getCommandLine = kernel32.NewProc("GetCommandLineW")
	getConsoleCP   = kernel32.NewProc("GetConsoleCP")
)

// become runs the program in this process's place, as close as Windows allows:
// with the same command line, streams, console and start-up information. Ctrl-C
// and Ctrl-Break go to the program, whose exit code is returned. When this
// process is killed, at whatever moment, the program dies too, but not a server
// it left behind.
func become(program string) (int, error) {
	name, err := syscall.UTF16PtrFromString(program)
	if err != nil {
		return 0, err
	}
	var start syscall.StartupInfo
	if err := syscall.GetStartupInfo(&start); err != nil {
		return 0, fmt.Errorf("read the start-up information: %w", err)
	}
	for _, h := range []syscall.Handle{syscall.Stdin, syscall.Stdout, syscall.Stderr} {
		// A stream may be missing or a console's own, which needs nothing.
		syscall.SetHandleInformation(h, handleInherit, handleInherit)
	}
	var flags uint32
	if cp, _, _ := getConsoleCP.Call(); cp == 0 {
		// Without a console here, Windows would open a window for the program.
		flags |= detachedProcess
	}
	line, _, _ := getCommandLine.Call()

	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupts)

	var child syscall.ProcessInformation
	var untied error
	err = patiently(func() (err error) { // the file may be changing its name right now
		child, untied, err = proc.CreateTied(name, *(**uint16)(unsafe.Pointer(&line)), flags, &start, nil)
		return err
	})
	if err != nil {
		return 0, &os.PathError{Op: "run", Path: program, Err: err}
	}
	defer syscall.CloseHandle(child.Process)
	syscall.CloseHandle(child.Thread)
	if untied != nil {
		warnUntied(untied)
	}
	if _, err := syscall.WaitForSingleObject(child.Process, syscall.INFINITE); err != nil {
		return 0, fmt.Errorf("wait for %s: %w", program, err)
	}
	var code uint32
	if err := syscall.GetExitCodeProcess(child.Process, &code); err != nil {
		return 0, fmt.Errorf("read the exit code of %s: %w", program, err)
	}
	return int(code), nil
}
