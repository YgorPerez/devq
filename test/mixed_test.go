package test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func mixedConfig(t *testing.T, m *devqtest.Machine, device string, w *devqtest.World) {
	t.Helper()
	data, err := json.Marshal(fields{"enabled": true, "probe": devqtest.Probe(), "mixed_runner": devqtest.Probe(), "emulators": fields{"lab": fields{"device": device, "available": true, "at": w.Now}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.Home(), "preflight.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func mixedRequest(t *testing.T, m *devqtest.Machine, physical string) string {
	t.Helper()
	return queue(t, m, fields{"device": physical, "second_device": "tcl", "apps": []string{"com.example.app"}, "requirements": fields{"accept_emulation": true, "hardware_independent": true}})
}

func TestMixedReservation(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m, n := w.Machine("WIN"), w.Machine("NOTE")
	evidence(t, m, nil, true)
	id := mixedRequest(t, m, "redmi")
	other := mixedRequest(t, m, "firestick")
	m.OK("guard", "off", "tcl")
	refused(t, m.Run("next", "--device", "redmi", "--mixed", id), 1, "mixed_runner")
	mixedConfig(t, m, "tcl", w)
	evidence(t, n, nil, true)
	mixedConfig(t, n, "tcl", w)
	contains(t, m.OK("next", "--device", "redmi", "--mixed", id), `"lane": "lab"`, `"physical": "redmi"`)
	contains(t, n.OK("show", id), `"simulated": "tcl"`)
	if strings.Contains(m.OK("show", id, "--raw"), "\"lane\"") {
		t.Fatal("changed strict request schema")
	}
	refused(t, n.Run("next", "--device", "firestick", "--mixed", other), 1, "lab", "reserved")
	contains(t, n.OK("explain", other), "lab", "reserved")
	refused(t, n.Run("cancel", id), 1, "running")
	m.OK("pause", id, "--unstarted")
	m.OK("cancel", id)
	n.OK("next", "--device", "firestick", "--mixed", other)
}

func TestMixedCompletion(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("redmi")
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	id := mixedRequest(t, m, "redmi")
	m.OK("guard", "off", "tcl")
	mixedConfig(t, m, "tcl", w)
	m.OK("next", "--device", "redmi", "--mixed", id)
	result := `{"physical":{"ok":true},"simulated":{"ok":true}}`
	refused(t, m.RunInput(result, "finish", id, "done", "--result", "-"), 1, "mixed session")
	marker := filepath.Join(m.Home(), "lane")
	m.Env = append(m.Env, "FAKE_LANE="+marker, "FAKE_FACTS={}")
	m.OK("session", "open", id)
	m.OK("session", "begin", id)
	m.OK("session", "end", id)
	contains(t, m.OK("session", "close", "redmi"), `"simulated": "tcl"`, `"physical": "redmi"`)
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "start lab\nstop lab\n" {
		t.Fatal(string(data), err)
	}
	refused(t, m.RunInput("{}", "finish", id, "done", "--result", "-"), 1, "physical", "simulated")
	m.OKInput(result, "finish", id, "done", "--result", "-")
	contains(t, m.OK("show", id), `"state": "done"`, `"lane": "lab"`, `"simulated": {`, `"physical": {`)
}

func TestMixedFailedOpen(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("redmi")
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	id := mixedRequest(t, m, "redmi")
	m.OK("guard", "off", "tcl")
	mixedConfig(t, m, "tcl", w)
	m.OK("next", "--device", "redmi", "--mixed", id)
	m.Env = append(m.Env, "FAKE_FACTS={}", "FAKE_LANE="+filepath.Join(m.Home(), "lane"), "FAKE_WRONG_LANE=yes")
	refused(t, m.Run("session", "open", id), 1, "identity")
	contains(t, m.OK("show", id), `"state": "waiting"`)
	m.OK("cancel", id)
	queue(t, m, fields{"device": "redmi"})
	m.OK("next", "--device", "redmi")
}

func TestMixedDisconnect(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d := w.Device("redmi")
	m := w.Machine("WIN")
	evidence(t, m, nil, true)
	id := mixedRequest(t, m, "redmi")
	m.OK("guard", "off", "tcl")
	mixedConfig(t, m, "tcl", w)
	m.OK("next", "--device", "redmi", "--mixed", id)
	marker := filepath.Join(m.Home(), "lane")
	m.Env = append(m.Env, "FAKE_FACTS={}", "FAKE_LANE="+marker)
	m.OK("session", "open", id)
	m.OK("session", "begin", id)
	refused(t, m.Run("pause", id, "--unstarted"), 1, "close")
	d.Drop()
	d.Until("ended", func() bool { return strings.Contains(m.Run("session", "status", "redmi").Stdout, "ended_early") })
	contains(t, m.OK("session", "close", "redmi"), "dropped")
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "start lab\nstop lab\n" {
		t.Fatal(string(data), err)
	}
	refused(t, m.Run("session", "open", id), 1, "already started")
	refused(t, m.RunInput(`{"physical":{"ok":true},"simulated":{"ok":true}}`, "finish", id, "done", "--result", "-"), 1, "mixed session")
	refused(t, m.Run("pause", id, "--unstarted"), 1, "progress")
	m.OKInput(`{"completed":["setup"],"next":"measure"}`, "pause", id, "--progress", "-")
	d.Return()
	contains(t, m.OK("next", "--device", "redmi", "--mixed", id), "setup", "measure")
	refused(t, m.RunInput(`{"physical":{"ok":true},"simulated":{"ok":true}}`, "finish", id, "done", "--result", "-"), 1, "mixed session")
}

func TestMixedHardwareStaysPending(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	facts := fields{"at": w.Now, "sound": true}
	evidence(t, m, fields{"redmi": facts, "tcl": facts}, true)
	m.OK("guard", "off", "tcl")
	for _, flag := range []string{"hdmi", "performance", "sound", "accept_emulation", "hardware_independent"} {
		req := fields{"accept_emulation": true, "hardware_independent": true}
		req[flag] = req[flag] == nil
		id := queue(t, m, fields{"second_device": "redmi", "requirements": req})
		mixedConfig(t, m, "tcl", w)
		refused(t, m.Run("next", "--device", "redmi", "--mixed", id), 1, "requires")
		contains(t, m.OK("show", id), `"state": "waiting"`)
		evidence(t, m, fields{"redmi": facts, "tcl": facts}, true)
	}
}

func TestMalformedReadiness(t *testing.T) {
	for _, mode := range []string{"syntax", "trailing"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			w := devqtest.New(t)
			w.Device("redmi")
			m := w.Machine("WIN")
			evidence(t, m, nil, true)
			id := mixedRequest(t, m, "redmi")
			m.OK("guard", "off", "tcl")
			mixedConfig(t, m, "tcl", w)
			m.OK("next", "--device", "redmi", "--mixed", id)
			m.Env = append(m.Env, "FAKE_FACTS={}", "FAKE_LANE="+filepath.Join(m.Home(), "lane"), "FAKE_INVALID="+mode)
			res := m.Run("session", "open", id)
			refused(t, res, 1, "malformed")
			if strings.Contains(res.Stderr, "PRIVATE") {
				t.Fatal("leaked adapter output")
			}
		})
	}
}

func TestMonitorUnavailable(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl").Set("no-monitor", "1")
	m := w.Machine("WIN")
	id := queue(t, m, nil)
	m.OK("next", "--device", "tcl")
	refused(t, m.Run("session", "open", id, "--app", "com.example.app"), 1, "physical input monitor failed")
}
