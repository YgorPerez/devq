package test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// listed returns the ids of list in order, and the line of each.
func listed(t *testing.T, m *devqtest.Machine, args ...string) (string, map[string]string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(m.OK(append([]string{"list"}, args...)...)), "\n")
	var order []string
	byID := map[string]string{}
	for _, line := range lines[1:] {
		id := strings.Fields(line)[0]
		order = append(order, id)
		byID[id] = regexp.MustCompile(` +`).ReplaceAllString(line, " ")
	}
	return strings.Join(order, " "), byID
}

func TestListShowsTheOrderAndWhy(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		alone("now", 5, nil),
		alone("whole", 60, fields{"unbroken": true}),
		alone("a", 5, nil),
		alone("b", 5, nil),
		alone("b", 5, nil),
		alone("c", 5, nil),
	)
	want(t, "running", claim(t, win, "tcl"), "1")
	queue(t, win, alone("fix", 5, fields{"urgency": "urgent", "urgency_reason": "app\nis down"}))
	queue(t, win, alone("cast", 5, fields{"second_device": "redmi"}))

	order, line := listed(t, win)
	want(t, "list", order, "1 7 3 2 4 5 6 8")
	for id, wants := range map[string][]string{
		"1": {"running - ", "with tcl keeper on WIN"},
		"7": {"waiting 1 ", "urgent: app is down"},
		"3": {"waiting 2 ", "by arrival"},
		"2": {"waiting 3 ", "unbroken", "two others pass"},
		"4": {"waiting 4 ", "by arrival"},
		"5": {"waiting 5 ", "joins request 4", "same build and setup"},
		"8": {"waiting 7 ", "tcl+redmi", "redmi and tcl at once"},
	} {
		contains(t, line[id], wants...)
	}

	var entries []map[string]any
	if err := json.Unmarshal([]byte(win.OK("list", "--json")), &entries); err != nil {
		t.Fatal(err)
	}
	if entries[1]["id"] != 7.0 || entries[1]["place"] != 1.0 || entries[1]["why"] != "urgent: app is down" {
		t.Errorf("list --json starts with %v", entries[:2])
	}

	// What next then gives is what list said.
	win.OKInput(measured, "finish", "1", "done", "--result", "-")
	var served []string
	for range 6 {
		served = append(served, serve(t, win, "tcl"))
	}
	want(t, "served", strings.Join(served, " "), "7 3 2 4 5 6 8")
}

func TestListPlacesAPausedRequest(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		alone("long", 90, nil),
		alone("short 0", 5, nil),
		alone("short 1", 5, nil),
		alone("short 2", 5, nil),
	)
	win.OK("next", "--device", "tcl")
	order, _ := listed(t, win)
	want(t, "in its block", order, "1 2 3 4")
	w.Now = w.Now.Add(30 * time.Minute)
	win.OKInput(partial, "pause", "1", "--progress", "-")
	order, line := listed(t, win)
	want(t, "after its block", order, "2 3 1 4")
	contains(t, line["1"], "paused 3 ", "two others pass")
	serve(t, win, "tcl")
	_, line = listed(t, win)
	contains(t, line["1"], "passed over once")
	serve(t, win, "tcl")
	order, line = listed(t, win)
	want(t, "after two passes", order, "1 4")
	contains(t, line["1"], "passed over twice")
	win.OK("cancel", "4")
	order, _ = listed(t, win, "--all")
	want(t, "closed ones last", order, "1 2 3 4")
}

func TestListOfOneDeviceKeepsThePlaces(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	prepare(t, w,
		alone("a", 5, nil),
		alone("b", 5, fields{"device": "redmi"}),
		alone("cast", 5, fields{"device": "redmi", "second_device": "tcl"}),
	)
	order, line := listed(t, win, "--device", "redmi")
	want(t, "redmi", order, "2 3")
	contains(t, line["2"], "waiting 1 ")
	contains(t, line["3"], "waiting 2 ")
}

func TestForecastSkipsUnconfiguredSecondStick(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	queue(t, m, fields{"device": "firestick", "setup": "busy"})
	claim(t, m, "firestick")
	queue(t, m, fields{"device": "tv"})
	queue(t, m, fields{"device": "firestick2"})
	contains(t, m.OK("list", "--device", "tv"), "estimated on tcl")
	contains(t, m.OK("list", "--device", "firestick2"), "no configured address")
}
