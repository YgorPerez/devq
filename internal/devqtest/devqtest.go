// Package devqtest runs the built devq command in a world of its own: a bare
// Git remote, a fake adb and a fake gh first in PATH and a clock that stands still. Nothing
// in it reaches the network or a real device.
//
// A test package calls Main from its TestMain, then New in each test.
package devqtest

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/proc"
)

var (
	binDir  string // holds devq and the fakes
	gitConf string // a Git configuration of the tests' own
)

// Main builds devq and the fakes once, runs the tests and exits.
func Main(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.list").Value.String() != "" {
		os.Exit(m.Run()) // it only names the tests
	}
	code, err := buildAndRun(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "devqtest:", err)
		code = 1
	}
	os.Exit(code)
}

func buildAndRun(m *testing.M) (int, error) {
	dir, err := os.MkdirTemp("", "devqtest")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	binDir = filepath.Join(dir, "bin")
	gitConf = filepath.Join(dir, "gitconfig")
	// Git would start one or two more processes after each fetch and push, to see
	// whether these small repositories want a cleaning. And no test turns the power off, so
	// nothing has to reach the disk at once.
	if err := os.WriteFile(gitConf, []byte("[maintenance]\n\tauto = false\n[receive]\n\tautogc = false\n[core]\n\tfsync = none\n"), 0o600); err != nil {
		return 0, err
	}
	const module = "github.com/YgorPerez/devq/"
	programs := map[string]string{ // by the name they get here
		"probe":     module + "internal/devqtest/fakeprobe",
		"aapt":      module + "internal/devqtest/fakeaapt",
		"apksigner": module + "internal/devqtest/fakeapksigner",
		"devq":      module + "cmd/devq",
		"gh":        module + "internal/devqtest/fakegh",
		"node":      module + "internal/devqtest/fakenode",
		"adb":       module + "internal/devqtest/fakeadb",
		"tailscale": module + "internal/devqtest/faketailscale",
		"t3":        module + "internal/devqtest/faket3",
		"release":   module + "internal/devqtest/fakerelease",
		"interrupt": module + "internal/devqtest/interrupt",
		"schtasks":  module + "internal/devqtest/fakeschtasks",
		"systemctl": module + "internal/devqtest/fakesystemctl",
		"git/git":   module + "internal/devqtest/fakegit",
	}
	if err := os.MkdirAll(filepath.Join(binDir, "git"), 0o700); err != nil {
		return 0, err
	}
	// One go build for all is much faster than one for each.
	args := append([]string{"build", "-tags", "devqtest", "-o", binDir + string(filepath.Separator)}, slices.Collect(maps.Values(programs))...)
	if out, err := exec.Command("go", args...).CombinedOutput(); err != nil {
		return 0, fmt.Errorf("build devq and the fakes: %w\n%s", err, out)
	}
	for name, pkg := range programs {
		if err := os.Rename(filepath.Join(binDir, exe(path.Base(pkg))), filepath.Join(binDir, exe(name))); err != nil {
			return 0, err
		}
	}
	return m.Run(), nil
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func Probe() string { return filepath.Join(binDir, exe("probe")) }

// World is one queue remote and the machines that share it.
type World struct {
	T      *testing.T
	Remote string    // path of the bare repository
	Now    time.Time // what every devq started from here on takes as the time
	Env    []string  // extra variables for each devq started from here on
	dir    string

	watchers []*Watcher
}

// New makes a world with an empty remote. The clock stands at 2026-12-28 12:00 UTC.
func New(t *testing.T) *World {
	t.Helper()
	dir := t.TempDir()
	w := &World{T: t, dir: dir, Remote: filepath.Join(dir, "remote.git"), Now: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
	w.git("init", "--quiet", "--bare", w.Remote)
	w.Git("config", "receive.denyNonFastForwards", "true")
	return w
}

// Git runs git on the remote and returns what it printed.
func (w *World) Git(args ...string) string {
	w.T.Helper()
	return w.git(append([]string{"-C", w.Remote}, args...)...)
}

func (w *World) git(args ...string) string {
	w.T.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+gitConf, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.T.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// Head is the commit of the queue branch on the remote, or "" before the first write.
func (w *World) Head() string {
	w.T.Helper()
	return w.Git("for-each-ref", "--format=%(objectname)", "refs/heads/queue")
}

// TakeDown makes the remote unreachable and returns what brings it back.
func (w *World) TakeDown() (restore func()) {
	w.T.Helper()
	away := w.Remote + ".away"
	rename := func(from, to string) {
		w.T.Helper()
		// Windows refuses the rename while a git process still reads there.
		var err error
		for range 100 {
			if err = os.Rename(from, to); err == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		w.T.Fatal(err)
	}
	rename(w.Remote, away)
	return func() { w.T.Helper(); rename(away, w.Remote) }
}

// Shipped builds devq as CI ships it, without the seam of the tests, and returns
// its path. It uses the machine's user folders and, unless its git is kept from
// the network, the real queue.
func (w *World) Shipped() string {
	w.T.Helper()
	path := filepath.Join(w.dir, exe("devq-shipped"))
	if out, err := exec.Command("go", "build", "-o", path, "github.com/YgorPerez/devq/cmd/devq").CombinedOutput(); err != nil {
		w.T.Fatalf("build the shipped devq: %v\n%s", err, out)
	}
	return path
}

// Machine is one computer with its own devq folder.
type Machine struct {
	Name string
	Env  []string // extra variables for each devq started on it
	// Ahead is how far its clock is ahead of the world's.
	Ahead time.Duration
	w     *World
	home  string
}

// Machine returns the machine with that name, new or known.
func (w *World) Machine(name string) *Machine {
	return &Machine{Name: name, w: w, home: filepath.Join(w.dir, "home-"+name)}
}

// WatchGit puts a git in front of the real one that records its arguments for
// GitCalls.
func (m *Machine) WatchGit() {
	m.w.T.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		m.w.T.Fatal(err)
	}
	m.Env = append(m.Env,
		"PATH="+filepath.Join(binDir, "git")+string(os.PathListSeparator)+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_GIT_REAL="+git,
		"FAKE_GIT_LOG="+m.log("git"),
	)
}

// CanLoseNetwork lets the test take this one machine off the network. lose does
// so and returns what ends it.
func (m *Machine) CanLoseNetwork() (lose func() (restore func())) {
	m.w.T.Helper()
	m.WatchGit()
	mark := m.log("git") + ".down"
	m.Env = append(m.Env, "FAKE_GIT_DOWN="+mark)
	return func() func() {
		m.w.T.Helper()
		if err := os.WriteFile(mark, nil, 0o600); err != nil {
			m.w.T.Fatal(err)
		}
		return func() {
			if err := os.Remove(mark); err != nil {
				m.w.T.Fatal(err)
			}
		}
	}
}

// LoseNextPush makes the machine's next push arrive while its git reports a
// failure, as when the connection drops before the answer.
func (m *Machine) LoseNextPush() {
	m.w.T.Helper()
	m.WatchGit()
	m.Env = append(m.Env, "FAKE_GIT_LOST="+filepath.Join(m.w.T.TempDir(), "lost"))
}

// HoldNextFetch makes the machine's next fetch stop when the new commit is there
// and its files are not. held waits for that moment, release ends it.
func (m *Machine) HoldNextFetch() (held, release func()) {
	m.w.T.Helper()
	m.WatchGit()
	mark := filepath.Join(m.w.T.TempDir(), "held")
	m.Env = append(m.Env, "FAKE_GIT_HELD="+mark)
	held = func() {
		m.w.T.Helper()
		for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(mark); err == nil {
				return
			}
			if time.Since(start) > 30*time.Second {
				m.w.T.Fatal("no fetch was held")
			}
		}
	}
	return held, func() {
		m.w.T.Helper()
		if err := os.WriteFile(mark+".go", nil, 0o600); err != nil {
			m.w.T.Fatal(err)
		}
	}
}

// GitCalls returns one line per git call since WatchGit.
func (m *Machine) GitCalls() []string { return m.calls("git") }

// GHCalls returns one line per call the machine's fake gh received.
func (m *Machine) GHCalls() []string { return m.calls("gh") }

// ADBCalls returns one JSON line per call the machine's fake adb received.
func (m *Machine) ADBCalls() []string { return m.calls("adb") }

func (m *Machine) calls(program string) []string {
	m.w.T.Helper()
	data, err := os.ReadFile(m.log(program))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		m.w.T.Fatal(err)
	}
	// A watcher can be polled between the fake creating the log and writing
	// its first record. An empty file has no calls yet.
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (m *Machine) log(program string) string { return m.home + "-" + program + ".log" }

// Result is what a caller of devq sees.
type Result struct {
	Stdout, Stderr string
	Code           int
}

// Process is a devq that was started and may still run.
type Process struct {
	Cmd            *exec.Cmd
	w              *World
	stdout, stderr bytes.Buffer
}

// Start runs devq with this input and returns at once.
func (m *Machine) Start(stdin string, args ...string) *Process {
	m.w.T.Helper()
	p := m.Command(filepath.Join(binDir, exe("devq")), args...)
	p.Cmd.Stdin = strings.NewReader(stdin)
	p.Start()
	return p
}

// Command prepares any program of the machine, such as an adb, in the same
// world as devq. The real adb files of this computer are out of its sight.
func (m *Machine) Command(program string, args ...string) *Process {
	// Go looks a bare name up on the PATH of the tests, where a real adb may be.
	if fake := filepath.Join(binDir, exe(program)); filepath.Base(program) == program {
		if _, err := os.Stat(fake); err == nil {
			program = fake
		}
	}
	p := &Process{Cmd: exec.Command(program, args...), w: m.w}
	user := m.home + "-user"
	// adb reads an empty variable and a missing one differently.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "ANDROID_") || strings.HasPrefix(v, "ADB_") || strings.HasPrefix(v, "DEVQ_")
	})
	p.Cmd.Env = append(env,
		"PATH="+binDir+string(os.PathListSeparator)+pathWithoutADB(),
		"HOME="+user, "USERPROFILE="+user, "LOCALAPPDATA="+user, "APPDATA="+user,
		"XDG_CONFIG_HOME="+user, "XDG_CACHE_HOME="+user,
		"GIT_CONFIG_GLOBAL="+gitConf,
		"GIT_CONFIG_NOSYSTEM=1",
		"FAKE_ADB_LOG="+m.log("adb"),
		"FAKE_GH_LOG="+m.log("gh"),
		"FAKE_NODE_LOG="+m.log("node"),
		"FAKE_TAILSCALE_LOG="+m.log("tailscale"),
		"FAKE_TAILNET="+filepath.Join(m.w.dir, "tailnet"),
		"FAKE_TAILSCALE_SELF="+m.Name,
		"FAKE_SERVICE="+m.log("service"),
		`DEVQ_ENV_KEY=Software\devq-test-that-does-not-exist`,
		"DEVQ_HOME="+m.home,
		"DEVQ_MACHINE="+m.Name,
		"DEVQ_REMOTE="+m.w.Remote,
		"DEVQ_NOW="+m.w.Now.Add(m.Ahead).Format(time.RFC3339),
		"FAKE_T3_LOG="+m.log("t3"),
	)
	p.Cmd.Env = append(append(p.Cmd.Env, m.w.Env...), m.Env...)
	p.Cmd.Stdout, p.Cmd.Stderr = &p.stdout, &p.stderr
	proc.Hide(p.Cmd)
	return p
}

