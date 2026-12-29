// Package watch tests the watcher, which wakes the keepers, as a process that
// lives on while the test moves its clock.
package watch

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestMain(m *testing.M) { devqtest.Main(m) }

const measured = `{"first_frame_ms": 812}`

type fields map[string]any

// queue submits a request that shares its setup with no other.
func queue(t *testing.T, m *devqtest.Machine, with fields) string {
	t.Helper()
	f := fields{
		"device": "tcl", "requester": "test", "purpose": "test", "build": fields{"installed": true},
		"setup": fmt.Sprint(time.Now().UnixNano()), "steps": []string{"open it"}, "measure": []string{"time"}, "minutes": 10,
	}
	maps.Copy(f, with)
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(m.OKInput(string(data), "submit", "-"))
}

func object(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v in:\n%s", err, text)
	}
	return out
}

// claim does what a woken keeper does first, and returns the ids it got.
func claim(t *testing.T, m *devqtest.Machine, device string) string {
	t.Helper()
	var ids []string
	for _, r := range object(t, m.OK("next", "--device", device))["requests"].([]any) {
		ids = append(ids, fmt.Sprint(r.(map[string]any)["id"]))
	}
	return strings.Join(ids, " ")
}

func finish(m *devqtest.Machine, id string) {
	m.OKInput(measured, "finish", id, "done", "--result", "-")
}

func want[V comparable](t *testing.T, what string, got, wanted V) {
	t.Helper()
	if got != wanted {
		t.Errorf("%s: got %v, want %v", what, got, wanted)
	}
}

func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func refused(t *testing.T, r devqtest.Result, code int, wants ...string) {
	t.Helper()
	if r.Code != code {
		t.Errorf("exit %d, want %d\n%s%s", r.Code, code, r.Stdout, r.Stderr)
	}
	contains(t, r.Stderr, wants...)
}

func TestAKeeperIsWokenOncePerBatch(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win, note := w.Machine("WIN"), w.Machine("demo-note")
	win.SetUpWatch("", "tcl", "redmi")
	watcher := win.Watch()
	w.Passes(6 * time.Minute)
	want(t, "messages while the queue is empty", len(win.Messages()), 0)

	first := queue(t, note, nil)
	w.Pass(time.Minute)
	want(t, "wakes for the first request", win.Wakes("tcl"), 1)
	message := win.Messages()[0]
	contains(t, message.Message, "tcl", "playbook")
	contains(t, message.Base, "home-WIN-t3")
	second := queue(t, note, nil)
	w.Passes(4 * time.Minute) // the keeper is starting
	want(t, "wakes before it claims", win.Wakes("tcl"), 1)

	want(t, "batch", claim(t, win, "tcl"), first)
	w.Passes(4 * time.Minute)
	want(t, "wakes while it works", win.Wakes("tcl"), 1)
	finish(win, first)
	w.Pass(time.Minute)
	want(t, "wakes for the second batch", win.Wakes("tcl"), 2)
	want(t, "batch", claim(t, win, "tcl"), second)
	finish(win, second)
	w.Passes(4 * time.Minute)
	want(t, "wakes with an empty queue again", win.Wakes("tcl"), 2)
	want(t, "wakes of the other keeper", win.Wakes("redmi"), 0)
	want(t, "alerts", len(win.Alerts()), 0)
	contains(t, watcher.Said(), "keeper of tcl", "request "+first)
	if said := watcher.Said(); strings.Contains(said, "secret") {
		t.Errorf("the log shows a thread:\n%s", said)
	}
}

func TestSharedTVSkipsAnOccupiedStickAndWakesOnlyOneKeeper(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	w.Device("firestick").Touched(time.Second)
	win := w.Machine("WIN")
	win.SetUpWatch("", "tcl", "firestick")
	win.Watch()
	id := queue(t, w.Machine("demo-note"), fields{"device": "tv"})
	w.Pass(time.Minute)
	want(t, "wakes on occupied Stick", win.Wakes("firestick"), 0)
	want(t, "TCL wakes", win.Wakes("tcl"), 1)
	want(t, "winner", claim(t, win, "tcl"), id)
	finish(win, id)
}

func TestFirstStickCannotPowerOnTV(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("firestick")
	w.Device("tcl")
	win := w.Machine("WIN")
	win.SetUpWatch("", "firestick", "tcl")
	win.Watch()
	queue(t, win, fields{"device": "firestick"})
	queue(t, win, fields{"device": "tcl"})
	w.Pass(time.Minute)
	want(t, "first stick wakes", win.Wakes("firestick"), 1)
	want(t, "TCL wakes", win.Wakes("tcl"), 1)
	check := func(text string) {
		t.Helper()
		for _, rule := range []string{"Never power on the TV", "TV power commands", "wake, input or playback", "One Touch Play", "Stop if"} {
			if !strings.Contains(text, rule) {
				t.Errorf("missing first Stick instruction %q", rule)
			}
		}
	}
	for _, msg := range win.Messages() {
		if msg.Thread == win.Thread("firestick") {
			check(msg.Message)
		} else if strings.Contains(msg.Message, "One Touch Play") {
			t.Error("first Stick warning sent to another keeper")
		}
	}
	check(win.OK("help", "keeper"))
}

func TestThreeTVsCanWorkAtOnce(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	w.Device("firestick")
	w.DeviceAt("10.123.45.79:5555").Says("OTHERSTICK", "AFTSS")
	win := w.Machine("WIN")
	note := w.Machine("demo-note")
	win.SetUpWatch("", "firestick", "firestick2", "tcl")
	if err := os.WriteFile(filepath.Join(win.Home(), "devices.json"), []byte(`{"firestick2":{"ip":"10.123.45.79","serial":"OTHERSTICK","model":"AFTSS"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	win.Watch()
	queue(t, note, fields{"device": "tv"})
	w.Pass(time.Minute)
	want(t, "a single wake", len(win.Messages()), 1)
	queue(t, note, fields{"device": "firetv"})
	queue(t, note, fields{"device": "tv"})
	w.Pass(time.Minute)
	for _, name := range []string{"firestick", "firestick2", "tcl"} {
		want(t, name, win.Wakes(name), 1)
		claim(t, win, name)
	}
}
