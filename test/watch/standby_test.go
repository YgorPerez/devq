package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// two is a world with a free TCL, WIN and the laptop that stands in for it.
func two(t *testing.T) (w *devqtest.World, win, laptop *devqtest.Machine) {
	t.Helper()
	w = devqtest.New(t)
	w.Device("tcl")
	win, laptop = w.Machine("WIN"), w.Machine("BUILD-PC")
	win.SetUpWatch("", "tcl")
	laptop.SetUpWatch("WIN", "tcl")
	return w, win, laptop
}

func TestTheStandbyTakesOverAndHandsBack(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	primary := win.Watch()
	laptop.Watch()
	w.Passes(14 * time.Minute)
	refused(t, laptop.Run("next", "--device", "tcl"), 4, "WIN serves tcl")
	primary.Kill()
	first := queue(t, laptop, nil)
	w.Passes(6 * time.Minute)
	want(t, "wakes before ten minutes", laptop.Wakes("tcl"), 0)
	w.Passes(6 * time.Minute)
	want(t, "wakes after ten minutes", laptop.Wakes("tcl"), 1)
	want(t, "batch", claim(t, laptop, "tcl"), first)

	win.Watch()
	second := queue(t, laptop, nil)
	w.Passes(4 * time.Minute)
	want(t, "WIN leaves the running block alone", win.Wakes("tcl"), 0)
	laptop.OK("renew", first)
	finish(laptop, first)
	refused(t, laptop.Run("next", "--device", "tcl"), 4, "WIN serves tcl")
	w.Pass(time.Minute)
	want(t, "wakes on WIN", win.Wakes("tcl"), 1)
	want(t, "wakes on the standby", laptop.Wakes("tcl"), 1)
	want(t, "batch", claim(t, win, "tcl"), second)
	want(t, "alerts", len(win.Alerts())+len(laptop.Alerts()), 0)
}

func TestSignsOfLifeLeaveNoHistory(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	queue(t, win, fields{"device": "firestick"}) // which nobody serves here
	head := w.Head()
	win.Watch()
	laptop.Watch()
	seen := map[string]bool{}
	for range 15 {
		w.Pass(time.Minute)
		signs := w.Signs()
		if len(signs) != 1 {
			t.Fatalf("signs of %v, want only WIN's", signs)
		}
		seen[signs["win"]] = true
	}
	if n := len(seen); n < 4 || n > 6 {
		t.Errorf("%d signs in 15 minutes, want one every 3", n)
	}
	want(t, "the queue", w.Head(), head)
	want(t, "commits behind a sign", w.Git("rev-list", "--count", "refs/devq/watch/win"), "1")
}

func TestAStandbyWithoutNetworkDoesNotTakeOver(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	lose := laptop.CanLoseNetwork()
	laptop.Watch()
	win.Watch()
	w.Passes(4 * time.Minute)
	restore := lose()
	id := queue(t, win, fields{"minutes": 60})
	claim(t, win, "tcl")
	queue(t, win, nil)
	w.Passes(24 * time.Minute)
	restore()
	w.Passes(4 * time.Minute)
	want(t, "messages on the standby", len(laptop.Messages()), 0)
	want(t, "state", show(t, win, id)["state"], any("running"))
	contains(t, laptop.Run("next", "--device", "tcl").Stderr, "WIN serves tcl")
}

// Neither machine can leave or see a sign, and the standby looks first afterwards.
func TestGitHubDownForAnHour(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	laptop.Watch()
	win.Watch()
	id := queue(t, win, nil)
	w.Pass(time.Minute)
	want(t, "wakes before", win.Wakes("tcl"), 1)
	claim(t, win, "tcl")
	restore := w.TakeDown()
	w.Passes(time.Hour)
	restore()
	w.Pass(2 * time.Minute)
	win.OK("renew", id) // the keeper had no way to do so before
	w.Passes(10 * time.Minute)
	want(t, "state", show(t, win, id)["state"], any("running"))
	finish(win, id)
	want(t, "wakes", win.Wakes("tcl"), 1)
	want(t, "messages on the standby", len(laptop.Messages()), 0)
	want(t, "alerts", len(win.Alerts()), 0)

	restore = w.TakeDown()
	w.Passes(124 * time.Minute)
	if alerts := win.Alerts(); len(alerts) != 1 || !strings.Contains(alerts[0], "out of reach for 2 hours") {
		t.Errorf("alerts: %q", alerts)
	}
	want(t, "alerts of the standby", len(laptop.Alerts()), 0)
	restore()
}

