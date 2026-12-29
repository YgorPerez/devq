package devqtest

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Watcher is a running devq watch. It sleeps between two passes until the test
// moves the clock.
type Watcher struct {
	*Process
	m     *Machine
	ended chan struct{}
}

// SetUpWatch writes the machine's settings for devq watch: a T3 thread
// "mcp:launch:secret-<machine>-<device>" for each keeper and "mcp:launch:secret-owner" for the Owner.
// standbyFor names the machine this one stands in for, or is empty.
func (m *Machine) SetUpWatch(standbyFor string, devices ...string) {
	m.w.T.Helper()
	keepers := map[string]string{}
	for _, d := range devices {
		keepers[d] = m.Thread(d)
	}
	settings := map[string]any{
		"t3": filepath.Join(binDir, exe("t3")), "t3_base": m.home + "-t3", "keepers": keepers, "owner_thread": "mcp:launch:secret-owner",
	}
	if standbyFor != "" {
		settings["standby_for"] = standbyFor
	}
	data, err := json.Marshal(settings)
	if err == nil {
		err = os.MkdirAll(m.home, 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(m.home, "watch.json"), data, 0o600)
	}
	if err != nil {
		m.w.T.Fatal(err)
	}
}

// Thread is the T3 thread of the machine's keeper of that device.
func (m *Machine) Thread(device string) string { return "mcp:launch:secret-" + m.Name + "-" + device }

// Watch starts devq watch and returns after its first pass.
func (m *Machine) Watch() *Watcher {
	t := m.w.T
	t.Helper()
	if err := os.Remove(m.clock() + ".asleep"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	m.setClock()
	m.Env = append(m.Env, "DEVQ_NOW=@"+m.clock())
	v := &Watcher{m.Start("", "watch"), m, make(chan struct{})}
	go func() { v.Cmd.Wait(); close(v.ended) }()
	m.w.watchers = append(m.w.watchers, v)
	t.Cleanup(func() {
		v.Kill()
		if t.Failed() {
			t.Logf("the watcher of %s:\n%s", m.Name, v.Said())
		}
	})
	v.asleep("")
	return v
}

// Kill ends the watcher at once, as a crash does.
func (v *Watcher) Kill() {
	for i, other := range v.w.watchers {
		if other == v {
			v.w.watchers = append(v.w.watchers[:i:i], v.w.watchers[i+1:]...)
			v.Cmd.Process.Kill()
			<-v.ended
			return
		}
	}
}

// Said is what the watcher wrote so far.
func (v *Watcher) Said() string {
	v.w.T.Helper()
	data, err := os.ReadFile(filepath.Join(v.m.home, "watch.log"))
	if err != nil {
		v.w.T.Fatal(err)
	}
	return string(data)
}

func (m *Machine) clock() string { return m.home + "-clock" }

func (m *Machine) setClock() {
	m.w.T.Helper()
	if err := os.WriteFile(m.clock(), []byte(m.w.Now.Add(m.Ahead).Format(time.RFC3339)), 0o600); err != nil {
		m.w.T.Fatal(err)
	}
}

func (m *Machine) sleeping() string {
	data, _ := os.ReadFile(m.clock() + ".asleep")
	return string(data)
}

// asleep waits until the watcher sleeps again after it slept until before.
func (v *Watcher) asleep(before string) {
	v.w.T.Helper()
	Until(v.w.T, "the watcher of "+v.m.Name+" ends its pass", func() bool {
		select {
		case <-v.ended:
			v.w.T.Fatalf("the watcher of %s ended: %v\n%s%s", v.m.Name, v.Cmd.ProcessState, v.stdout.String(), v.stderr.String())
		default:
		}
		now := v.m.sleeping()
		return now != "" && now != before
	})
}

// Pass moves the clock that far, which must be over the watchers' pause, and
// lets each watcher make one pass, in the order they were started.
func (w *World) Pass(d time.Duration) {
	w.T.Helper()
	w.SetClock(w.Now.Add(d))
	for _, v := range w.watchers {
		v.Step()
	}
}

// Step lets one watcher catch up with the world's clock.
func (v *Watcher) Step() {
	v.w.T.Helper()
	before := v.m.sleeping()
	v.m.setClock()
	v.asleep(before)
}

// Let moves one watcher's clock and does not wait for its pass.
func (v *Watcher) Let(d time.Duration) {
	v.w.T.Helper()
	v.w.SetClock(v.w.Now.Add(d))
	v.m.setClock()
}

// Passes makes passes of 2 minutes until that much time went by, or of 4 when it
// is more than 15 minutes. A gap of 5 would look like sleep.
func (w *World) Passes(d time.Duration) {
	w.T.Helper()
	step := 2 * time.Minute
	if d > 15*time.Minute {
		step *= 2
	}
	for ; d > 0; d -= step {
		w.Pass(min(d, step))
	}
}

// Message is one that the machine's fake T3 took.
type Message struct{ Base, Thread, Message string }

// Messages returns what the machine's T3 got, in order.
func (m *Machine) Messages() []Message {
	m.w.T.Helper()
	var list []Message
	for _, line := range m.calls("t3") {
		var one Message
		if err := json.Unmarshal([]byte(line), &one); err != nil {
			m.w.T.Fatal(err)
		}
		list = append(list, one)
	}
	return list
}

// Wakes counts the messages to the machine's keeper of that device.
func (m *Machine) Wakes(device string) int { return len(m.to(m.Thread(device))) }

// Alerts returns the messages the machine sent to the Owner.
func (m *Machine) Alerts() []string { return m.to("mcp:launch:secret-owner") }

func (m *Machine) to(thread string) []string {
	m.w.T.Helper()
	var texts []string
	for _, one := range m.Messages() {
		if one.Thread == thread {
			texts = append(texts, one.Message)
		}
	}
	return texts
}

// StopT3 makes the machine's T3 refuse every message, and returns what ends that.
func (m *Machine) StopT3(why string) (restore func()) { return m.mark("fails", why) }

// RefuseThread is StopT3 for one thread only.
func (m *Machine) RefuseThread(thread, why string) (restore func()) {
	return m.mark("fails-"+thread, why)
}

// HoldT3 makes the machine's T3 take the next messages and not return.
func (m *Machine) HoldT3() (release func()) { return m.mark("hold", "") }

// AgeT3 makes the machine's T3 one that knows no fresh sessions.
func (m *Machine) AgeT3() (restore func()) { return m.mark("old", "") }

// LoseThread deletes a thread of the machine's T3.
func (m *Machine) LoseThread(thread string) (restore func()) { return m.mark("gone-"+thread, "") }

// ThreadRuns makes T3 say this about the model of the thread.
func (m *Machine) ThreadRuns(thread, says string) (restore func()) {
	return m.mark("runs-"+thread, says)
}

func (m *Machine) mark(name, content string) func() {
	m.w.T.Helper()
	name = strings.ReplaceAll(name, ":", ".") // no file on Windows has a colon in its name
	path := m.log("t3") + "." + name
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		m.w.T.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.w.T.Error(err)
		}
	}
}

// Signs returns the commit of each watcher's sign of life on the remote.
func (w *World) Signs() map[string]string {
	w.T.Helper()
	signs := map[string]string{}
	for _, line := range strings.Fields(w.Git("for-each-ref", "--format=%(refname:lstrip=3)=%(objectname)", "refs/devq/watch")) {
		machine, commit, _ := strings.Cut(line, "=")
		signs[machine] = commit
	}
	return signs
}
