package watch

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// one is a world with a free TCL and WIN as the only machine that serves.
func one(t *testing.T) (*devqtest.World, *devqtest.Machine, *devqtest.Device) {
	t.Helper()
	w := devqtest.New(t)
	tcl := w.Device("tcl")
	win := w.Machine("WIN")
	win.SetUpWatch("", "tcl", "redmi")
	return w, win, tcl
}

func show(t *testing.T, m *devqtest.Machine, id string) map[string]any {
	t.Helper()
	return object(t, m.OK("show", id))
}

func noSecret(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(text, "secret") {
			t.Errorf("it shows a thread:\n%s", text)
		}
	}
}

// The keeper dies after next, before it opened a session.
func TestAnInterruptedBatchGoesOnFirst(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	watcher := win.Watch()
	passed := queue(t, win, nil)
	first := queue(t, win, fields{"setup": "same", "urgency": "urgent", "urgency_reason": "x", "minutes": 5})
	mate := queue(t, win, fields{"setup": "same", "minutes": 5})
	w.Pass(time.Minute)
	want(t, "batch", claim(t, win, "tcl"), first+" "+mate)
	queue(t, win, fields{"urgency": "owner", "urgency_reason": "mine"})
	joins := queue(t, win, fields{"setup": "same", "minutes": 5})

	w.Passes(12 * time.Minute) // the lease is over, and the keeper may still renew it
	want(t, "state in the time of grace", show(t, win, first)["state"], any("running"))
	want(t, "wakes in the time of grace", win.Wakes("tcl"), 1)
	w.Passes(4 * time.Minute)
	want(t, "state afterwards", show(t, win, first)["state"], any("waiting"))
	want(t, "wakes after the interruption", win.Wakes("tcl"), 2)
	contains(t, win.OK("list"), "interrupted")
	contains(t, watcher.Said(), "lease of tcl keeper on WIN ended")

	want(t, "the interrupted batch", claim(t, win, "tcl"), first+" "+mate)
	want(t, "passes are counted once", show(t, win, passed)["passed"], any(1.0))
	finish(win, first)
	finish(win, mate)
	w.Pass(time.Minute)
	want(t, "wakes for the next batch", win.Wakes("tcl"), 3)
	want(t, "alerts", len(win.Alerts()), 0)
	if s := show(t, win, joins)["state"]; s != "waiting" {
		t.Errorf("a later request joined the interrupted batch and is %v", s)
	}
}

func TestAnInterruptedRequestThatIsPutBackStillGoesFirst(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	win.Watch()
	first := queue(t, win, fields{"minutes": 5})
	w.Pass(time.Minute)
	want(t, "batch", claim(t, win, "tcl"), first)
	queue(t, win, fields{"urgency": "owner", "urgency_reason": "mine"})
	w.Passes(12 * time.Minute)
	want(t, "the interrupted batch", claim(t, win, "tcl"), first)
	win.OK("pause", first, "--unstarted") // a person used the device
	refused(t, win.Run("renew", first), 1, "a keeper went silent in the middle of it", "goes first")
	want(t, "it goes on first", claim(t, win, "tcl"), first)
	finish(win, first)
}