func TestWINSleepsWhileItsKeeperRuns(t *testing.T) {
	t.Parallel()
	w, win, _ := two(t)
	watcher := win.Watch()
	id := queue(t, win, nil)
	w.Pass(time.Minute)
	claim(t, win, "tcl")
	w.Pass(time.Minute)
	before := w.Signs()["win"]
	w.Pass(time.Hour) // asleep, and no standby is on
	if w.Signs()["win"] == before {
		t.Error("no sign of life at once")
	}
	w.Pass(2 * time.Minute)
	win.OK("renew", id) // the keeper woke up in the middle of its run
	w.Passes(10 * time.Minute)
	want(t, "state", show(t, win, id)["state"], any("running"))
	want(t, "wakes", win.Wakes("tcl"), 1)
	contains(t, watcher.Said(), "was away for 1h")
}

func TestWINWakesUpAfterTheStandbyTookOver(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	primary := win.Watch()
	standby := laptop.Watch()
	id := queue(t, win, nil)
	w.Pass(time.Minute)
	claim(t, win, "tcl")
	for range 8 { // WIN sleeps
		w.SetClock(w.Now.Add(2 * time.Minute))
		standby.Step()
	}
	want(t, "wakes on the standby", laptop.Wakes("tcl"), 1)
	want(t, "batch", claim(t, laptop, "tcl"), id)
	primary.Step()
	refused(t, win.Run("renew", id), 1, "BUILD-PC")
	refused(t, win.RunInput(measured, "finish", id, "done", "--result", "-"), 1, "BUILD-PC")
	w.Passes(4 * time.Minute)
	want(t, "wakes on WIN", win.Wakes("tcl"), 1)
	finish(laptop, id)
	want(t, "state", show(t, win, id)["state"], any("done"))
}

// The standby's clock is half an hour behind, so by WIN's its lease is over at once.
func TestWINReadsTheStandbysLeaseByTheStandbysClock(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	laptop.Ahead = -30 * time.Minute
	standby := laptop.Watch()
	id := queue(t, win, fields{"minutes": 24})
	w.Passes(12 * time.Minute)
	want(t, "batch", claim(t, laptop, "tcl"), id)
	win.Watch()
	w.Passes(4 * time.Minute) // the standby hands back, which shows its clock
	standby.Kill()
	w.Passes(14 * time.Minute)
	want(t, "state before the lease ends", show(t, win, id)["state"], any("running"))
	w.Passes(12 * time.Minute)
	want(t, "wakes afterwards", win.Wakes("tcl"), 1)
}

