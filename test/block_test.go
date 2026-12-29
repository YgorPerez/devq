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
	want(t, "overdue", fmt.Sprint(got["pause_due"]), "true")
	want(t, "released", fmt.Sprint(got["released"]), "[2]")
	want(t, "unstarted", fmt.Sprint(show(t, win, "2")["state"]), "waiting")
}

func TestUnbrokenMeasurementReleasesOnlyItsMates(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	prepare(t, w, fields{"minutes": 25, "unbroken": true}, fields{"minutes": 10})
	want(t, "batch", claim(t, m, "tcl"), "1 2")
	m.OK("stage", "1", "measurement")
	queue(t, m, alone("other", 5, nil))
	w.Now = w.Now.Add(29 * time.Minute)
	m.OK("renew", "1")
	want(t, "still reserved", fmt.Sprint(show(t, m, "2")["state"]), "running")
	w.Now = w.Now.Add(time.Minute)
	got := object(t, m.OK("renew", "1"))
	if got["pause_at"] != nil || got["pause_due"] != nil || fmt.Sprint(got["released"]) != "[2]" {
		t.Fatalf("unbroken renewal: %v", got)
	}
	refused(t, m.RunInput(partial, "pause", "1", "--progress", "-"), 1, "unbroken")
	m.OKInput(measured, "finish", "1", "done", "--result", "-")
	want(t, "returned to queue", claim(t, m, "tcl"), "2")
}

func TestFinishRechecksBeforeStartingAnotherRequest(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	prepare(t, w, fields{"minutes": 20}, fields{"minutes": 20})
	claim(t, m, "tcl")
	queue(t, m, alone("other", 5, urgency("urgent")))
	w.Now = w.Now.Add(30 * time.Minute)
	m.OKInput(measured, "finish", "1", "done", "--result", "-")
	want(t, "unstarted", fmt.Sprint(show(t, m, "2")["state"]), "waiting")
	want(t, "rank again", claim(t, m, "tcl"), "3")
}

func TestSeventyThreeMinuteReservationCheckpointsAndResumes(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	prepare(t, w, fields{"minutes": 90}, fields{"minutes": 35})
	want(t, "batch", claim(t, m, "tcl"), "1 2")
	w.Now = w.Now.Add(13 * time.Minute)
	m.OK("stage", "1", "measurement")
	w.Now = w.Now.Add(60 * time.Minute)
	aloneRenewal := object(t, m.OK("renew", "1"))
	if aloneRenewal["pause_at"] != nil || aloneRenewal["released"] != nil {
		t.Fatal(aloneRenewal)
	}
	want(t, "no contention", fmt.Sprint(show(t, m, "2")["state"]), "running")
	queue(t, m, alone("other", 5, urgency("urgent")))
	contains(t, m.OK("renew", "1"), `"pause_due": true`, "12:30:00Z")
	m.OKInput(partial, "pause", "1", "--progress", "-", "--left", "15")
	// Two requests reserved for 73 minutes each. Only one measured for an hour.
	contains(t, m.OK("metrics"), `"reserved_request_seconds": 8760`, `"measurement": 3600`)
	want(t, "competitor", serve(t, m, "tcl"), "3")
	contains(t, m.OK("next", "--device", "tcl"), "first_frame_ms", "812", `"left_minutes": 15`)
}

