// Package install tests how devq comes to a machine, is updated there and leaves.
package install

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestMain(m *testing.M) { devqtest.Main(m) }

// pc is a machine that devq can be installed on.
type pc struct {
	*devqtest.Machine
	t   *testing.T
	w   *devqtest.World
	adb string // in its SDK, or ""
}

func newPC(t *testing.T, w *devqtest.World, name string) *pc {
	t.Helper()
	p := &pc{Machine: w.Machine(name), t: t, w: w}
	p.Installable()
	return p
}

func withADB(t *testing.T, w *devqtest.World, name string) *pc {
	t.Helper()
	p := newPC(t, w, name)
	user, err := filepath.EvalSymlinks(p.User())
	if err != nil {
		t.Fatal(err)
	}
	p.adb = filepath.Join(user, "Android", "Sdk", "platform-tools", "adb")
	if runtime.GOOS == "windows" {
		p.adb += ".exe"
	}
	w.PutADB(p.adb, "1")
	return p
}

// threads are the settings that a person has to give.
func (p *pc) threads(devices ...string) string {
	p.t.Helper()
	keepers := map[string]string{}
	for _, d := range devices {
		keepers[d] = p.Thread(d)
	}
	data, err := json.Marshal(map[string]any{"t3": p.T3(), "t3_base": p.User(), "keepers": keepers, "owner_thread": "mcp:launch:secret-owner"})
	if err != nil {
		p.t.Fatal(err)
	}
	return string(data)
}

func (p *pc) primary() string {
	p.t.Helper()
	return p.ok(p.threads("tcl"), p.Download("1"), "install", "--role", "primary", "--settings", "-")
}

func (p *pc) ok(stdin, program string, args ...string) string {
	p.t.Helper()
	r := p.RunProgram(stdin, program, args...)
	if r.Code != 0 {
		p.t.Fatalf("devq %s: exit %d\n%s%s", strings.Join(args, " "), r.Code, r.Stdout, r.Stderr)
	}
	return r.Stdout
}

func (p *pc) devq(args ...string) string { p.t.Helper(); return p.ok("", p.Installed(), args...) }

// examine runs the doctor from a shell that has devq on its PATH.
func (p *pc) examine(args ...string) devqtest.Result {
	p.t.Helper()
	m := *p.Machine
	for _, v := range slices.Backward(p.Env) {
		if path, is := strings.CutPrefix(v, "PATH="); is {
			m.Env = append(slices.Clone(p.Env), "PATH="+filepath.Dir(p.Installed())+string(os.PathListSeparator)+path)
			break
		}
	}
	return m.RunProgram("", p.Installed(), append([]string{"doctor"}, args...)...)
}

func (p *pc) healthy() {
	p.t.Helper()
	if r := p.examine(); r.Code != 0 || strings.Contains(r.Stdout, "PROBLEM") {
		p.t.Errorf("exit %d\n%s%s", r.Code, r.Stdout, r.Stderr)
	}
}

// says checks the exit code and that the output, both streams, holds each text.
func says(t *testing.T, r devqtest.Result, code int, texts ...string) {
	t.Helper()
	if r.Code != code {
		t.Errorf("exit %d, want %d\n%s%s", r.Code, code, r.Stdout, r.Stderr)
	}
	for _, text := range texts {
		if !strings.Contains(r.Stdout+r.Stderr, text) {
			t.Errorf("no %q in\n%s%s", text, r.Stdout, r.Stderr)
		}
	}
}

func bytesOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// tree is every file below the folder, with its content.
func tree(t *testing.T, folder string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			data = []byte("cannot be read") // a lock that the watcher holds
		}
		files[path] = string(data)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return files
}

func sameTree(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	for path := range after {
		if _, was := before[path]; !was {
			t.Errorf("%s made %s", what, path)
		}
	}
	for path, content := range before {
		if now, is := after[path]; !is {
			t.Errorf("%s deleted %s", what, path)
		} else if now != content {
			t.Errorf("%s changed %s", what, path)
		}
	}
}