func TestTheOwnersDeviceIsLeftAloneEverywhere(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	laptop := w.Machine("BUILD-PC")
	first := queue(t, win, fields{"unbroken": true, "apps": []string{"com.example.finder"}})
	claim(t, win, "tcl")
	win.OK("session", "open", first)
	contains(t, laptop.OK("guard", "off", "tcl", "--for", "2h"), "No keeper starts on tcl", "Request "+first+" runs there now")
	const by = "used by the Owner by hand until 2026-12-28 14:00 UTC"
	const why, needs = "tcl is " + by, "needs tcl, which is " + by
	contains(t, win.OK("renew", first), `"pause_at": "2026-12-28T12:0`, `"pause_why": "`+why)
	refused(t, win.Run("session", "begin", first), 5, why)
	win.OK("session", "close", "tcl")
	win.OKInput(`{"runs": 1}`, "pause", first, "--progress", "-")

	calls := len(win.ADBCalls())
	refused(t, win.Run("in-use", "tcl"), 5, why)
	refused(t, win.Run("next", "--device", "tcl"), 4, needs)
	urgent := queue(t, win, fields{"urgency": "owner", "urgency_reason": "mine"})
	both := queue(t, win, fields{"device": "redmi", "second_device": "tcl"})
	list := w.Machine("demo-note").Run("list")
	want(t, "requests that say why they wait", strings.Count(list.Stdout, needs), 3)
	contains(t, list.Stderr, why)
	win.Watch()
	w.Passes(12 * time.Minute)
	want(t, "wakes while the Owner has it", win.Wakes("tcl"), 0)
	want(t, "adb calls while the Owner has it", len(win.ADBCalls()), calls)
	for _, id := range []string{first, urgent, both} {
		if p := show(t, win, id)["passed"]; p != nil {
			t.Errorf("request %s was passed over %v times", id, p)
		}
	}

	// It ends by itself, or with guard on, on any machine.
	contains(t, win.OK("guard", "on", "tcl"), "Its guard on BUILD-PC stays off until 2026-12-28 14:0")
	w.Pass(time.Minute)
	want(t, "wakes afterwards", win.Wakes("tcl"), 1)
	win.OK("guard", "off", "tcl", "--for", "10m")
	refused(t, win.Run("next", "--device", "tcl"), 4, "by hand")
	w.Passes(12 * time.Minute)
	want(t, "tcl", claim(t, win, "tcl"), urgent)
}

func TestGuardOffWorksWithoutTheQueue(t *testing.T) {
	t.Parallel()
	_, win, _ := one(t)
	restore := win.CanLoseNetwork()()
	r := win.Run("guard", "off", "tcl")
	want(t, "exit code", r.Code, 0)
	contains(t, r.Stdout, "The guard of tcl is off")
	contains(t, r.Stderr, "the keepers were not told", "repeat this")
	restore()
	queue(t, win, nil)
	win.OK("next", "--device", "tcl")
}

func TestAKeeperThatFailsTwiceIsReportedOnce(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	watcher := win.Watch()
	id := queue(t, win, nil)
	for wakes := 1; wakes <= 2; wakes++ {
		w.Pass(time.Minute)
		want(t, "wakes", win.Wakes("tcl"), wakes)
		want(t, "alerts so far", len(win.Alerts()), 0)
		claim(t, win, "tcl")
		w.Passes(16 * time.Minute)
	}
	if alerts := win.Alerts(); len(alerts) != 1 {
		t.Fatalf("alerts: %q", alerts)
	}
	contains(t, win.Alerts()[0], "WIN", "keeper of tcl", "request "+id, "silent", "devq cancel "+id)
	watcher.Kill() // a new watcher knows what the Owner knows
	watcher = win.Watch()
	w.Passes(20 * time.Minute)
	want(t, "alerts later", len(win.Alerts()), 1)
	w.Passes(44 * time.Minute)
	want(t, "wakes after an hour", win.Wakes("tcl"), 3)
	noSecret(t, watcher.Said(), win.Alerts()[0])

	want(t, "batch", claim(t, win, "tcl"), id)
	finish(win, id)
	w.Pass(time.Minute)
	contains(t, watcher.Said(), "Solved: The keeper of tcl")
}

func TestAKeeperThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	win.Watch()
	queue(t, win, nil)
	w.Passes(10 * time.Minute)
	want(t, "wakes in the first ten minutes", win.Wakes("tcl"), 1)
	w.Passes(4 * time.Minute)
	want(t, "wakes after them", win.Wakes("tcl"), 2)
	want(t, "alerts after one wake more", len(win.Alerts()), 0)
	w.Passes(12 * time.Minute)
	want(t, "wakes after the second", win.Wakes("tcl"), 2)
	if alerts := win.Alerts(); len(alerts) != 1 || !strings.Contains(alerts[0], "did not start it") {
		t.Errorf("alerts: %q", alerts)
	}
}