// Interrupt prepares a program that gets Ctrl-Break, or SIGINT outside Windows,
// once it has printed a line. The result has what it printed afterwards.
func (m *Machine) Interrupt(program string, args ...string) *Process {
	return m.Command(filepath.Join(binDir, exe("interrupt")), append([]string{program}, args...)...)
}

// Start starts a prepared program and returns at once.
func (p *Process) Start() {
	p.w.T.Helper()
	if err := p.Cmd.Start(); err != nil {
		p.w.T.Fatal(err)
	}
}

// pathWithoutADB is PATH without the folders that hold an adb, except one that
// also holds git, which the tests need.
func pathWithoutADB() string {
	has := func(dir, name string) bool {
		_, err := os.Stat(filepath.Join(dir, exe(name)))
		return err == nil
	}
	dirs := slices.DeleteFunc(filepath.SplitList(os.Getenv("PATH")), func(dir string) bool {
		return has(dir, "adb") && !has(dir, "git")
	})
	return strings.Join(dirs, string(os.PathListSeparator))
}

// PutADB writes a fake adb of that version at path, as an SDK would.
func (w *World) PutADB(path, version string) {
	w.T.Helper()
	data, err := os.ReadFile(filepath.Join(binDir, exe("adb")))
	if err != nil {
		w.T.Fatal(err)
	}
	w.PutProgram(path, append(data, "\nfake adb version "+version...))
}