// queue submits a request for the TCL and returns its id.
func queue(t *testing.T, m *devqtest.Machine, more ...string) string {
	t.Helper()
	return strings.TrimSpace(m.OKInput(`{`+strings.Join(append(more, ""), ", ")+`"device": "tcl", "requester": "test", "purpose": "test", "build": {"installed": true},
		"setup": "s", "steps": ["open it"], "measure": ["time"], "minutes": 10, "apps": ["com.example.app"]}`, "submit", "-"))
}

func TestInstallSetsUpAPrimaryAndUninstallPutsItBack(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	before := tree(t, win.User())
	if out := win.primary(); strings.Contains(out, "secret") {
		t.Errorf("install shows a thread:\n%s", out)
	}

	// The guard stands in front of adb and gives a command that works without PATH.
	r := win.RunProgram("", win.adb, "-s", "10.123.45.56:5555", "shell", "ls")
	says(t, r, 1, "refused", "tcl keeper")
	_, command, _ := strings.Cut(r.Stderr, "Queue your test instead: ")
	command, _, _ = strings.Cut(command, " submit")
	command = strings.Trim(command, `"'`)
	if !filepath.IsAbs(command) || strings.Contains(command, `\`) {
		t.Errorf("the guard names %q", command)
	}
	says(t, win.RunProgram("", command, "help"), 0, "devq submit")
	// Where PATH has it, the name is enough.
	onPath := *win.Machine
	onPath.Env = append(slices.Clone(win.Env), "PATH="+filepath.Dir(win.Installed()))
	says(t, onPath.RunProgram("", win.adb, "-s", "10.123.45.56:5555", "shell", "ls"), 1, "instead: devq submit")

	// The watcher runs, under the name the tailnet knows, and wakes the keeper.
	win.Asleep()
	queue(t, w.Machine("demo-note"))
	w.SetClock(w.Now.Add(time.Minute))
	devqtest.Until(t, "the keeper is woken", func() bool { return win.Wakes("tcl") == 1 })
	if text := win.Messages()[0].Message; !strings.Contains(text, filepath.ToSlash(win.Installed())+" help keeper") {
		t.Errorf("the keeper is told %q", text)
	}
	win.Asleep()
	if w.Signs()["win"] == "" {
		t.Errorf("signs of %v", w.Signs())
	}

	says(t, win.RunProgram("", win.Installed(), "uninstall"), 0, "original adb is back", "watcher: removed")
	after := tree(t, win.User())
	for path := range after { // the running copy of devq moved there on Windows
		if strings.Contains(path, "agent-device") {
			delete(after, path)
		}
	}
	sameTree(t, "install and uninstall", before, after)
	if left := tree(t, win.Home()); len(left) > 0 {
		t.Errorf("left in devq's folder: %v", left)
	}
	if calls := win.ServiceCalls(); !strings.Contains(strings.Join(calls, "\n"), map[bool]string{true: "/delete", false: "disable --now"}[runtime.GOOS == "windows"]) {
		t.Errorf("the service was not removed: %q", calls)
	}
	says(t, win.RunProgram("", win.Download("1"), "uninstall"), 0)
}

func TestAStandbyKnowsItsPrimary(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	lt := withADB(t, w, "BUILD-PC")
	program := lt.Download("1")
	says(t, lt.RunProgram(lt.threads("tcl"), program, "install", "--role", "standby", "--settings", "-"), 2, "--standby-for")
	says(t, lt.RunProgram(lt.threads("tcl"), program, "install", "--role", "standby", "--settings", "-", "--standby-for", "build-pc"), 2, "this machine")
	lt.ok(lt.threads("tcl"), program, "install", "--role", "standby", "--settings", "-", "--standby-for", "WIN")
	lt.Asleep()
	if len(w.Signs()) > 0 {
		t.Errorf("a standby that does not serve gave a sign: %v", w.Signs())
	}
	says(t, lt.RunProgram("", lt.Installed(), "doctor"), 1, "WIN", "never given a sign of life")
	w.Machine("WIN").SetUpWatch("", "tcl")
	primary := w.Machine("WIN").Watch()
	says(t, lt.examine(), 0, "installed as standby", "standby waiting for WIN")
	primary.Kill()
	for range 4 {
		w.SetClock(w.Now.Add(4 * time.Minute))
		lt.Asleep()
	}
	says(t, lt.examine(), 0, "standby serving for WIN", "last sign of life: 2026-12-28T12:16:00Z")
}

func TestARequesterGetsNoWatcherAndNeedsNoAdb(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	note := newPC(t, w, "demo-note")
	says(t, note.RunProgram("", note.Download("1"), "install", "--role", "requester"), 0, "no adb here", "requester")
	if calls := note.ServiceCalls(); len(calls) > 0 && len(note.WatcherPIDs()) > 0 {
		t.Errorf("service calls %q", calls)
	}
	id := strings.TrimSpace(note.ok(`{"device": "tcl", "requester": "test", "purpose": "test", "build": {"installed": true},
		"setup": "s", "steps": ["open it"], "measure": ["time"], "minutes": 10}`, note.Installed(), "submit", "-"))
	var r struct{ From string }
	if err := json.Unmarshal([]byte(note.devq("show", id)), &r); err != nil {
		t.Fatal(err)
	}
	if out := note.devq("list", "--json"); !strings.Contains(out, id) {
		t.Error(out)
	}
	says(t, note.examine(), 0, "role: requester", "guard coverage: 0/0", "policy: requester only", "watcher and keeper model: not applicable")

	// What the guard knows of a device can be corrected here too.
	note.ok(`{"devices": {"tcl": {"serial": "X99TCLSERIAL"}}}`, note.Installed(), "install", "--settings", "-")
	if got := bytesOf(t, filepath.Join(note.Home(), "devices.json")); !strings.Contains(got, "X99TCLSERIAL") {
		t.Error(got)
	}
	note.healthy()
}

func TestAnInstallThatLacksSomethingChangesNothing(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := withADB(t, w, "WIN")
	program := win.Download("1")
	before := tree(t, win.User())
	for _, c := range []struct {
		stdin string
		args  string
		says  string
	}{
		{"", "", "--role"},
		{"", "--role keeper", "keeper"},
		{"", "--role primary", "--settings"},
		{`{"keepers": {"toaster": "x"}, "owner_thread": "y"}`, "--role primary --settings -", "toaster"},
		{`{"keeper": {}}`, "--role primary --settings -", "keeper"},
		{win.threads("tcl"), "--role primary --settings - --standby-for WIN", "standby"},
		{win.threads("tcl"), "--role primary --settings - --machine OTHER", "tailnet"},
		{win.threads("tcl"), "--role requester --settings -", "no keepers"},
		{`{"devices": {"tcl": {"ip":"203.0.113.5"}}}`, "--role requester --settings -", "invalid private address"},
		{`{"devices": {"tcl": {"ip":"10.0.0.3"}, "redmi":{"ip":"10.0.0.3"}}}`, "--role requester --settings -", "address already belongs"},
		{`{"devices": {"toaster": {"serial": "X99TCLSERIAL"}}}`, "--role requester --settings -", "toaster"},
		{`{"devices": {"tcl": {"serial": "X9"}}}`, "--role requester --settings -", "not the serial of tcl"},
	} {
		r := win.RunProgram(c.stdin, program, append([]string{"install"}, strings.Fields(c.args)...)...)
		says(t, r, 2, c.says)
		if strings.Contains(r.Stderr, "secret") {
			t.Errorf("a thread is shown: %s", r.Stderr)
		}
	}
	sameTree(t, "a refused install", before, tree(t, win.User()))
	if calls := win.ServiceCalls(); len(calls) > 0 {
		t.Errorf("service calls %q", calls)
	}
}

func TestAnUpdateDisturbsNoSessionAndNoRunningAdb(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl := w.Device("tcl")
	win := withADB(t, w, "WIN")
	id := queue(t, w.Machine("demo-note"))
	win.primary()
	win.Asleep()
	win.devq("next", "--device", "tcl")
	win.devq("session", "open", id)
	win.devq("session", "begin", id)
	// An adb of another agent runs through the old guard.
	busy := win.Command(win.adb, "-s", "emulator-5554", "shell")
	busy.Cmd.Env = append(busy.Cmd.Env, "FAKE_DEVICES=")
	typed, err := busy.Cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	busy.Start()
	devqtest.Until(t, "adb runs", func() bool { return strings.Contains(strings.Join(win.ADBCalls(), "\n"), "emulator-5554") })

	newer := win.Download("2")
	says(t, win.RunProgram("", newer, "install"), 0, "put in place", "watcher: started")
	for _, path := range []string{win.Installed(), win.adb} {
		if bytesOf(t, path) != bytesOf(t, newer) {
			t.Errorf("%s is not the new devq", path)
		}
	}
	if n := len(win.WatcherPIDs()); n != 2 {
		t.Errorf("%d watchers were started", n)
	}

	win.devq("session", "exec", "tcl", "--", "adb", "shell", "settings put global seen yes")
	if tcl.Get("settings/global/seen") != "yes" {
		t.Error("the session does not work any more")
	}
	win.devq("session", "end", id) // exits 8 when the run is spoiled
	win.devq("session", "close", "tcl")
	win.ok(`{"ms": 1}`, win.Installed(), "finish", id, "done", "--result", "-")
	if _, err := typed.Write([]byte("still here")); err != nil {
		t.Error(err)
	}
	typed.Close()
	if r := busy.Wait(); r.Code != 0 || r.Stdout != "still here" {
		t.Errorf("the running adb ended with %d: %s%s", r.Code, r.Stdout, r.Stderr)
	}
	// What was replaced goes once nothing runs it.
	win.devq("install")
	for _, folder := range []string{filepath.Dir(win.Installed()), filepath.Dir(win.adb)} {
		if old, _ := filepath.Glob(filepath.Join(folder, "*-old-*")); len(old) > 0 {
			t.Errorf("left: %v", old)
		}
	}
}

func TestInstallAgain(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()

	// Nothing to do: the watcher goes on.
	says(t, win.RunProgram("", win.Installed(), "install"), 0, "up to date", "already guarded")
	if n := len(win.WatcherPIDs()); n != 1 {
		t.Errorf("%d watchers were started", n)
	}
	// Other settings: only they change, and a new watcher reads them.
	says(t, win.RunProgram(`{"keepers": {"redmi": "secret-new"}}`, win.Installed(), "install", "--settings", "-"), 0, "watcher: started")
	settings := bytesOf(t, filepath.Join(win.Home(), "watch.json"))
	for text, want := range map[string]bool{"secret-new": true, "mcp:launch:secret-owner": true, "tcl": false} {
		if strings.Contains(settings, text) != want {
			t.Errorf("%q in the settings: %v", text, !want)
		}
	}
	// A watcher that crashed comes back.
	win.KillWatcher()
	says(t, win.RunProgram("", win.Installed(), "doctor"), 1, "the watcher does not run")
	win.devq("install")
	if n := len(win.WatcherPIDs()); n != 3 {
		t.Errorf("%d watchers were started", n)
	}
	// Another role.
	win.devq("install", "--role", "requester")
	if exists(filepath.Join(win.Home(), "watch.json")) {
		t.Error("a requester keeps the threads of the keepers")
	}
	says(t, win.RunProgram("", win.Installed(), "watch"), 1, "no settings")
}

func TestAFailedInstallSaysSoAndCanBeRepeated(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	broken := *win.Machine
	broken.Env = append(slices.Clone(win.Env), "FAKE_SERVICE_FAILS=Access is denied")
	program := win.Download("1")
	says(t, broken.RunProgram(win.threads("tcl"), program, "install", "--role", "primary", "--settings", "-"), 1, "Access is denied")
	// The rest is in place, and what was given is not asked for again.
	says(t, win.RunProgram("", win.adb, "-s", "10.123.45.56:5555", "shell"), 1, "refused")
	says(t, win.RunProgram("", win.Installed(), "doctor"), 1, "starts the watcher when you sign in", "does not run")
	win.devq("install")
	win.Asleep()

	// The same for an update that moves devq.
	folder := filepath.Join(win.User(), "elsewhere")
	says(t, broken.RunProgram("", win.Download("2"), "install", "--bin", folder), 1, "Access is denied")
	moved := filepath.Join(folder, filepath.Base(win.Installed()))
	says(t, win.RunProgram("", moved, "install"), 0, "watcher: started")
	if exists(win.Installed()) {
		t.Error("the old devq is still there")
	}
}

func TestDevqMovesToAnotherFolder(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	note := newPC(t, w, "demo-note")
	note.ok("", note.Download("1"), "install", "--role", "requester")
	folder := filepath.Join(note.User(), "bin of mine")
	note.ok("", note.Download("2"), "install", "--bin", folder)
	if exists(note.Installed()) {
		t.Error("the old one is still there")
	}
	moved := filepath.Join(folder, filepath.Base(note.Installed()))
	note.ok("", moved, "install") // stays there
	w.PutProgram(filepath.Join(note.User(), "other", filepath.Base(moved)), []byte("not devq"))
	says(t, note.RunProgram("", moved, "install", "--bin", filepath.Join(note.User(), "other")), 1, "another program")
}

func TestUninstallWaitsForNoSessionAndKeepsResults(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	id := queue(t, w.Machine("demo-note"))
	win.primary()
	win.devq("next", "--device", "tcl")
	win.devq("session", "open", id)
	says(t, win.RunProgram("", win.Installed(), "uninstall"), 1, "session of tcl is open", "session close tcl")
	says(t, win.RunProgram("", win.adb, "-s", "10.123.45.56:5555", "shell"), 1, "refused")
	win.devq("session", "close", "tcl")

	recording := filepath.Join(win.Home(), "results", "7", "file-1.mp4")
	w.PutProgram(recording, []byte("a recording"))
	r := win.RunProgram("", win.Installed(), "uninstall")
	says(t, r, 0, "kept: "+filepath.Join(win.Home(), "results"))
	if bytesOf(t, recording) != "a recording" {
		t.Error("the recording changed")
	}
	if exists(filepath.Join(win.Home(), "watch.json")) {
		t.Error("the threads are still there")
	}
}

func TestAnUpdateDoesNotEndARelease(t *testing.T) {
	t.Parallel()
	const holder = "ticket 4806"
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()
	app := win.SetUpRelease(holder)
	release := app.Mark("hold")
	win.devq("install") // the watcher reads the new settings
	win.Asleep()

	id := queue(t, w.Machine("demo-note"), `"release_commit": "`+app.Master+`", "release_lock": "`+holder+`", "release_notes": ["Menos espera."]`)
	win.devq("next", "--device", "tcl")
	win.ok(`{"ms": 1}`, win.Installed(), "finish", id, "done", "--release", "--result", "-")
	w.SetClock(w.Now.Add(time.Minute))
	app.Held()

	watchers := len(win.WatcherPIDs())
	says(t, win.RunProgram("", win.Download("2"), "install"), 0, "watcher: started")
	if n := len(win.WatcherPIDs()); n != watchers+1 {
		t.Errorf("%d watchers were started", n-watchers)
	}
	says(t, win.RunProgram("", win.Installed(), "uninstall"), 1, "a release is under way")
	release()
	devqtest.Until(t, "the release is done and the Owner knows", func() bool {
		return strings.Contains(win.devq("show", id), `"told": true`)
	})
	if out := win.devq("show", id); !strings.Contains(out, `"published"`) || len(app.Published()) != 1 {
		t.Errorf("%d releases:\n%s", len(app.Published()), out)
	}
}

func TestInstallKeepsAndTakesTheSettingsOfAReleaseMachine(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	lt := withADB(t, w, "BUILD-PC")
	settings := strings.TrimSuffix(lt.threads("tcl"), "}") + `, "release": {"checkout": ` + strconv.Quote(lt.User()) + `, "command": ["git", "x"]}}`
	lt.ok(settings, lt.Download("1"), "install", "--role", "standby", "--standby-for", "WIN", "--settings", "-")
	lt.ok(`{"keepers": {"redmi": "secret-new"}}`, lt.Installed(), "install", "--settings", "-")
	if got := bytesOf(t, filepath.Join(lt.Home(), "watch.json")); !strings.Contains(got, `"checkout"`) {
		t.Errorf("the release settings are gone:\n%s", got)
	}
	says(t, lt.RunProgram(`{"release": {"checkout": "nowhere", "command": ["git"]}}`, lt.Installed(), "install", "--settings", "-"), 2, "checkout")
}