// The wake for the second batch reaches a keeper whose old turn has just taken it.
func TestAKeeperThatFinishesAsItIsWoken(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	win.Watch()
	first := queue(t, win, nil)
	w.Pass(time.Minute)
	claim(t, win, "tcl")
	second := queue(t, win, nil)
	finish(win, first)
	w.Pass(time.Minute)
	want(t, "wakes", win.Wakes("tcl"), 2)
	want(t, "the old turn goes on", claim(t, win, "tcl"), second)
	refused(t, win.Run("next", "--device", "tcl"), 4, "request "+second)
	w.Pass(time.Minute)
	finish(win, second)
	third := queue(t, win, nil)
	want(t, "quicker than a pass", claim(t, win, "tcl"), third)
	finish(win, third)
	w.Passes(14 * time.Minute)
	want(t, "wakes in the end", win.Wakes("tcl"), 2)
	want(t, "alerts", len(win.Alerts()), 0)
}

func TestAWatcherKilledInAWakeDoesNotRepeatIt(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	watcher := win.Watch()
	queue(t, win, nil)
	release := win.HoldT3()
	t.Cleanup(release)
	watcher.Let(time.Minute)
	devqtest.Until(t, "T3 has the message", func() bool { return win.Wakes("tcl") == 1 })
	watcher.Kill()
	release()
	w.SetClock(w.Now.Add(3 * time.Hour))
	win.Watch()
	w.Passes(8 * time.Minute)
	want(t, "wakes", win.Wakes("tcl"), 1)
	w.Passes(4 * time.Minute)
	want(t, "wakes when the keeper gives no answer", win.Wakes("tcl"), 2)
}

func TestAT3ThatIsNotRunning(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	watcher := win.Watch()
	start := win.StopT3("No running T3 Code server uses this folder")
	queue(t, win, nil)
	w.Passes(20 * time.Minute)
	want(t, "messages", len(win.Messages()), 0)
	contains(t, watcher.Said(), "No running T3 Code server")
	noSecret(t, watcher.Said())
	start()
	w.Pass(time.Minute)
	want(t, "wakes once it runs", win.Wakes("tcl"), 1)
	w.Pass(time.Minute)
	want(t, "alerts for what is over", len(win.Alerts()), 0)
}

func TestAThreadThatTakesNoMessage(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	win.Watch()
	accept := win.RefuseThread(win.Thread("tcl"), "the thread waits for an answer")
	queue(t, win, nil)
	w.Passes(8 * time.Minute)
	want(t, "alerts at first", len(win.Alerts()), 0)
	w.Passes(20 * time.Minute)
	if alerts := win.Alerts(); len(alerts) != 1 {
		t.Fatalf("alerts: %q", alerts)
	}
	contains(t, win.Alerts()[0], "keeper of tcl", "waits for an answer")
	noSecret(t, win.Alerts()[0])
	accept()
	w.Pass(time.Minute)
	want(t, "wakes", win.Wakes("tcl"), 1)
}

func TestNobodyIsWokenWhileAPersonUsesTheDevice(t *testing.T) {
	t.Parallel()
	w, win, tcl := one(t)
	tcl.Open("com.example.films/.Main")
	watcher := win.Watch()
	queue(t, win, nil)
	w.Passes(24 * time.Minute)
	want(t, "messages", len(win.Messages()), 0)
	contains(t, watcher.Said(), "a person uses tcl", "com.example.films")
	tcl.Open("com.example.launcher/.Home")
	w.Pass(2 * time.Minute)
	want(t, "wakes", win.Wakes("tcl"), 1)
	tcl.Open("com.example.films/.Main") // before the keeper claimed
	w.Passes(14 * time.Minute)
	want(t, "wakes while it is in use again", win.Wakes("tcl"), 1)
	tcl.Open("com.example.launcher/.Home")
	w.Pass(2 * time.Minute)
	want(t, "wakes when it is free", win.Wakes("tcl"), 2)
	want(t, "alerts", len(win.Alerts()), 0)
}

