package session

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// shell runs the lock script that devq sends to a device, in mksh, the shell of
// Android, and with the real flock. Only the folder on the device is another.
type shell struct {
	t      *testing.T
	dir    string // stands for /data/local/tmp
	script string
	mksh   string
}

func scriptFor(t *testing.T, device string) *shell {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has neither mksh nor flock; the Linux job runs this")
	}
	mksh, err := exec.LookPath("mksh")
	if err != nil {
		t.Fatal("install mksh, the shell of Android: ", err)
	}
	w := devqtest.New(t)
	w.Device(device)
	win := w.Machine("WIN")
	opened(t, win, `device="`+device+`"`)
	sent := calls(win, ": devq-lock")
	if len(sent) != 1 {
		t.Fatalf("the script was sent %d times", len(sent))
	}
	args := object(t, sent[0])["args"].([]any)
	s := &shell{t: t, dir: t.TempDir(), mksh: mksh}
	s.script = strings.ReplaceAll(args[len(args)-1].(string), "/data/local/tmp/", s.dir+"/")
	if !strings.Contains(s.script, s.dir) {
		t.Fatalf("the script does not use the device's folder:\n%s", s.script)
	}
	// On Android sh is mksh too.
	if err := os.Mkdir(filepath.Join(s.dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mksh, filepath.Join(s.dir, "bin", "sh")); err != nil {
		t.Fatal(err)
	}
	return s
}

// holder is one connection that runs the script.
type holder struct {
	*shell
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan string
	ended chan struct{}
}

func (s *shell) start(owner string) *holder {
	s.t.Helper()
	h := &holder{shell: s, cmd: exec.Command(s.mksh, "-c", s.script), lines: make(chan string, 16), ended: make(chan struct{})}
	h.cmd.Env = append(os.Environ(), "PATH="+filepath.Join(s.dir, "bin")+":"+os.Getenv("PATH"))
	h.cmd.Stderr = os.Stderr
	in, err := h.cmd.StdinPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	h.in = in
	// A pipe of our own: a child that the script leaves behind must not make
	// Wait wait for it.
	out, give, err := os.Pipe()
	if err != nil {
		s.t.Fatal(err)
	}
	h.cmd.Stdout = give
	if err := h.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	give.Close()
	go func() {
		for r := bufio.NewScanner(out); r.Scan(); {
			h.lines <- r.Text()
		}
	}()
	go func() { h.cmd.Wait(); close(h.ended) }()
	s.t.Cleanup(func() { h.cmd.Process.Kill(); <-h.ended; out.Close() })
	h.say(owner)
	return h
}

func (h *holder) say(line string) {
	h.t.Helper()
	if _, err := io.WriteString(h.in, line+"\n"); err != nil {
		h.t.Fatal(err)
	}
}

