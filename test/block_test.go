package test

import (
	"fmt"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

const partial = `{"first_frame_ms": [812]}`

func TestALongTestRunsInBlocksBetweenShortOnes(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		alone("long", 75, nil),
		alone("short 0", 10, nil),
		alone("short 1", 10, nil),
		alone("short 2", 10, nil),
	)
	block := object(t, win.OK("next", "--device", "tcl"))
	want(t, "first block", ids(t, block), "1")
	want(t, "pause_at", fmt.Sprint(block["pause_at"]), "2026-12-28T12:30:00Z")
	want(t, "lease_until", fmt.Sprint(block["lease_until"]), "2026-12-28T12:30:00Z")
	w.Now = w.Now.Add(30 * time.Minute)
	win.OKInput(partial, "pause", "1", "--progress", "-")
	got := show(t, win, "1")
	if got["state"] != "paused" || got["left_minutes"] != 45.0 {
		t.Errorf("state %v with %v minutes left", got["state"], got["left_minutes"])
	}
	want(t, "between blocks", serve(t, win, "tcl"), "2")
	want(t, "between blocks", serve(t, win, "tcl"), "3")
	block = object(t, win.OK("next", "--device", "tcl"))
	want(t, "after two passes", ids(t, block), "1")
	progress := block["requests"].([]any)[0].(map[string]any)["progress"]
	want(t, "progress", fmt.Sprint(progress), "map[first_frame_ms:[812]]")
	w.Now = w.Now.Add(30 * time.Minute)
	win.OKInput(partial, "pause", "1", "--progress", "-", "--left", "20")
	want(t, "the last short one", serve(t, win, "tcl"), "4")
	block = object(t, win.OK("next", "--device", "tcl"))
	want(t, "the last block", ids(t, block), "1")
	want(t, "lease of the last block", fmt.Sprint(block["lease_until"]), "2026-12-28T13:20:00Z")
	if at := block["pause_at"]; at != nil {
		t.Errorf("pause_at is %v while nobody waits", at)
	}
}

func TestPauseReturnsTheRestOfTheBatch(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w, fields{"minutes": 10}, fields{"minutes": 10}, fields{"minutes": 10})
	want(t, "batch", claim(t, win, "tcl"), "1 2 3")
	other := queue(t, win, alone("other", 5, nil))
	win.OKInput(measured, "finish", "1", "done", "--result", "-")
	w.Now = w.Now.Add(30 * time.Minute)
	win.OKInput(partial, "pause", "2", "--progress", "-", "--left", "15")
	for id, state := range map[string]string{"1": "done", "2": "paused", "3": "waiting"} {
		if got := show(t, win, id)["state"]; got != state {
			t.Errorf("request %s is %v, want %s", id, got, state)
		}
	}
	// 3 comes first; 2 has the same setup and what is left of it still fits.
	want(t, "the paused one rejoins its batch", serve(t, win, "tcl"), "3 2")
	want(t, "then", serve(t, win, "tcl"), other)
}

func TestARequestThatDidNotStartGoesBackAsItWas(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		fields{"minutes": 60, "unbroken": true},
		fields{"minutes": 25},
	)
	want(t, "the short one first", claim(t, win, "tcl"), "2 1")
	queue(t, win, alone("other", 5, nil))
	win.OKInput(measured, "finish", "2", "done", "--result", "-")
	win.OK("pause", "1", "--unstarted")
	got := show(t, win, "1")
	if got["state"] != "waiting" || got["run"] != nil || got["passed"] != 1.0 {
		t.Errorf("state %v, run %v, passed %v", got["state"], got["run"], got["passed"])
	}
}

func TestPauseRefusals(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, alone("whole", 60, fields{"unbroken": true}))
	refused(t, win.RunInput(partial, "pause", "1", "--progress", "-"), 1, "request 1 is waiting")
	win.OK("next", "--device", "tcl")
	head := w.Head()
	refused(t, win.RunInput(partial, "pause", "1", "--progress", "-"), 1, "unbroken")
	refused(t, win.Run("pause", "1"), 2, "--progress", "--unstarted")
	refused(t, win.RunInput(`[]`, "pause", "1", "--progress", "-"), 2, "JSON object")
	refused(t, win.RunInput(partial, "pause", "1", "--progress", "-", "--left", "-1"), 2, "--left")
	refused(t, w.Machine("BUILD-PC").Run("pause", "1", "--unstarted"), 1, "WIN")
	refused(t, w.Machine("BUILD-PC").Run("renew", "1"), 1, "WIN")
	refused(t, win.Run("renew", "1", "--minutes", "0"), 2, "--minutes")
	if w.Head() != head {
		t.Error("a refused command changed the queue")
	}
}

