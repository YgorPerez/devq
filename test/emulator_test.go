package test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func lanes(t *testing.T, m *devqtest.Machine, inventory fields) {
	t.Helper()
	data, err := json.Marshal(fields{"enabled": true, "emulators": inventory})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.Home(), "preflight.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSharedWaitOffersEachEligibleRequestOnce(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	eligible := fields{"requirements": fields{"accept_emulation": true, "hardware_independent": true}}
	closed := queue(t, m, eligible)
	m.OK("cancel", closed)
	physical := queue(t, m, nil)
	a := queue(t, m, eligible)
	b := queue(t, m, eligible)
	w.Now = w.Now.Add(10 * time.Minute)
	lanes(t, m, fields{"lab": fields{"device": "tcl", "available": true, "at": w.Now}})
	before := w.Head()
	r := m.Run("wait", closed, physical, a, b, a, "--limit", "1ms")
	refused(t, r, 13, "request "+a+": emulator offer lab", "request "+b+": emulator offer lab")
	if strings.Count(r.Stderr, "emulator offer") != 2 {
		t.Fatal(r.Stderr)
	}
	restart := m.Run("wait", b, a, "--events", "--limit", "1ms")
	refused(t, restart, 13)
	if strings.Contains(restart.Stderr, "emulator offer") || w.Head() != before {
		t.Fatal("restart repeated an offer or changed the queue", restart.Stderr)
	}
}

func TestEmulatorWait(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	id := queue(t, m, fields{"requirements": fields{"accept_emulation": true, "hardware_independent": true}})
	w.Now = w.Now.Add(10*time.Minute - time.Second)
	lanes(t, m, fields{"living-room": fields{"device": "tcl", "available": true, "at": w.Now}})
	before := m.OK("show", id, "--raw")
	if out := m.OK("explain", id); strings.Contains(out, "emulator") {
		t.Fatal(out)
	}
	w.Now = w.Now.Add(time.Second)
	contains(t, m.OK("explain", id), `"emulator"`, `"lane": "living-room"`, "10 minutes")
	if after := m.OK("show", id, "--raw"); after != before {
		t.Fatal(after)
	}
}

func TestEmulatorHumanUse(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	id := queue(t, m, fields{"second_device": "redmi", "requirements": fields{"accept_emulation": true, "hardware_independent": true}})
	lanes(t, m, fields{"phone": fields{"device": "redmi", "available": true, "at": w.Now}, "tv": fields{"device": "tcl", "available": true, "at": w.Now}})
	m.OK("guard", "off", "redmi")
	before := w.Head()
	contains(t, m.OK("list", "--json"), `"lane": "phone"`, "by hand")
	for i := 0; i < 2; i++ {
		res := m.Run("wait", id, "--limit", "1ms")
		refused(t, res, 13)
		if strings.Count(res.Stderr, "emulator offer") != 1-i {
			t.Fatal(res.Stderr)
		}
	}
	if w.Head() != before {
		t.Fatal("offer changed queue")
	}
	contains(t, m.OK("show", id), `"state": "waiting"`, `"lane": "phone"`)
}

func TestEmulatorCompatibility(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	evidence(t, m, fields{"tcl": fields{"at": w.Now, "automation": true}}, true)
	id := queue(t, m, fields{"requirements": fields{"accept_emulation": true, "hardware_independent": true, "automation": true}})
	m.OK("guard", "off", "tcl")
	lane := fields{"device": "tcl", "available": true, "at": w.Now, "automation": false}
	lanes(t, m, fields{"lab": lane})
	contains(t, m.OK("explain", id), "automation incompatible")
	lane["automation"] = true
	lane["at"] = w.Now.Add(-5 * time.Minute)
	lanes(t, m, fields{"lab": lane})
	contains(t, m.OK("explain", id), "stale")
	lane["at"] = w.Now
	lanes(t, m, fields{"lab": lane})
	contains(t, m.OK("explain", id), `"lane": "lab"`)
	lane["sound"] = true
	for _, req := range []fields{
		nil,
		{"accept_emulation": true, "hardware_independent": true, "sound": true},
		{"accept_emulation": false, "hardware_independent": true},
		{"accept_emulation": true},
		{"accept_emulation": true, "hardware_independent": true, "hardware": "physical"},
		{"accept_emulation": true, "hardware_independent": true, "hdmi": true},
		{"accept_emulation": true, "hardware_independent": true, "performance": true},
	} {
		f := fields{}
		if req != nil {
			f["requirements"] = req
		}
		if req["sound"] == true {
			evidence(t, m, fields{"tcl": fields{"at": w.Now, "sound": true}}, true)
		}
		n := queue(t, m, f)
		lanes(t, m, fields{"lab": lane})
		out := m.OK("show", n)
		contains(t, out, `"unavailable"`, `"state": "waiting"`)
		if strings.Contains(out, `"lane"`) {
			t.Fatal(out)
		}
	}
}

func TestEmulatorConnectionFailure(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	id := queue(t, m, fields{"device": "firestick2", "requirements": fields{"accept_emulation": true, "hardware_independent": true}})
	lanes(t, m, fields{"other": fields{"device": "tcl", "available": true, "at": w.Now}})
	contains(t, m.OK("explain", id), "no emulator configured for firestick2")
	lanes(t, m, fields{"stick": fields{"device": "firestick2", "available": true, "at": w.Now}})
	contains(t, m.OK("list"), "no configured address", "emulator offer stick")
	m.OK("cancel", id)
	if out := m.OK("explain", id); strings.Contains(out, "emulator") {
		t.Fatal(out)
	}
}

func TestObservedInputOffersUntilTouchExpires(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tv := w.Device("tcl")
	tv.Touched(time.Minute)
	win, other := w.Machine("WIN"), w.Machine("NOTE")
	win.SetUpWatch("", "tcl")
	evidence(t, win, nil, true)
	evidence(t, other, nil, true)
	id := queue(t, other, fields{"requirements": fields{"accept_emulation": true, "hardware_independent": true}})
	lanes(t, other, fields{"tv": fields{"device": "tcl", "available": true, "at": w.Now}})
	win.Watch()
	res := other.Run("wait", id, "--limit", "1ms")
	refused(t, res, 13)
	contains(t, res.Stderr, "emulator offer tv", "human input")
	w.SetClock(w.Now.Add(time.Minute))
	if out := other.OK("show", id); strings.Contains(out, `"lane": "tv"`) || strings.Contains(out, "human input") {
		t.Fatal("expired touch still advertised")
	}
}

func TestActiveCallOffersDespiteOldTouch(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	phone := w.Device("redmi")
	phone.Touched(20 * time.Minute)
	phone.Set("calls", "    mCallState=2\n")
	m := w.Machine("WIN")
	win := w.Machine("KEEPER")
	win.SetUpWatch("", "redmi")
	evidence(t, win, nil, true)
	evidence(t, m, nil, true)
	id := queue(t, m, fields{"device": "redmi", "requirements": fields{"accept_emulation": true, "hardware_independent": true}})
	lanes(t, m, fields{"phone": fields{"device": "redmi", "available": true, "at": w.Now}})
	win.Watch()
	res := m.Run("wait", id, "--limit", "1ms")
	refused(t, res, 13)
	contains(t, res.Stderr, "emulator offer phone")
	phone.Set("calls", "    mCallState=0\n")
	w.Pass(2 * time.Minute)
	if strings.Contains(m.OK("explain", id), `"lane": "phone"`) {
		t.Fatal("expired call still advertised")
	}
}