// WIN's keeper has 90 minutes left, and nobody holds the device.
func TestTheLeaseOfAPrimaryThatIsGoneDoesNotCount(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	primary := win.Watch()
	laptop.Watch()
	id := queue(t, win, fields{"minutes": 90, "unbroken": true})
	other := queue(t, win, fields{"urgency": "owner", "urgency_reason": "mine"})
	want(t, "batch", claim(t, win, "tcl"), other)
	finish(win, other)
	want(t, "batch", claim(t, win, "tcl"), id)
	queue(t, win, fields{"urgency": "owner", "urgency_reason": "mine"})
	primary.Kill()
	w.Passes(8 * time.Minute)
	want(t, "state before ten minutes", show(t, laptop, id)["state"], any("running"))
	w.Passes(4 * time.Minute)
	want(t, "wakes after ten minutes", laptop.Wakes("tcl"), 1)
	want(t, "the interrupted one goes first", claim(t, laptop, "tcl"), id)

	log := filepath.Join(t.TempDir(), "A Private Title.txt")
	if err := os.WriteFile(log, []byte("opened"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"finish", id, "done", "--result", "-", "--send", log}, {"pause", id, "--progress", "-", "--send", log}} {
		r := win.RunInput(measured, args...)
		refused(t, r, 1, "BUILD-PC", "took it over", "kept", filepath.Join("refused", id))
		kept := filepath.Join(win.Home(), "refused", id)
		if data, err := os.ReadFile(filepath.Join(kept, "file-1.txt")); err != nil || string(data) != "opened" {
			t.Errorf("kept %q, %v", data, err)
		}
		if data, err := os.ReadFile(filepath.Join(kept, "result.json")); err != nil || string(data) != measured {
			t.Errorf("kept %q, %v", data, err)
		}
		if err := os.RemoveAll(kept); err != nil {
			t.Fatal(err)
		}
	}
	finish(laptop, id)
	refused(t, win.RunInput(measured, "finish", id, "done", "--result", "-"), 1, "already done", "BUILD-PC")
}

// WIN lost only GitHub: its keeper goes on with the test and holds the device.
func TestTheStandbyWaitsForTheLockOnTheDevice(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	tcl := w.Device("tcl")
	lose := win.CanLoseNetwork()
	laptop.OwnPorts()
	win.Watch()
	standby := laptop.Watch()
	id := queue(t, win, fields{"minutes": 90, "apps": []string{"com.example.finder"}})
	waits := queue(t, win, nil)
	claim(t, win, "tcl")
	win.OK("session", "open", id)
	win.OK("session", "begin", id)
	// The standby connects, but identity is still pending at the first recheck.
	tcl.Remove("visit")
	tcl.Set("delay-identity", "yes")
	restore := lose()
	w.Passes(28 * time.Minute)
	want(t, "visit checked during identity", tcl.Get("visit-checked"), "yes")
	want(t, "messages on the standby", len(laptop.Messages()), 0)
	if r := show(t, laptop, id); r["state"] != "running" || r["interrupted"] != nil {
		t.Errorf("the request is %v, interrupted %v", r["state"], r["interrupted"])
	}
	if p := show(t, laptop, waits)["passed"]; p != nil {
		t.Errorf("the other was passed over %v times", p)
	}
	contains(t, standby.Said(), "still holds tcl", "tcl keeper on WIN")
	restore()
	win.OK("session", "end", id) // exit code 0: the visits did not spoil the run
	win.OK("session", "close", "tcl")
	finish(win, id)
	want(t, "alerts", len(win.Alerts())+len(laptop.Alerts()), 0)
}

func TestTheStandbyServesWhileT3IsDownOnWIN(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	win.Watch()
	laptop.Watch()
	start := win.StopT3("No running T3 Code server uses this folder")
	first := queue(t, win, nil)
	w.Passes(8 * time.Minute)
	want(t, "wakes before ten minutes", laptop.Wakes("tcl"), 0)
	w.Passes(8 * time.Minute)
	want(t, "wakes after ten minutes", laptop.Wakes("tcl"), 1)
	want(t, "batch", claim(t, laptop, "tcl"), first)
	if alerts := laptop.Alerts(); len(alerts) != 1 {
		t.Fatalf("alerts: %q", alerts)
	}
	contains(t, laptop.Alerts()[0], "WIN", "tcl", "T3", "BUILD-PC serves")
	finish(laptop, first)
	second := queue(t, win, nil)
	w.Pass(time.Minute)
	want(t, "the next batch goes there too", claim(t, laptop, "tcl"), second)
	third := queue(t, win, nil)

	start()
	w.Passes(4 * time.Minute)
	finish(laptop, second)
	w.Passes(4 * time.Minute)
	want(t, "wakes on WIN once T3 runs", win.Wakes("tcl"), 1)
	refused(t, laptop.Run("next", "--device", "tcl"), 4, "WIN serves")
	want(t, "batch", claim(t, win, "tcl"), third)
	finish(win, third)
	w.Passes(6 * time.Minute)
	want(t, "alerts in all", len(win.Alerts())+len(laptop.Alerts()), 1)
}