func (h *holder) hears(want string) {
	h.t.Helper()
	select {
	case got := <-h.lines:
		if got != want {
			h.t.Fatalf("the script says %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		h.t.Fatalf("the script does not say %q", want)
	}
}

// orders sends a line that the script confirms.
func (h *holder) orders(line string) {
	h.t.Helper()
	h.say(line)
	h.hears("OK")
}

// holds is a session that has begun and can put the device back.
func (s *shell) holds(owner string) *holder {
	s.t.Helper()
	h := s.start(owner)
	h.hears("LOCKED")
	h.orders("leftover")
	h.orders("undo echo first >>" + s.dir + "/log")
	h.orders("undo echo 'it'\\''s last' >>" + s.dir + "/log")
	return h
}

func (h *holder) ends(within time.Duration) {
	h.t.Helper()
	select {
	case <-h.ended:
	case <-time.After(within):
		h.t.Fatalf("the script still runs after %v", within)
	}
}

func (s *shell) free(file string) bool {
	return exec.Command("flock", "-n", filepath.Join(s.dir, file), "true").Run() == nil
}

func (s *shell) read(file string) string {
	data, err := os.ReadFile(filepath.Join(s.dir, file))
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
	return string(data)
}

func (s *shell) exists(file string) bool {
	_, err := os.Stat(filepath.Join(s.dir, file))
	return err == nil
}

const undone = "it's last\nfirst\n" // the last change goes first

func TestScriptRefusesASecondHolder(t *testing.T) {
	t.Parallel()
	s := scriptFor(t, "tcl")
	first := s.holds("one")
	undo := s.read("devq.undo")

	second := s.start("two")
	second.hears("BUSY one")
	second.ends(5 * time.Second)
	if code := second.cmd.ProcessState.ExitCode(); code != 75 {
		t.Errorf("exit %d", code)
	}
	if s.read("devq.owner") != "one\n" || s.read("devq.undo") != undo || s.exists("devq.closed") || s.exists("log") {
		t.Error("the second holder left a trace")
	}
	first.say("ping")
	first.hears("PONG")
	if s.free("devq.lock") {
		t.Error("the first holder lost the lock")
	}
	first.say("bye")
	first.ends(5 * time.Second)
	if !s.free("devq.lock") || s.exists("log") || s.exists("devq.undo") || s.exists("devq.owner") || !s.exists("devq.closed") {
		t.Error("the goodbye did not leave the device as it should")
	}
}

func TestScriptLeavesNoTraceBeforeTheSessionBegins(t *testing.T) {
	t.Parallel()
	s := scriptFor(t, "tcl")
	left := "echo left >>" + s.dir + "/log\n"
	if err := os.WriteFile(filepath.Join(s.dir, "devq.undo"), []byte(left), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, goodbye := range []bool{true, false} {
		h := s.start("one")
		h.hears("LOCKED")
		if goodbye {
			h.say("bye")
		}
		h.in.Close()
		h.ends(5 * time.Second)
		if s.read("devq.undo") != left || s.exists("log") || s.exists("devq.closed") || s.exists("devq.owner") {
			t.Errorf("a refused session left a trace, goodbye %v", goodbye)
		}
	}
}

func TestScriptLetsGoWhenTheHeartbeatStops(t *testing.T) {
	t.Parallel()
	s := scriptFor(t, "tcl")
	h := s.holds("one")
	h.say("ping")
	h.hears("PONG")
	quiet := time.Now()
	h.ends(25 * time.Second) // its input stays open and silent
	// This side gives up after 12 seconds and must be the first to do so.
	if after := time.Since(quiet); after < 13*time.Second {
		t.Errorf("it let go after %v", after)
	}
	if !s.free("devq.lock") {
		t.Error("the lock stayed")
	}
	if got := s.read("log"); got != undone {
		t.Errorf("the undo did %q", got)
	}
}

func TestScriptUndoesOnceWhenTheConnectionCloses(t *testing.T) {
	t.Parallel()
	s := scriptFor(t, "tcl")
	h := s.holds("one")
	h.cmd.Process.Signal(syscall.SIGHUP) // as adbd does
	h.in.Close()
	h.ends(5 * time.Second)
	if got := s.read("log"); got != undone {
		t.Errorf("the undo did %q", got)
	}
	next := s.start("two")
	next.hears("LOCKED")
	next.orders("leftover")
	next.in.Close()
	next.ends(5 * time.Second)
	if got := s.read("log"); got != undone {
		t.Errorf("after the next session the undo did %q", got)
	}
}

func TestScriptThatIsKilledFreesTheLock(t *testing.T) {
	t.Parallel()
	s := scriptFor(t, "tcl")
	h := s.holds("one")
	h.cmd.Process.Kill()
	h.ends(5 * time.Second)
	if !s.free("devq.lock") {
		t.Error("the lock stayed")
	}
	if s.exists("log") {
		t.Error("a killed shell cannot have undone anything")
	}
	// The next session does it, once.
	next := s.start("two")
	next.hears("LOCKED")
	next.say("leftover")
	next.hears("LEFT")
	next.orders("leftover")
	next.say("bye")
	next.ends(5 * time.Second)
	if got := s.read("log"); got != undone {
		t.Errorf("the undo did %q", got)
	}
}

func TestScriptChildInTheBackgroundDoesNotKeepTheLock(t *testing.T) {
	t.Parallel()
	for _, device := range []string{"tcl", "redmi"} {
		t.Run(device, func(t *testing.T) {
			t.Parallel()
			s := scriptFor(t, device)
			h := s.holds("one")
			h.orders("undo sleep 30 & echo $! >" + s.dir + "/child")
			h.in.Close()
			h.ends(5 * time.Second)
			child := strings.TrimSpace(s.read("child"))
			defer exec.Command("kill", child).Run()
			if err := exec.Command("kill", "-0", child).Run(); err != nil {
				t.Fatalf("no child runs: %v", err)
			}
			if !s.free("devq.lock") || !s.free("redmi-runner.lock") {
				t.Error("the child keeps a lock")
			}
		})
	}
}

// The Redmi's older program takes a lock of its own.
func TestScriptRespectsTheOlderLock(t *testing.T) {
	t.Parallel()
	s := scriptFor(t, "redmi")
	old := exec.Command("flock", filepath.Join(s.dir, "redmi-runner.lock"), "cat")
	in, err := old.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	devqtest.Until(t, "locked", func() bool { return !s.free("redmi-runner.lock") })
	h := s.start("one")
	h.hears("BUSY an older program of ours")
	h.ends(5 * time.Second)
	in.Close()
	old.Wait()

	h = s.holds("one")
	if s.free("redmi-runner.lock") {
		t.Error("the older program could start during the session")
	}
	h.say("bye")
	h.ends(5 * time.Second)
	if !s.free("redmi-runner.lock") {
		t.Error("the older lock stayed")
	}
}

// Another machine that asks who has the device leaves a mark for 20 seconds.
func TestTheMarkOfAVisitGoesOutOfDate(t *testing.T) {
	t.Parallel()
	mksh, err := exec.LookPath("mksh")
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no mksh; the Linux job runs this")
	} else if err != nil {
		t.Fatal("install mksh, the shell of Android: ", err)
	}
	w := devqtest.New(t)
	w.Device("tcl")
	win := w.Machine("WIN")
	win.OK("in-use", "tcl")
	args := object(t, calls(win, ": devq-probe")[0])["args"].([]any)
	_, script, found := strings.Cut(args[len(args)-1].(string), "[ -e ")
	if !found {
		t.Fatal("the probe does not look for the mark")
	}
	script, _, _ = strings.Cut("[ -e "+script, "\n")
	dir := t.TempDir()
	script = strings.ReplaceAll(script, "/data/local/tmp/", dir+"/")
	says := func(when, want string) {
		t.Helper()
		out, err := exec.Command(mksh, "-c", script).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s it says %q, %v, want %q", when, out, err, want)
		}
	}
	mark := filepath.Join(dir, "devq.visit")
	says("without a mark", "")
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	says("with a new mark", "VISIT")
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(mark, old, old); err != nil {
		t.Fatal(err)
	}
	says("with an old mark", "")
}