func TestRenewCannotRequeueAnotherActiveMeasurement(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	prepare(t, w, fields{"minutes": 25, "unbroken": true}, fields{"minutes": 15})
	claim(t, m, "tcl")
	m.OK("stage", "1", "measurement")
	refused(t, m.Run("stage", "2", "readiness"), 1, "request 1", "measurement")
	queue(t, m, alone("other", 5, nil))
	w.Now = w.Now.Add(30 * time.Minute)
	refused(t, m.Run("renew", "2"), 1, "request 1", "measurement")
	m.OK("guard", "off", "tcl", "--for", "2h")
	contains(t, m.OK("renew", "1"), `"pause_due": true`, "Owner")
	m.OKInput(partial, "pause", "1", "--progress", "-")
	want(t, "human interruption", fmt.Sprint(show(t, m, "1")["state"]), "paused")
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

func TestPairProtectedAtTenMinutes(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	prepare(t, w,
		alone("busy", 12, fields{"device": "redmi"}),
		alone("pair", 5, fields{"second_device": "redmi"}),
		alone("before", 5, nil),
		alone("after", 5, urgency("owner")),
	)
	want(t, "busy", claim(t, m, "redmi"), "1")
	w.Now = w.Now.Add(10*time.Minute - time.Second)
	want(t, "before threshold", serve(t, m, "tcl"), "4")
	w.Now = w.Now.Add(time.Second)
	refused(t, m.Run("next", "--device", "tcl"), 4, "held for request 2")
	m.OKInput(measured, "finish", "1", "done", "--result", "-")
	queue(t, m, alone("late", 5, urgency("owner")))
	want(t, "pair priority", claim(t, m, "tcl"), "2")
}

func TestPairBackfillEndsBeforeForecast(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	prepare(t, w,
		alone("busy", 6, fields{"device": "redmi", "passed": 2}),
		alone("pair", 5, fields{"second_device": "redmi", "passed": 2}),
		alone("too long", 6, nil),
		alone("cannot pause", 1, fields{"unbroken": true}),
		alone("fits", 5, nil),
		alone("fits", 5, nil),
	)
	want(t, "busy", claim(t, m, "redmi"), "1")
	refused(t, m.Run("next", "--device", "tcl"), 4, "held for request 2")
	evidence(t, m, nil, true)
	b := object(t, m.OK("next", "--device", "tcl"))
	want(t, "only safe backfill", ids(t, b), "5")
	refused(t, m.Run("rollback-check"), 1, "request 5", "backfill_for")
	want(t, "deadline", fmt.Sprint(b["pause_at"]), "2026-12-28T12:05:00Z")
	renewed := object(t, m.OK("renew", "5", "--minutes", "60"))
	want(t, "hard cap", fmt.Sprint(renewed["lease_until"]), "2026-12-28T12:05:00Z")
	w.Now = w.Now.Add(5 * time.Minute)
	m.OKInput(measured, "finish", "1", "done", "--result", "-")
	win := w.Machine("BUILD-PC")
	a := m.Start("", "next", "--device", "tcl")
	c := win.Start("", "next", "--device", "tcl")
	winners := 0
	for _, p := range []*devqtest.Process{a, c} {
		r := p.Wait()
		if r.Code == 0 {
			winners++
			want(t, "winner", ids(t, object(t, r.Stdout)), "2")
		} else {
			refused(t, r, 4)
		}
	}
	if winners != 1 {
		t.Fatalf("got %d pair claims", winners)
	}
	want(t, "expired backfill", fmt.Sprint(show(t, m, "5")["state"]), "paused")
}

func TestPairEarlyReleaseRestoresBackfillBeforeClaim(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d := w.Device("tcl")
	d.Set("settings/global/rate", "30")
	m, other := w.Machine("WIN"), w.Machine("BUILD-PC")
	evidence(t, m, nil, true)
	prepare(t, w,
		alone("busy", 10, fields{"device": "redmi", "passed": 2}),
		alone("pair", 5, fields{"second_device": "redmi", "passed": 2}),
		alone("short", 4, nil),
	)
	want(t, "busy", claim(t, other, "redmi"), "1")
	want(t, "backfill", claim(t, m, "tcl"), "3")
	m.OK("session", "open", "3", "--app", "com.example.finder")
	m.OK("session", "set", "tcl", "global", "rate", "50")
	other.OKInput(measured, "finish", "1", "done", "--result", "-")
	refused(t, other.Run("next", "--device", "tcl"), 4)
	if got := m.Run("renew", "3", "--minutes", "30"); got.Code == 0 {
		t.Error("renewed after peer finished")
	}
	want(t, "restored", d.Get("settings/global/rate"), "30")
	want(t, "pair", claim(t, other, "tcl"), "2")
	if got := m.Run("renew", "3"); got.Code == 0 {
		t.Error("late renewal reclaimed the device")
	}
}

func TestPairWaitRestartsAtPause(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	prepare(t, w, alone("pair", 40, fields{"second_device": "redmi"}), alone("single", 5, nil))
	want(t, "first", claim(t, m, "tcl"), "1")
	w.Now = w.Now.Add(30 * time.Minute)
	m.OKInput(partial, "pause", "1", "--progress", "-")
	refused(t, m.Run("rollback-check"), 1, "waiting_since")
	want(t, "waiting single", claim(t, m, "tcl"), "2")
}

func TestPairForecastChangeStopsSessionCommands(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d := w.Device("tcl")
	m, other := w.Machine("WIN"), w.Machine("BUILD-PC")
	evidence(t, m, nil, true)
	prepare(t, w,
		alone("busy", 10, fields{"device": "redmi", "passed": 2}),
		alone("pair", 5, fields{"second_device": "redmi", "passed": 2}),
		alone("short", 4, nil),
	)
	claim(t, other, "redmi")
	claim(t, m, "tcl")
	m.OK("session", "open", "3", "--app", "com.example.finder")
	other.OK("renew", "1", "--minutes", "60")
	refused(t, m.Run("session", "exec", "tcl", "--", "adb", "shell", "settings put global seen yes"), 1, "backfill")
	if d.Get("settings/global/seen") == "yes" {
		t.Fatal("command reached device after forecast changed")
	}
	refused(t, m.Run("next", "--device", "tcl"), 4, "held for request 2")
	m.OK("guard", "off", "redmi", "--for", "2h")
	want(t, "unavailable peer", serve(t, m, "tcl"), "3")
	m.OK("guard", "on", "redmi")
	other.OKInput(measured, "finish", "1", "done", "--result", "-")
	queue(t, m, alone("late", 5, urgency("owner")))
	want(t, "retained priority", claim(t, m, "tcl"), "2")
}

func TestBackfillPauseRestoresBeforeRelease(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d := w.Device("tcl")
	d.Set("settings/global/rate", "30")
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	prepare(t, w,
		alone("busy", 10, fields{"device": "redmi", "passed": 2}),
		alone("pair", 5, fields{"second_device": "redmi", "passed": 2}),
		alone("short", 4, nil),
	)
	claim(t, m, "redmi")
	claim(t, m, "tcl")
	m.OK("session", "open", "3", "--app", "com.example.finder")
	m.OK("session", "set", "tcl", "global", "rate", "50")
	m.OKInput(partial, "pause", "3", "--progress", "-")
	want(t, "restored", d.Get("settings/global/rate"), "30")
}

func TestBackfillDeadlinePersistsWhilePairStillWaits(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	prepare(t, w,
		alone("busy", 6, fields{"device": "redmi", "passed": 2}),
		alone("pair", 5, fields{"second_device": "redmi", "passed": 2}),
		alone("short", 5, nil),
	)
	claim(t, m, "redmi")
	claim(t, m, "tcl")
	w.Now = w.Now.Add(5 * time.Minute)
	refused(t, m.Run("next", "--device", "tcl"), 4, "held for request 2")
	want(t, "deadline", fmt.Sprint(show(t, m, "3")["state"]), "paused")
	refused(t, m.Run("renew", "3"), 1, "paused")
}

func TestLegacyPairPause(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	id := queue(t, m, fields{"second_device": "redmi"})
	claim(t, m, "tcl")
	m.OKInput(partial, "pause", id, "--progress", "-")
	raw := object(t, m.OK("show", id, "--raw"))
	if raw["waiting_since"] != nil || raw["state"] != "paused" {
		t.Fatal(raw)
	}
}