// PutProgram puts a new executable file at path, in place of any other.
func (w *World) PutProgram(path string, content []byte) {
	w.T.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.T.Fatal(err)
	}
	// A process started while the file is open for writing would inherit it, and
	// Linux runs no program that is open for writing.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	draft := path + ".draft"
	if err := os.WriteFile(draft, content, 0o700); err != nil {
		w.T.Fatal(err)
	}
	if err := os.Rename(draft, path); err != nil {
		w.T.Fatal(err)
	}
}

// Wait returns the result once the process ends. It may be called from any goroutine.
func (p *Process) Wait() Result {
	err := p.Cmd.Wait()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		p.w.T.Errorf("devq: %v", err)
	}
	return Result{p.stdout.String(), p.stderr.String(), p.Cmd.ProcessState.ExitCode()}
}

// Run runs devq to its end.
func (m *Machine) Run(args ...string) Result { return m.RunInput("", args...) }

// RunInput runs devq to its end with this input.
func (m *Machine) RunInput(stdin string, args ...string) Result {
	m.w.T.Helper()
	return m.Start(stdin, args...).Wait()
}

// OK runs devq, fails the test unless it exits 0, and returns its output.
func (m *Machine) OK(args ...string) string { return m.OKInput("", args...) }

// OKInput is OK with input.
func (m *Machine) OKInput(stdin string, args ...string) string {
	m.w.T.Helper()
	r := m.RunInput(stdin, args...)
	if r.Code != 0 {
		m.w.T.Fatalf("devq %s: exit %d\n%s%s", strings.Join(args, " "), r.Code, r.Stdout, r.Stderr)
	}
	return r.Stdout
}

