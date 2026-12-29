// Command interrupt runs a program in a console of its own, sends it Ctrl-Break
// once it has printed a line, and ends with its exit code. A test cannot do this
// itself: the signal reaches only programs of the sender's console.
package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func main() {
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		fail(err)
	}
	if err := cmd.Start(); err != nil {
		fail(err)
	}
	lines := bufio.NewScanner(out)
	lines.Scan()
	const ctrlBreak = 1
	if ok, _, err := syscall.NewLazyDLL("kernel32.dll").NewProc("GenerateConsoleCtrlEvent").Call(ctrlBreak, uintptr(cmd.Process.Pid)); ok == 0 {
		cmd.Process.Kill()
		fail(err)
	}
	for lines.Scan() {
		fmt.Println(lines.Text())
	}
	cmd.Wait()
	os.Exit(cmd.ProcessState.ExitCode())
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "interrupt:", err)
	os.Exit(1)
}
