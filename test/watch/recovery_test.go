package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFinishIgnoresCompetitionBlockedByAnIncident(t *testing.T) {
	t.Parallel()
	w, win, tv := one(t)
	w.Device("redmi")
	member := fields{"device": "redmi", "setup": "same", "minutes": 20}
	first, mate := queue(t, win, member), queue(t, win, member)
	want(t, "batch", claim(t, win, "redmi"), first+" "+mate)
	w.Now = w.Now.Add(30 * time.Minute)
	tv.Drop()
	queue(t, win, nil) // A TV-only request triggers the probe while the phone is busy.
	pair := queue(t, win, fields{"device": "redmi", "second_device": "tcl"})
	win.Watch()
	before := object(t, win.OK("explain", pair))
	want(t, "unreachable TV", before["failure"], any("route"))
	finish(win, first)
	want(t, "reservation retained", show(t, win, mate)["state"], any("running"))
	want(t, "same incident", object(t, win.OK("explain", pair))["incident"], before["incident"])
}

func TestWatcherDoesNotReplayLegacyADBErrors(t *testing.T) {
	t.Parallel()
	_, win, _ := one(t)
	// Before recovery incidents, the watcher saved raw adb errors in both
	// the device status and the text of pending or already sent alerts.
	state := `{"away":{"tcl":"PRIVATE-SERIAL"},"problems":{
		"away tcl":{"text":"PRIVATE-SERIAL","told":true},
		"look redmi":{"text":"PRIVATE-SERIAL"}}}`
	if err := os.WriteFile(filepath.Join(win.Home(), "watch-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	v := win.Watch()
	for _, text := range append(win.Alerts(), v.Said()) {
		if strings.Contains(text, "PRIVATE-SERIAL") {
			t.Error("watcher replayed a legacy adb error")
		}
	}
}

func TestFailedProbeKeepsSerialOutOfLogAndAlert(t *testing.T) {
	t.Parallel()
	w, win, tv := one(t)
	tv.Set("probe-error", "device 'PRIVATE-SERIAL' offline")
	queue(t, win, nil)
	v := win.Watch()
	w.Passes(36 * time.Minute)
	want(t, "alerts", len(win.Alerts()), 1)
	for _, text := range []string{v.Said(), win.Alerts()[0]} {
		if strings.Contains(text, "PRIVATE-SERIAL") {
			t.Error("diagnostic exposed the device serial")
		}
		contains(t, text, "stale_client")
	}
}

func TestConnectionRetriesSurviveRestart(t *testing.T) {
	t.Parallel()
	w, win, tv := one(t)
	tv.Drop()
	id := queue(t, win, nil)
	queue(t, win, nil)
	v := win.Watch()
	check := func(delay time.Duration) string {
		t.Helper()
		out := win.OK("explain", id)
		contains(t, out, `"failure": "route"`, `"last_check": "`+w.Now.Format(time.RFC3339), `"next_retry": "`+w.Now.Add(delay).Format(time.RFC3339), "restoration unverified")
		return out
	}
	first := check(time.Minute)
	calls := len(win.ADBCalls())
	v.Kill()
	v = win.Watch()
	want(t, "no early probe", len(win.ADBCalls()), calls)
	want(t, "same incident", win.OK("explain", id), first)
	delay := time.Minute
	for _, minutes := range []time.Duration{2, 4, 5, 5} {
		w.Pass(delay)
		delay = minutes * time.Minute
		out := check(delay)
		want(t, "incident across retries", object(t, out)["incident"], object(t, first)["incident"])
	}
	tv.Return()
	w.Pass(4 * time.Minute)
	want(t, "still waiting", win.Wakes("tcl"), 0)
	w.Pass(time.Minute)
	want(t, "one wake", win.Wakes("tcl"), 1)
	v.Kill()
	win.Watch()
	want(t, "pending wake", win.Wakes("tcl"), 1)
	contains(t, win.OK("metrics", "--events"), `"incidents": 1`, `"incident_repeats": 4`, `"recoveries": 1`, `"route": 1020`, `"reason": "reconnected"`)
	want(t, "first still queued", claim(t, win, "tcl"), id)
}

func TestWrongDeviceCannotBeWokenOrLocked(t *testing.T) {
	t.Parallel()
	w, win, tv := one(t)
	tv.Says("UNKNOWN", "Another TV")
	id := queue(t, win, nil)
	claim(t, win, "tcl")
	refused(t, win.Run("session", "open", id, "--app", "com.example.test"), 7, "identity")
	want(t, "no lock on the wrong device", tv.Get("owner"), "")
	win.OK("pause", id, "--unstarted")
	win.Watch()
	want(t, "wrong device", win.Wakes("tcl"), 0)
	contains(t, win.OK("explain", id), `"failure": "identity"`)
	tv.Says("EXPECTED", "Smart TV Pro")
	w.Pass(time.Minute)
	want(t, "right device", win.Wakes("tcl"), 1)
}

func TestConnectionFailureCategories(t *testing.T) {
	for reason, kind := range map[string]string{
		"device unauthorized":      "authorization",
		"device offline":           "stale_client",
		"cannot connect to daemon": "service",
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			_, win, tv := one(t)
			tv.Set("state-error", reason)
			id := queue(t, win, nil)
			win.Watch()
			contains(t, win.OK("explain", id), `"failure": "`+kind+`"`)
			want(t, "no wake", win.Wakes("tcl"), 0)
		})
	}
}

func TestStandbyCannotConfirmLeaseOnWrongDevice(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	tv := w.Device("tcl")
	primary := win.Watch()
	laptop.Watch()
	id := queue(t, win, fields{"minutes": 90, "unbroken": true})
	claim(t, win, "tcl")
	primary.Kill()
	tv.Says("OTHER", "Wrong")
	w.Passes(10 * time.Minute)
	want(t, "lease retained", show(t, laptop, id)["state"], any("running"))
	contains(t, laptop.OK("explain", id), `"failure": "identity"`, "lease", "restoration unverified")
	want(t, "no wake", laptop.Wakes("tcl"), 0)
	tv.Says("RIGHT", "Smart TV Pro")
	w.Pass(time.Minute)
	want(t, "after verified lock check", laptop.Wakes("tcl"), 1)
	want(t, "recovered request", claim(t, laptop, "tcl"), id)
}

func TestSameIncidentAfterPrimaryLoss(t *testing.T) {
	t.Parallel()
	w, win, laptop := two(t)
	w.Device("tcl").Drop()
	id := queue(t, win, nil)
	primary := win.Watch()
	laptop.Watch()
	before := object(t, win.OK("explain", id))["incident"]
	if before == nil {
		t.Fatal("missing incident")
	}
	primary.Kill()
	w.Passes(10 * time.Minute)
	want(t, "same incident on standby", object(t, laptop.OK("explain", id))["incident"], before)
	want(t, "still waiting", laptop.Wakes("tcl"), 0)
}