// Commit writes files, path then content, on the queue branch directly, as a
// newer devq or a person might, and returns the new head.
func (w *World) Commit(files ...string) string {
	w.T.Helper()
	clone := filepath.Join(w.T.TempDir(), "clone")
	w.git("clone", "--quiet", "--branch", "queue", w.Remote, clone)
	for i := 0; i < len(files); i += 2 {
		file := filepath.Join(clone, filepath.FromSlash(files[i]))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			w.T.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(files[i+1]), 0o600); err != nil {
			w.T.Fatal(err)
		}
	}
	w.git("-C", clone, "add", "--all")
	w.git("-C", clone, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "--quiet", "--message", "test")
	w.git("-C", clone, "push", "--quiet", "origin", "queue")
	return w.Head()
}

// Home is the machine's devq folder.
func (m *Machine) Home() string { return m.home }

// Prepare starts the queue branch with these files, by path, in one commit. It
// needs an empty remote.
func (w *World) Prepare(files map[string]string) {
	w.T.Helper()
	var in strings.Builder
	fmt.Fprint(&in, "commit refs/heads/queue\ncommitter test <test@localhost> 0 +0000\ndata 4\ntest\n")
	for path, content := range files {
		fmt.Fprintf(&in, "M 100644 inline %s\ndata %d\n%s\n", path, len(content), content)
	}
	cmd := exec.Command("git", "-C", w.Remote, "fast-import", "--quiet")
	cmd.Stdin = strings.NewReader(in.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		w.T.Fatalf("git fast-import: %v\n%s", err, out)
	}
}
