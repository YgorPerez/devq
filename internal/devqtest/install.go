package devqtest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Installable makes the machine one to install devq on: signed in to its
// tailnet, with programs on PATH but no devq there, and with the name that the
// tailnet gives it, not DEVQ_MACHINE. A watcher that install starts ends with
// the test and follows the world's clock.
func (m *Machine) Installable() {
	t := m.w.T
	t.Helper()
	m.JoinTailnet()
	tools := filepath.Join(m.User(), "tools")
	if err := os.MkdirAll(tools, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gh", "node", "tailscale", "t3", "schtasks", "systemctl"} {
		if err := os.Link(filepath.Join(binDir, exe(name)), filepath.Join(tools, exe(name))); err != nil {
			t.Fatal(err)
		}
	}
	m.w.SetClock(m.w.Now)
	m.Env = append(m.Env, "DEVQ_MACHINE=", "DEVQ_NOW=@"+filepath.Join(m.w.dir, "clock"),
		"PATH="+tools+string(os.PathListSeparator)+pathWithoutADB(), "DEVQ_ENV_KEY="+m.userVariables())
	t.Cleanup(func() {
		for _, pid := range m.WatcherPIDs() {
			if p, err := os.FindProcess(pid); err == nil {
				p.Kill()
				if runtime.GOOS == "windows" {
					p.Wait() // so that its files can be deleted
				}
			}
		}
	})
}

// User is the home folder of the machine's user.
func (m *Machine) User() string { return m.home + "-user" }

// T3 is the machine's t3 program.
func (m *Machine) T3() string { return filepath.Join(binDir, exe("t3")) }

// Download puts a build of devq in a folder of its own, as a person does who
// installs it. Builds with another version differ as files.
func (m *Machine) Download(version string) string {
	m.w.T.Helper()
	data, err := os.ReadFile(filepath.Join(binDir, exe("devq")))
	if err != nil {
		m.w.T.Fatal(err)
	}
	path := filepath.Join(m.w.T.TempDir(), exe("devq-download"))
	m.w.PutProgram(path, append(data, "\nversion "+version...))
	return path
}

// Installed is where install puts devq unless it is told another folder.
func (m *Machine) Installed() string { return filepath.Join(m.User(), ".local", "bin", exe("devq")) }

// RunProgram runs a devq that is not the harness's own.
func (m *Machine) RunProgram(stdin, program string, args ...string) Result {
	m.w.T.Helper()
	p := m.Command(program, args...)
	p.Cmd.Stdin = strings.NewReader(stdin)
	p.Start()
	return p.Wait()
}

// ServiceCalls returns one line per call to the fake Task Scheduler or systemd.
func (m *Machine) ServiceCalls() []string {
	m.w.T.Helper()
	data, err := os.ReadFile(m.log("service") + ".log")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		m.w.T.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// WatcherPIDs are those of every watcher the fake service started, oldest first.
func (m *Machine) WatcherPIDs() []int {
	data, _ := os.ReadFile(m.log("service") + ".pids")
	var pids []int
	for _, field := range strings.Fields(string(data)) {
		if pid, err := strconv.Atoi(field); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

// KillWatcher ends the last watcher the fake service started, as a crash does.
func (m *Machine) KillWatcher() {
	m.w.T.Helper()
	pids := m.WatcherPIDs()
	p, err := os.FindProcess(pids[len(pids)-1])
	if err == nil {
		err = p.Kill()
	}
	if err != nil {
		m.w.T.Fatal(err)
	}
}

// Asleep waits until the watcher sleeps after a pass at the world's time.
func (m *Machine) Asleep() {
	m.w.T.Helper()
	Until(m.w.T, "the watcher ends its pass", func() bool {
		data, _ := os.ReadFile(filepath.Join(m.w.dir, "clock.asleep"))
		until, err := time.Parse(time.RFC3339, string(data))
		return err == nil && until.After(m.w.Now)
	})
}