func TestARequestWhoseDeviceIsOutOfReach(t *testing.T) {
	t.Parallel()
	w, win, tcl := one(t)
	w.Device("redmi")
	tcl.Drop()
	win.Watch()
	cast := queue(t, win, fields{"device": "redmi", "second_device": "tcl"})
	for range 3 { // it would be next after two passes
		id := queue(t, win, fields{"device": "redmi"})
		w.Pass(time.Minute)
		want(t, "redmi", claim(t, win, "redmi"), id)
		finish(win, id)
	}
	want(t, "wakes of redmi", win.Wakes("redmi"), 3)
	want(t, "wakes of tcl", win.Wakes("tcl"), 0)
	if p := show(t, win, cast)["passed"]; p != nil {
		t.Errorf("it was passed over %v times", p)
	}
	contains(t, w.Machine("demo-note").OK("list"), "needs tcl", "out of reach", "WIN says")
	refused(t, win.Run("next", "--device", "tcl"), 4, "request "+cast, "out of reach")
	want(t, "alerts at first", len(win.Alerts()), 0)
	w.Passes(36 * time.Minute)
	if alerts := win.Alerts(); len(alerts) != 1 || !strings.Contains(alerts[0], "tcl is out of reach") {
		t.Errorf("alerts: %q", alerts)
	}
	tcl.Return()
	w.Passes(6 * time.Minute)
	want(t, "wakes of tcl once it is back", win.Wakes("tcl"), 1)
	want(t, "tcl", claim(t, win, "tcl"), cast)
	if out := w.Machine("demo-note").OK("list"); strings.Contains(out, "out of reach") {
		t.Errorf("list still says:\n%s", out)
	}
}

func TestResultsAreSentWhenTheRequesterIsBack(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	note := w.Machine("demo-note")
	note.JoinTailnet()
	win.JoinTailnet()
	back := note.GoOffline()
	watcher := win.Watch()
	id := queue(t, note, nil)
	claim(t, win, "tcl")
	log := filepath.Join(t.TempDir(), "log.txt")
	if err := os.WriteFile(log, []byte("opened"), 0o600); err != nil {
		t.Fatal(err)
	}
	win.OKInput(measured, "finish", id, "done", "--result", "-", "--send", log)
	w.Passes(68 * time.Minute)
	want(t, "files before", len(note.Waiting()), 0)
	contains(t, watcher.Said(), "Online=false", "devq send "+id)
	if strings.Contains(watcher.Said(), note.Name) {
		t.Error("offline log exposed the destination")
	}
	back()
	w.Passes(6 * time.Minute)
	devqtest.Until(t, "the file arrives", func() bool { return len(note.Waiting()) == 1 })
	want(t, "alerts", len(win.Alerts()), 0)
	noSecret(t, watcher.Said())
}

func TestAnUnreadableRequestIsReportedOnce(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	id := queue(t, win, nil)
	win.Watch()
	w.Commit("requests/2.json", `{"format": 2, "id": 2}`)
	w.Passes(6 * time.Minute)
	if alerts := win.Alerts(); len(alerts) != 1 || !strings.Contains(alerts[0], "requests/2.json") {
		t.Errorf("alerts: %q", alerts)
	}
	want(t, "the others run", claim(t, win, "tcl"), id)
}

