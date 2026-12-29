//go:build !windows

// Command interrupt runs a program, sends it SIGINT once it has printed a line,
// and ends with its exit code.
package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
)

func main() {
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		fail(err)
	}
	lines := bufio.NewScanner(out)
	lines.Scan()
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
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
