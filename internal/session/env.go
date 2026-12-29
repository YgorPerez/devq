package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/YgorPerez/devq/internal/guard"
)

// Environ returns the variables that a program needs to work on the device, and
// the names of those it must not have.
func (s *State) Environ(device string) (set, unset []string, err error) {
	r, ok := s.Reach[device]
	if !ok {
		return nil, nil, fmt.Errorf("the session does not hold %s", device)
	}
	dir, err := dirOf(device)
	if err != nil {
		return nil, nil, err
	}
	set = append(r.environ(),
		guard.SessionVar+"="+device,
		"AGENT_DEVICE_STATE_DIR="+agentDir(dir),
		"AGENT_DEVICE_ANDROID_DEVICE_ALLOWLIST="+r.Serial,
		"PATH="+strings.Join([]string{binDir(dir), filepath.Dir(r.ADB), os.Getenv("PATH")}, string(os.PathListSeparator)),
	)
	if sdk := sdkOf(r.ADB); sdk != "" {
		set = append(set, "ANDROID_HOME="+sdk, "ANDROID_SDK_ROOT="+sdk)
	}
	for _, v := range os.Environ() {
		name, _, _ := strings.Cut(v, "=")
		if elsewhere(strings.ToUpper(name)) && !slices.ContainsFunc(set, func(v string) bool { return strings.HasPrefix(v, name+"=") }) {
			unset = append(unset, name)
		}
	}
	return set, unset, nil
}

func agentDir(dir string) string { return filepath.Join(dir, "agent-device") }
func binDir(dir string) string   { return filepath.Join(dir, "bin") }

// findAgent returns how to start the newest agent-device that T3 Code has here,
// or nothing.
func findAgent() []string {
	user, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	found, _ := filepath.Glob(filepath.Join(user, ".t3", "tools", "agent-device", "*", "node_modules", "agent-device", "bin", "agent-device.mjs"))
	node, err := exec.LookPath("node")
	if len(found) == 0 || err != nil {
		return nil
	}
	version := func(path string) []int {
		rel, _ := filepath.Rel(filepath.Join(user, ".t3", "tools", "agent-device"), path)
		name, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		var parts []int
		for part := range strings.SplitSeq(name, ".") {
			n, _ := strconv.Atoi(part)
			parts = append(parts, n)
		}
		return parts
	}
	return []string{node, slices.MaxFunc(found, func(a, b string) int { return slices.Compare(version(a), version(b)) })}
}

// putLauncher makes "agent-device" a command inside the session.
func putLauncher(dir string, agent []string) error {
	bin := binDir(dir)
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return err
	}
	sh := "#!/bin/sh\nexec " + quote(filepath.ToSlash(agent[0])) + " " + quote(filepath.ToSlash(agent[1])) + ` "$@"` + "\n"
	if err := guard.WriteFile(filepath.Join(bin, "agent-device"), []byte(sh), 0o700); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return nil
	}
	return guard.WriteFile(filepath.Join(bin, "agent-device.cmd"), []byte(fmt.Sprintf("@\"%s\" \"%s\" %%*\r\n", agent[0], agent[1])), 0o700)
}

// Program returns the program and the arguments for a command of the keeper. The
// session's variables must be set.
func (s *State) Program(args []string) (string, []string, error) {
	if args[0] == "agent-device" {
		if len(s.Agent) == 0 {
			return "", nil, errNoAgent
		}
		return s.Agent[0], append(slices.Clone(s.Agent[1:]), args[1:]...), nil
	}
	path, err := exec.LookPath(args[0])
	return path, args[1:], err
}

var errNoAgent = fmt.Errorf("there is no agent-device in ~/.t3/tools here, or no node to run it")