func TestOnlyTheDeviceOfAStuckKeeperMoves(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		refuses bool
		after   time.Duration // until it moves
	}{"its thread takes no message": {true, 14 * time.Minute}, "it does not answer": {false, 26 * time.Minute}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := devqtest.New(t)
			w.Device("tcl")
			w.Device("redmi")
			win, laptop := w.Machine("WIN"), w.Machine("BUILD-PC")
			win.SetUpWatch("", "tcl", "redmi")
			laptop.SetUpWatch("WIN", "tcl", "redmi")
			win.Watch()
			laptop.Watch()
			if c.refuses {
				win.RefuseThread(win.Thread("tcl"), "the thread waits for an answer")
			}
			id := queue(t, win, nil)
			w.Passes(c.after)
			want(t, "wakes for tcl on the standby", laptop.Wakes("tcl"), 1)
			redmi := queue(t, win, fields{"device": "redmi"})
			w.Passes(2 * time.Minute)
			want(t, "wakes for redmi on WIN", win.Wakes("redmi"), 1)
			want(t, "wakes for redmi on the standby", laptop.Wakes("redmi"), 0)
			refused(t, laptop.Run("next", "--device", "redmi"), 4, "WIN serves redmi")
			want(t, "redmi", claim(t, win, "redmi"), redmi)
			finish(win, redmi)
			want(t, "tcl", claim(t, laptop, "tcl"), id)
			w.Pass(2 * time.Minute)
			finish(laptop, id)
			next := queue(t, win, nil)
			w.Passes(4 * time.Minute)
			want(t, "the next one goes there too", claim(t, laptop, "tcl"), next)
			if alerts := win.Alerts(); len(alerts) != 1 || !strings.Contains(alerts[0], "keeper of tcl") {
				t.Errorf("alerts: %q", alerts)
			}
			want(t, "alerts of the standby", len(laptop.Alerts()), 0)
		})
	}
}

func TestTheStandbyGoesOfflineWithARequest(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	standby := laptop.Watch()
	id := queue(t, laptop, nil)
	w.Passes(12 * time.Minute)
	want(t, "batch", claim(t, laptop, "tcl"), id)
	standby.Kill()
	win.Watch()
	w.Passes(8 * time.Minute)
	want(t, "wakes while the lease lasts", win.Wakes("tcl"), 0)
	w.Passes(8 * time.Minute)
	want(t, "wakes afterwards", win.Wakes("tcl"), 1)
	want(t, "batch", claim(t, win, "tcl"), id)
	refused(t, laptop.Run("renew", id), 1, "WIN")
}

// WIN is back and the standby has not noticed: both wake a keeper for one request.
func TestBothMachinesServeAtOnce(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	laptop.Watch()
	w.Passes(12 * time.Minute)
	id := queue(t, laptop, nil)
	win.Watch()
	want(t, "wakes on WIN", win.Wakes("tcl"), 1)
	started := []*devqtest.Process{win.Start("", "next", "--device", "tcl"), laptop.Start("", "next", "--device", "tcl")}
	winner, codes := win, 0
	for i, p := range started {
		r := p.Wait()
		codes += r.Code
		if r.Code == 0 && i == 1 {
			winner = laptop
		}
	}
	want(t, "exit codes, one 0 and one 4", codes, 4)
	w.Passes(4 * time.Minute)
	finish(winner, id)
	w.Passes(14 * time.Minute)
	want(t, "wakes on WIN afterwards", win.Wakes("tcl"), 1)
	if n := laptop.Wakes("tcl"); n > 1 {
		t.Errorf("the standby woke its keeper %d times", n)
	}
	want(t, "alerts", len(win.Alerts())+len(laptop.Alerts()), 0)
}