func TestTheWatcherSaysWhatItsSettingsLack(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	refused(t, win.Run("watch"), 1, "no settings", "watch.json")
	path := filepath.Join(win.Home(), "watch.json")
	put := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(win.Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	put(`{"t3": "/nowhere/t3", "keepers": {"tcl": "secret thread", "toaster": "secret-1"}, "owner_thread": ""}`)
	r := win.Run("watch")
	refused(t, r, 1, "/nowhere/t3", "T3 folder", "thread of tcl", "toaster", "owner_thread")
	noSecret(t, r.Stderr)
	put(`{"threads": "secret-1"}`)
	r = win.Run("watch")
	refused(t, r, 1, "threads")
	noSecret(t, r.Stderr)
	win.SetUpWatch("win", "tcl")
	refused(t, win.Run("watch"), 1, "standby_for names this machine")
	win.SetUpWatch("", "tcl")
	watcher := win.Watch()
	refused(t, win.Run("watch"), 1, "another devq watch")
	watcher.Kill()
	win.Watch() // the lock went with it
}

func TestTheWatcherPutsTheGuardBack(t *testing.T) {
	t.Parallel()
	w, win, _ := one(t)
	adb := filepath.Join(t.TempDir(), "platform-tools", "adb")
	if runtime.GOOS == "windows" {
		adb += ".exe"
	}
	w.PutADB(adb, "1")
	win.OK("guard", "install", adb)
	watcher := win.Watch()
	connect := func() int {
		c := win.Command(adb, "connect", "10.123.45.56")
		c.Start()
		return c.Wait().Code
	}
	w.PutADB(adb, "2")
	want(t, "adb after the update", connect(), 0)
	w.Pass(time.Minute)
	want(t, "adb after a pass", connect(), 1)
	contains(t, watcher.Said(), "guard is back")
	version := win.Command(adb, "version")
	version.Start()
	contains(t, version.Wait().Stdout, "Version 2")
	want(t, "alerts", len(win.Alerts()), 0)

	w.PutProgram(adb, []byte("no program"))
	w.Passes(10 * time.Minute)
	if alerts := win.Alerts(); len(alerts) != 1 || !strings.Contains(alerts[0], "guard") || !strings.Contains(alerts[0], "does not work") {
		t.Errorf("alerts: %q", alerts)
	}
	w.PutADB(adb, "3")
	w.Pass(time.Minute)
	want(t, "adb in the end", connect(), 1)
	want(t, "alerts in the end", len(win.Alerts()), 1)
}

func TestOutageAlertAcceptedBeforeWatcherCrash(t *testing.T) {
	t.Parallel()
	w, win, tv := one(t)
	tv.Drop()
	queue(t, win, nil)
	v := win.Watch()
	w.Passes(28 * time.Minute)
	release := win.HoldT3()
	t.Cleanup(release)
	v.Let(3 * time.Minute)
	devqtest.Until(t, "T3 accepted alert", func() bool { return len(win.Alerts()) == 1 })
	v.Kill()
	release()
	v = win.Watch()
	w.Passes(6 * time.Minute)
	want(t, "alerts", len(win.Alerts()), 1)
	contains(t, v.Said(), "uncertain", "inspect T3")
}

func TestSubscribedOutage(t *testing.T) {
	for _, failure := range []string{"service", "authorization"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			w, win, tv := one(t)
			if failure == "authorization" {
				tv.Set("state-error", "device unauthorized")
			} else {
				tv.Set("state-error", "cannot connect to daemon")
			}
			id := queue(t, win, nil)
			wait := func() { refused(t, win.Run("wait", id, "--notify", "requester", "--limit", "1ms"), 13) }
			wait()
			win.Watch()
			w.Passes(32 * time.Minute)
			want(t, "no premature escalation", len(win.Messages()), 0)
			wait()
			wait()
			w.Pass(time.Minute)
			messages := win.Messages()
			if len(messages) == 0 || messages[0].Thread != "requester" {
				t.Fatal("requester did not hear first")
			}
			contains(t, messages[0].Message, "tcl", failure, "devq explain")
			count := 1
			if failure == "authorization" {
				count++
			}
			want(t, "one request notice plus necessary action", len(messages), count)
			want(t, "owner actions", len(win.Alerts()), count-1)
			contains(t, win.OK("metrics"), `"notices": 1`)
		})
	}
}

func TestAbandonedOutageSubscription(t *testing.T) {
	t.Parallel()
	w, win, tv := one(t)
	tv.Set("state-error", "device unauthorized")
	id := queue(t, win, nil)
	refused(t, win.Run("wait", id, "--notify", "requester", "--limit", "1ms"), 13)
	v := win.Watch()
	w.Passes(32 * time.Minute)
	want(t, "requester grace", len(win.Alerts()), 0)
	v.Kill()
	win.Watch()
	w.Passes(12 * time.Minute)
	want(t, "escalated once", len(win.Alerts()), 1)
}

func TestReconnectWriteRetriedAcrossRestart(t *testing.T) {
	t.Parallel()
	w, win, tv := one(t)
	tv.Drop()
	queue(t, win, nil)
	path := filepath.Join(win.Home(), "block-push")
	win.WatchGit()
	win.Env = append(win.Env, "FAKE_GIT_BLOCK_PUSH="+path)
	v := win.Watch()
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	tv.Return()
	w.Pass(time.Minute)
	contains(t, v.Said(), "cannot record connection metrics")
	v.Kill()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	win.Watch()
	w.Pass(time.Minute)
	contains(t, win.OK("metrics"), `"recoveries": 1`, `"route": 60`)
}
