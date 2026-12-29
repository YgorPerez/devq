package test

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// alone is a request that shares its setup with no other.
func alone(name string, minutes int, with fields) fields {
	f := fields{"purpose": name, "setup": name, "minutes": minutes}
	for k, v := range with {
		f[k] = v
	}
	return f
}

// prepare fills an empty queue with these requests, which get the ids 1, 2, 3
// as if submitted in this order.
func prepare(t *testing.T, w *devqtest.World, requests ...fields) {
	t.Helper()
	files := map[string]string{}
	for i, r := range requests {
		stored := fields{"format": 1, "urgency": "normal", "id": i + 1, "state": "waiting", "submitted_at": w.Now}
		maps.Copy(stored, r)
		files[fmt.Sprintf("requests/%d.json", i+1)] = valid(stored)
	}
	w.Prepare(files)
}

func urgency(u string) fields { return fields{"urgency": u, "urgency_reason": "reason of " + u} }

// claim runs next and returns the ids it gave, in order, as "1 3".
func claim(t *testing.T, m *devqtest.Machine, device string) string {
	t.Helper()
	return ids(t, object(t, m.OK("next", "--device", device)))
}

func ids(t *testing.T, batch map[string]any) string {
	t.Helper()
	requests, _ := batch["requests"].([]any)
	var out []string
	for _, r := range requests {
		out = append(out, fmt.Sprint(r.(map[string]any)["id"]))
	}
	return strings.Join(out, " ")
}

// serve claims the next batch of the device, finishes it and returns its ids.
func serve(t *testing.T, m *devqtest.Machine, device string) string {
	t.Helper()
	batch := claim(t, m, device)
	for _, id := range strings.Fields(batch) {
		m.OKInput(measured, "finish", id, "done", "--result", "-")
	}
	return batch
}

func want(t *testing.T, what, got, wanted string) {
	t.Helper()
	if got != wanted {
		t.Errorf("%s: got %q, want %q", what, got, wanted)
	}
}

func TestOwnerThenUrgentThenArrival(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		alone("a", 5, nil),
		alone("b", 5, urgency("urgent")),
		alone("c", 5, urgency("owner")),
	)
	if got := show(t, win, "3")["urgency_reason"]; got != "reason of owner" {
		t.Errorf("urgency_reason is %v", got)
	}
	for _, id := range []string{"3", "2", "1"} {
		want(t, "next", serve(t, win, "tcl"), id)
	}
}

func TestRequestsWithTheSameBuildAndSetupJoin(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	page := fields{"page": "https://example.com"}
	prepare(t, w,
		fields{"minutes": 5},
		alone("other setup", 5, nil),
		fields{"minutes": 5, "build": page},
		fields{"minutes": 5},
		fields{"minutes": 5, "device": "redmi"},
	)
	want(t, "same build and setup", serve(t, win, "tcl"), "1 4")
	want(t, "then", serve(t, win, "tcl"), "2")
	want(t, "then", serve(t, win, "tcl"), "3")
}

func TestABatchStaysInsideOneBlockWhileOthersWait(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		fields{"minutes": 15},
		fields{"minutes": 20},
		fields{"minutes": 10},
	)
	other := queue(t, win, alone("other", 5, nil))
	want(t, "with another waiting", serve(t, win, "tcl"), "1 3")
	win.OK("cancel", other)
	queue(t, win, fields{"minutes": 20})
	want(t, "with no other", serve(t, win, "tcl"), "2 5")
}

func TestARequestPassedOverTwiceGoesNext(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, alone("routine", 5, nil))
	owner := func() { queue(t, win, alone("mine", 5, urgency("owner"))) }
	owner()
	owner()
	want(t, "first pass", claim(t, win, "tcl"), "2 3")
	owner()
	for range 3 { // the calls change nothing while the batch runs
		refused(t, win.Run("next", "--device", "tcl"), 4)
	}
	win.OKInput(measured, "finish", "2", "done", "--result", "-")
	win.OKInput(measured, "finish", "3", "done", "--result", "-")
	want(t, "second pass", serve(t, win, "tcl"), "4")
	owner()
	want(t, "passed over twice", serve(t, win, "tcl"), "1")
	want(t, "then", serve(t, win, "tcl"), "5")
}

func TestNoJoinerPassesARequestThatWasPassedOverTwice(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		alone("x", 5, nil),
		alone("y", 5, nil),
	)
	for range 2 {
		id := queue(t, win, alone("mine", 5, urgency("owner")))
		want(t, "pass", serve(t, win, "tcl"), id)
	}
	queue(t, win, alone("x", 5, nil)) // 5 shares the setup of 1 and came after 2
	want(t, "the first of the two", serve(t, win, "tcl"), "1")
	want(t, "the second", serve(t, win, "tcl"), "2")
}

func TestSharedTVKeepsExactTargetsAndFireOSSeparate(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	for _, d := range []string{"firestick", "firetv", "tv", "tcl"} {
		queue(t, m, fields{"device": d})
	}
	want(t, "TCL batches compatible work", claim(t, m, "tcl"), "3 4")
	want(t, "second Fire Stick", claim(t, m, "firestick2"), "2")
	want(t, "first Fire Stick", claim(t, m, "firestick"), "1")
}

func TestPoolPauseKeepsTheHardware(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	id := queue(t, win, fields{"device": "tv"})
	want(t, "first block", claim(t, win, "tcl"), id)
	win.OKInput(partial, "pause", id, "--progress", "-", "--left", "5")
	refused(t, win.Run("next", "--device", "firestick"), 4, "no request")
	want(t, "resume", serve(t, win, "tcl"), id)
	contains(t, win.OK("list", "--all", "--device", "tv"), "tcl")
	refused(t, win.RunInput(valid(fields{"device": "tv", "second_device": "redmi"}), "submit", "-"), 2, "specific first device")
}