func TestAnUnbrokenRunGoesWhenAloneOrPassedOverTwice(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	short := func() { queue(t, win, alone("short", 20, nil)) }
	whole := alone("whole", 90, fields{"unbroken": true})
	queue(t, win, whole)
	short()
	want(t, "first pass", claim(t, win, "tcl"), "2")
	short()
	win.OKInput(measured, "finish", "2", "done", "--result", "-")
	want(t, "second pass", claim(t, win, "tcl"), "3")
	short()
	win.OKInput(measured, "finish", "3", "done", "--result", "-")
	block := object(t, win.OK("next", "--device", "tcl"))
	want(t, "after two passes", ids(t, block), "1")
	want(t, "lease", fmt.Sprint(block["lease_until"]), "2026-12-28T13:30:00Z")
	if at := block["pause_at"]; at != nil {
		t.Errorf("an unbroken run has pause_at %v", at)
	}
	win.OKInput(measured, "finish", "1", "done", "--result", "-")
	serve(t, win, "tcl")
	queue(t, win, whole)
	want(t, "alone", serve(t, win, "tcl"), "5")
}

func TestRenewKeepsTheLeaseAndSaysWhenToPause(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		fields{"minutes": 20},
		fields{"minutes": 20},
	)
	win.OK("next", "--device", "tcl")
	w.Now = w.Now.Add(35 * time.Minute)
	got := object(t, win.OK("renew", "1"))
	want(t, "lease", fmt.Sprint(got["lease_until"]), "2026-12-28T12:50:00Z")
	if got["pause_at"] != nil {
		t.Errorf("pause_at is %v while nobody waits", got["pause_at"])
	}
	queue(t, win, alone("other", 5, nil))
	got = object(t, win.OK("renew", "1", "--minutes", "5"))
	want(t, "a lease never gets shorter", fmt.Sprint(got["lease_until"]), "2026-12-28T12:50:00Z")
	want(t, "pause_at", fmt.Sprint(got["pause_at"]), "2026-12-28T12:30:00Z")
	run := show(t, win, "2")["run"].(map[string]any)
	want(t, "the rest of the batch", fmt.Sprint(run["lease_until"]), "2026-12-28T12:50:00Z")
}

func TestTheTCLKeeperRunsATwoDeviceRequest(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, alone("cast", 10, fields{"device": "redmi", "second_device": "tcl"}))
	refused(t, win.Run("next", "--device", "redmi"), 4, "request 1", "keeper of tcl")
	want(t, "tcl", claim(t, win, "tcl"), "1")
	queue(t, win, alone("other", 10, fields{"device": "redmi"}))
	refused(t, win.Run("next", "--device", "redmi"), 4, "request 1", "redmi")
	win.OKInput(measured, "finish", "1", "done", "--result", "-")
	want(t, "redmi", claim(t, win, "redmi"), "2")
}

func TestATwoDeviceRequestIsNotStarvedByTwoBusyDevices(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	add := func(device string) string { return queue(t, win, alone("one", 10, fields{"device": device})) }
	finish := func(id string) { win.OKInput(measured, "finish", id, "done", "--result", "-") }
	add("redmi")
	want(t, "redmi", claim(t, win, "redmi"), "1")
	queue(t, win, alone("both", 10, fields{"second_device": "redmi"}))
	for range 2 { // tcl works on while redmi is busy
		id := add("tcl")
		want(t, "tcl", serve(t, win, "tcl"), id)
	}
	add("tcl")
	refused(t, win.Run("next", "--device", "tcl"), 4, "held for request 2", "redmi")
	add("redmi")
	finish("1")
	refused(t, win.Run("next", "--device", "redmi"), 4, "request 2", "keeper of tcl")
	want(t, "both", claim(t, win, "tcl"), "2")
}

// Two requests want each other's devices, and both keepers ask at once.
func TestTwoKeepersNeverBlockEachOther(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win, laptop := w.Machine("WIN"), w.Machine("BUILD-PC")
	prepare(t, w,
		alone("a", 10, fields{"device": "redmi", "second_device": "firestick"}),
		alone("b", 10, fields{"device": "firestick", "second_device": "redmi"}),
		alone("c", 10, fields{"device": "firestick", "second_device": "tcl"}),
	)
	for _, id := range []string{"1", "2", "3"} {
		got := map[string]string{}
		started := map[string]*devqtest.Process{
			"redmi":     win.Start("", "next", "--device", "redmi"),
			"firestick": laptop.Start("", "next", "--device", "firestick"),
			"tcl":       laptop.Start("", "next", "--device", "tcl"),
		}
		for device, p := range started {
			switch r := p.Wait(); r.Code {
			case 0:
				got[device] = ids(t, object(t, r.Stdout))
			case 4:
			default:
				t.Fatalf("exit %d\n%s", r.Code, r.Stderr)
			}
		}
		owner := map[string]string{"1": "redmi", "2": "firestick", "3": "tcl"}[id]
		if len(got) != 1 || got[owner] != id {
			t.Fatalf("got %v, want request %s with the keeper of %s", got, id, owner)
		}
		m := laptop
		if owner == "redmi" {
			m = win
		}
		m.OKInput(measured, "finish", id, "done", "--result", "-")
	}
}
