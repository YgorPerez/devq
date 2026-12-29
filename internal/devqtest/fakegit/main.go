// Command fakegit runs the real git, named by FAKE_GIT_REAL, and appends the
// arguments of each call to the file named by FAKE_GIT_LOG.
//
// When FAKE_GIT_LOST names a file that does not exist, it loses the answer of
// the next successful push: it creates the file and reports a failure.
//
// While the file FAKE_GIT_DOWN exists, no call reaches the remote.
//
// When FAKE_GIT_HELD names a file that does not exist, it stops in the middle
// of the next fetch, with the new commit in place and nothing that it holds.
// It creates the file, and goes on once the file <name>.go exists.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

func main() {
	if err := appendLine(os.Getenv("FAKE_GIT_LOG"), strings.Join(os.Args[1:], " ")); err != nil {
		fail(err)
	}
	if path := os.Getenv("FAKE_GIT_BLOCK_PUSH"); path != "" && slices.Contains(os.Args, "push") && strings.HasSuffix(os.Args[len(os.Args)-1], ":refs/heads/queue") {
		if _, err := os.Stat(path); err == nil {
			fail(fmt.Errorf("[remote rejected] temporary refusal"))
		}
	}
	if down := os.Getenv("FAKE_GIT_DOWN"); down != "" && slices.ContainsFunc(os.Args, func(arg string) bool {
		return arg == "ls-remote" || arg == "fetch" || arg == "push"
	}) {
		if _, err := os.Stat(down); err == nil {
			fail(fmt.Errorf("could not resolve host"))
		}
	}
	if held := os.Getenv("FAKE_GIT_HELD"); held != "" && slices.Contains(os.Args, "fetch") {
		if _, err := os.Stat(held); err != nil {
			if err := hold(held); err != nil {
				fail(err)
			}
		}
	}
	cmd := exec.Command(os.Getenv("FAKE_GIT_REAL"), os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); cmd.ProcessState == nil {
		fail(err)
	} else if err != nil {
		os.Exit(cmd.ProcessState.ExitCode())
	}
	lost := os.Getenv("FAKE_GIT_LOST")
	if lost == "" || !slices.Contains(os.Args, "push") {
		return
	}
	if _, err := os.Stat(lost); err == nil {
		return
	}
	if err := appendLine(lost, "lost"); err != nil {
		fail(err)
	}
	fail(fmt.Errorf("the remote end hung up unexpectedly"))
}

// hold brings only the commit, as a real fetch does first, and waits.
func hold(held string) error {
	aside := held + ".git"
	git := func(stdin []byte, args ...string) ([]byte, error) {
		cmd := exec.Command(os.Getenv("FAKE_GIT_REAL"), args...)
		cmd.Stdin, cmd.Stderr = bytes.NewReader(stdin), os.Stderr
		return cmd.Output()
	}
	remote := os.Args[len(os.Args)-2] // the call ends in the remote and the branch
	if _, err := git(nil, "clone", "--quiet", "--bare", "--branch", "queue", remote, aside); err != nil {
		return err
	}
	commit, err := git(nil, "-C", aside, "cat-file", "commit", "HEAD")
	if err != nil {
		return err
	}
	if _, err := git(commit, "hash-object", "-t", "commit", "-w", "--stdin"); err != nil {
		return err
	}
	if err := appendLine(held, "held"); err != nil {
		return err
	}
	for start := time.Now(); time.Since(start) < time.Minute; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(held + ".go"); err == nil {
			return nil
		}
	}
	return fmt.Errorf("nobody let the fetch go on")
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "fakegit:", err)
	os.Exit(128)
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, line); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
