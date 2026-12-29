package session

import (
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

const (
	peer   = "   4: 382D7B0A:15B3 4D2D7B0A:C002 01 00000000:00000000\n" // 10.123.45.77
	mirror = " 4242 shell    app_process / com.genymobile.scrcpy.Server 2.4\n"
)

func TestACleanRunIsNotSpoiled(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	id := opened(t, win)
	win.OK("session", "begin", id)
	tcl.Open(finder + "/.Main")
	ends(t, win.Run("session", "begin", id), 1, "has not ended")
	run := object(t, win.OK("session", "end", id))
	if run["spoiled"] != false || run["notes"] != nil {
		t.Errorf("the run is %v", run)
	}
	ends(t, win.Run("session", "end", id), 1, "no run has begun")
}

func TestInterferenceSpoilsARun(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before, during func(d *devqtest.Device)
		saw            []string
	}{
		"an app that comes and goes": {
			during: func(d *devqtest.Device) {
				d.Open("com.example.films/.Main")
				d.Open(finder + "/.Main")
			}, saw: []string{"another app in front", "com.example.films/.Main", `"at": "2026-12-28T12:0`}},
		"a second client that comes": {
			during: func(d *devqtest.Device) { d.Set("net", peer) },
			saw:    []string{"another adb client", "10.123.45.77"}},
		"a mirror left running": {
			before: func(d *devqtest.Device) { d.Set("ps", d.Get("ps")+mirror) },
			saw:    []string{"a mirror", "scrcpy"}},
		"another app that plays": {
			before: func(d *devqtest.Device) {
				d.Set("media", d.Get("media")+movie)
			}, saw: []string{"another app playing", "com.example.films"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := devqtest.New(t)
			tcl, win := w.Device("tcl"), w.Machine("WIN")
			id := opened(t, win)
			if c.before != nil {
				c.before(tcl)
				ends(t, win.Run("session", "begin", id), spoiled, c.saw...)
			} else {
				win.OK("session", "begin", id)
				c.during(tcl)
				// It is known while the run goes on.
				tcl.Until("seen", func() bool { return strings.Contains(win.OK("session", "status", "tcl"), c.saw[0]) })
				tcl.Remove("net")
			}
			ends(t, win.Run("session", "end", id), spoiled, c.saw...)
		})
	}
}

func TestARunThatNobodyWatchedIsNotClean(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	win.Env = append(win.Env, "DEVQ_LOOK_LIMIT=1s")
	id := opened(t, win)

	tcl.Set("deaf", "")
	ends(t, win.Run("session", "begin", id), spoiled, "the run was not watched", "did not answer the watch for 1s")
	tcl.Open("com.example.films/.Main")
	tcl.Open(finder + "/.Main")
	// The device's own log still tells what else happened.
	ends(t, win.Run("session", "end", id), spoiled, "the run was not watched", "com.example.films/.Main")

	tcl.Remove("deaf")
	win.OK("session", "begin", id)
	tcl.Set("deaf", "")
	tcl.Until("noticed", func() bool { return strings.Count(win.OK("session", "status", "tcl"), "the run was not watched") == 2 })
	tcl.Remove("deaf")
	ends(t, win.Run("session", "end", id), spoiled, "the run was not watched")

	win.OK("session", "begin", id)
	win.OK("session", "end", id)
}

func TestAVisitOfAnotherMachineDoesNotSpoilARun(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	id := opened(t, win)
	win.OK("session", "begin", id)
	tcl.Set("visit", "")
	tcl.Set("net", peer)
	win.OK("session", "end", id)
	win.OK("session", "begin", id)
	tcl.Set("net", peer+peer) // the visitor and somebody else
	tcl.Until("seen", func() bool { return strings.Contains(win.OK("session", "status", "tcl"), "another adb client") })
	ends(t, win.Run("session", "end", id), spoiled)
}

func TestAQuietRunIsOnlyLookedAtBeforeAndAfter(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	id := opened(t, win, "quiet=true")
	win.OK("session", "begin", id)
	during := len(win.ADBCalls())
	tcl.Open("com.example.films/.Main")
	tcl.Open(finder + "/.Main")
	if n := len(win.ADBCalls()); n != during || len(calls(win, "devq-watch")) > 0 {
		t.Errorf("adb was called during the run")
	}
	// The device's own log tells afterwards.
	ends(t, win.Run("session", "end", id), spoiled, "com.example.films/.Main", `"quiet": true`)

	tcl.Set("oldest", "9999999999.000  1  1 I later: 1\n")
	win.OK("session", "begin", id)
	ends(t, win.Run("session", "end", id), 0, "nothing earlier was watched")
}

func TestABatchRunsInOneSession(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	for range 2 {
		win.OKInput(`{"device": "tcl", "requester": "a", "purpose": "p", "build": {"installed": true}, "setup": "s", "steps": ["x"], "measure": ["y"], "minutes": 5}`, "submit", "-")
	}
	win.OK("next", "--device", "tcl")
	ends(t, win.Run("session", "open", "1"), 2, "--app")
	win.OK("session", "open", "1", "--app", finder)
	win.OK("session", "begin", "1")
	ends(t, win.Run("session", "end", "2"), 1, "request 1")
	tcl.Set("net", peer)
	ends(t, win.Run("session", "end", "1"), spoiled)
	tcl.Remove("net")
	win.OK("session", "begin", "2")
	win.OK("session", "end", "2")
	runs := object(t, win.OK("session", "close", "tcl"))["runs"].([]any)
	if len(runs) != 2 || runs[0].(map[string]any)["spoiled"] != true || runs[1].(map[string]any)["spoiled"] != false {
		t.Errorf("runs are %v", runs)
	}
}
