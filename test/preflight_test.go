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

func TestValidateOffline(t *testing.T) {
	w := devqtest.New(t)
	m := w.Machine("WIN")
	app := apk(t, "1")
	path := save(t, "build.apk", app)
	r := m.RunInput(valid(runs(app)), "validate", "-", "--file", path)
	if r.Code != 0 {
		t.Fatal(r.Stderr)
	}
	contains(t, r.Stdout, sum(app), "version_code", "42", "signer_sha256", "unknown")
	m.Env = append(m.Env, "FAKE_UNSIGNED=1")
	refused(t, m.RunInput(valid(runs(app)), "validate", "-", "--file", path), 2, "signature", "apksigner")
	refused(t, m.RunInput(valid(runs(apk(t, "2"))), "validate", "-", "--file", path), 2, "apk_sha256")
	refused(t, m.RunInput(valid(fields{"steps": nil, "script": "test.sh"}), "validate", "-"), 2, "script", "--file")
	if strings.TrimSpace(w.Head()) != "" {
		t.Fatal("validation wrote to queue")
	}
}

func TestPinnedAPK(t *testing.T) {
	w := devqtest.New(t)
	m := w.Machine("WIN")
	app := apk(t, "1")
	path := save(t, "build.apk", app)
	f := runs(app)
	pins := fields{"package": "com.example.app", "version_code": 42, "signer_sha256": strings.Repeat("a", 64)}
	f["requirements"] = pins
	run := func() devqtest.Result { return m.RunInput(valid(f), "validate", "-", "--file", path) }
	if r := run(); r.Code != 0 {
		t.Fatal(r.Stderr)
	}
	evidence(t, m, fields{"tcl": fields{"at": w.Now, "apps": fields{"com.example.app": fields{"installed": true, "version_code": 43, "signer_sha256": pins["signer_sha256"]}}}}, false)
	refused(t, run(), 2, "downgrade", "compatible build")
	pins["version_code"] = 43
	refused(t, run(), 2, "version_code", "42")
	pins["version_code"] = 42
	pins["signer_sha256"] = strings.Repeat("b", 64)
	refused(t, run(), 2, "signer_sha256", "signature")
}

func evidence(t *testing.T, m *devqtest.Machine, devices fields, enabled bool) {
	t.Helper()
	if err := os.MkdirAll(m.Home(), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(fields{"probe": devqtest.Probe(), "enabled": enabled, "devices": devices})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.Home(), "preflight.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPlanTargets(t *testing.T) {
	w := devqtest.New(t)
	m := w.Machine("WIN")
	facts := fields{"at": w.Now, "profile": true, "pairing": true, "endpoint": true, "sound": true, "automation": true, "credentials": true}
	evidence(t, m, fields{"firestick": facts, "firestick2": fields{"at": "2026-12-28T11:00:00Z", "profile": false}}, false)
	req := fields{"device": "tv", "requirements": fields{"profile": true, "pairing": true, "endpoint": true, "sound": true, "automation": true, "credentials": true, "hardware": "firetv"}}
	var plan map[string]struct {
		Status string
		Checks map[string]string
	}
	if err := json.Unmarshal([]byte(m.OKInput(valid(req), "plan", "-", "--json")), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan) != 3 || plan["firestick"].Status != "compatible" || plan["firestick2"].Checks["profile"] != "stale" || plan["tcl"].Checks["hardware"] != "incompatible" || plan["tcl"].Checks["sound"] != "unknown" {
		t.Fatal(plan)
	}
	req["device"] = "redmi"
	refused(t, m.RunInput(valid(req), "validate", "-"), 2, "hardware")
	contains(t, m.OK("capabilities", "--json"), "redmi", "firestick2", "stale", "unknown", "automation")
	if w.Head() != "" {
		t.Fatal("planning changed queue")
	}
}

func TestKeeperRechecksBeforeSetup(t *testing.T) {
	w := devqtest.New(t)
	w.Device("tcl")
	m := w.Machine("WIN")
	req := valid(fields{"apps": []string{"com.example.app"}, "requirements": fields{"profile": true}})
	refused(t, m.RunInput(req, "submit", "-"), 2, "upgraded keepers")
	facts := fields{"tcl": fields{"at": w.Now, "profile": true}}
	evidence(t, m, facts, true)
	id := strings.TrimSpace(m.OKInput(req, "submit", "-"))
	evidence(t, m, fields{}, true)
	refused(t, m.Run("next", "--device", "tcl"), 4, "profile unknown")
	evidence(t, m, facts, true)
	m.OK("next", "--device", "tcl")
	m.Env = append(m.Env, `FAKE_FACTS={"profile":true,"at":"2026-12-28T11:59:59Z"}`)
	refused(t, m.Run("session", "open", id), 1, "predates", "lock")
	m.Env = append(m.Env, `FAKE_FACTS={"profile":false}`)
	refused(t, m.Run("session", "open", id), 1, "profile incompatible")
	m.Env = append(m.Env, `FAKE_FACTS={"profile":true}`)
	m.OK("session", "open", id)
	m.OK("session", "close", "tcl")
}

func TestWatcherSkipsIncompatiblePoolMember(t *testing.T) {
	w := devqtest.New(t)
	w.Device("tcl")
	m := w.Machine("WIN")
	m.SetUpWatch("", "tcl")
	m.Watch()
	evidence(t, m, nil, true)
	m.OKInput(valid(fields{"device": "tv", "requirements": fields{"hardware": "firetv"}}), "submit", "-")
	w.Pass(time.Minute)
	if m.Wakes("tcl") != 0 {
		t.Fatal("TCL keeper woken for Fire TV requirement")
	}
}

func TestPairNeedsReciprocalEvidence(t *testing.T) {
	w := devqtest.New(t)
	m := w.Machine("WIN")
	req := valid(fields{"device": "tcl", "second_device": "redmi", "requirements": fields{"pairing": true}})
	devices := fields{"tcl": fields{"at": w.Now, "pairing": true, "peer": "redmi"}, "redmi": fields{"at": w.Now, "pairing": true, "peer": "firestick"}}
	evidence(t, m, devices, true)
	refused(t, m.RunInput(req, "submit", "-"), 2, "redmi pairing incompatible")
	devices["redmi"] = fields{"at": w.Now.Add(-5 * time.Minute), "pairing": true, "peer": "tcl"}
	evidence(t, m, devices, true)
	refused(t, m.RunInput(req, "submit", "-"), 2, "redmi pairing stale")
	if w.Head() != "" {
		t.Fatal("an incompatible pair reached the queue")
	}
}

func TestHumanInputDuringPreflight(t *testing.T) {
	w := devqtest.New(t)
	d := w.Device("tcl")
	m := w.Machine("WIN")
	w.Device("redmi")
	d.Open("com.example.tv/.Input")
	m.OK("grant", "tcl", "busy", "--actor", "agent-5")
	evidence(t, m, fields{"redmi": fields{"at": w.Now, "profile": true}, "tcl": fields{"at": w.Now, "profile": true}}, true)
	id := strings.TrimSpace(m.OKInput(valid(fields{"second_device": "redmi", "apps": []string{"com.example.app"}, "requirements": fields{"profile": true}}), "submit", "-"))
	m.OK("next", "--device", "tcl")
	w.SetClock(w.Now.Add(time.Minute))
	m.Env = append(m.Env, `FAKE_FACTS={"profile":true}`, "FAKE_REMOTE_PRESS="+d.Path("physical"))
	refused(t, m.Run("session", "open", id), 5, "human input")
	if calls := strings.Fields(d.Get("physical.calls")); len(calls) != 1 {
		t.Fatalf("probes after takeover: %v", calls)
	}
	if d.Get("human") == "" {
		t.Error("takeover during preflight did not revoke the earlier grant")
	}
}

func TestPairRefusesLogout(t *testing.T) {
	w := devqtest.New(t)
	m := w.Machine("WIN")
	req := valid(fields{"second_device": "redmi", "requirements": fields{"pairing": true}})
	phone := fields{"at": w.Now, "pairing": true, "peer": "tcl", "dedicated": true, "preserves_data": false}
	evidence(t, m, fields{"redmi": phone, "tcl": fields{"at": w.Now, "pairing": true, "peer": "redmi", "dedicated": true, "preserves_data": true}}, true)
	refused(t, m.RunInput(req, "submit", "-"), 2, "redmi preserves_data incompatible", "logout", "keeper")
	phone["preserves_data"] = true
	delete(phone, "dedicated")
	evidence(t, m, fields{"redmi": phone}, true)
	refused(t, m.RunInput(req, "submit", "-"), 2, "redmi dedicated unknown")
	if w.Head() != "" {
		t.Fatal("unsafe pairing reached the queue")
	}
}

func TestKeeperPair(t *testing.T) {
	w := devqtest.New(t)
	tv, phone := w.Device("tcl"), w.Device("redmi")
	m := w.Machine("WIN")
	req := fields{"second_device": "redmi", "apps": []string{"com.example.app"}}
	id := strings.TrimSpace(m.OKInput(valid(req), "submit", "-"))
	m.OK("next", "--device", "tcl")
	phone.Set("downloads", "present")
	tv.Set("permanent", "present")
	dir := t.TempDir()
	m.Env = append(m.Env, "FAKE_PAIR_DIR="+dir, "DEVQ_PEER_SERIAL=injected", "DEVQ_PEER_PORT=1234", "FAKE_EXPECT_PEER="+filepath.Base(string(phone.Folder)))
	write := func(path string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	setup := fields{"enabled": true, "probe": devqtest.Probe()}
	config := filepath.Join(m.Home(), "preflight.json")
	write(config, setup)
	facts := fields{"dedicated": true, "pairing": false, "preserves_data": true, "credentials": true, "profile": true, "endpoint": true}
	write(filepath.Join(dir, "tcl"), facts)
	facts["preserves_data"] = false
	write(filepath.Join(dir, "redmi"), facts)
	m.OK("session", "open", id)
	pair := []string{"session", "pair", "tcl", "redmi"}
	refused(t, m.Run(pair...), 1, "pair_setup")
	setup["pair_setup"] = devqtest.Probe()
	write(config, setup)
	refused(t, m.Run(pair...), 1, "redmi", "logout")
	if _, err := os.Stat(filepath.Join(dir, "paired")); !os.IsNotExist(err) {
		t.Fatal("unsafe setup", err)
	}
	facts["preserves_data"] = true
	write(filepath.Join(dir, "redmi"), facts)
	result := m.Run(pair...)
	report := m.OK("session", "close", "tcl")
	output := result.Stdout + result.Stderr + report
	for _, private := range []string{"injected", strings.ReplaceAll(filepath.Base(string(phone.Folder)), "_", ":"), strings.ReplaceAll(filepath.Base(string(tv.Folder)), "_", ":")} {
		if strings.Contains(output, private) {
			t.Fatal("pairing exposed a device identifier")
		}
	}
	if result.Code != 0 {
		t.Fatal("keeper setup failed", result.Code)
	}
	contains(t, report, "dedicated pairing", "redmi")
	m.OKInput(measured, "finish", id, "done", "--result", "-")
	req["requirements"] = fields{"pairing": true}
	evidence(t, m, fields{"tcl": fields{"at": w.Now, "dedicated": true, "preserves_data": true, "pairing": true, "peer": "redmi"}, "redmi": fields{"at": w.Now, "dedicated": true, "preserves_data": true, "pairing": true, "peer": "tcl"}}, true)
	id = strings.TrimSpace(m.OKInput(valid(req), "submit", "-"))
	m.OK("next", "--device", "tcl")
	m.OK("session", "open", id)
	for _, name := range []string{"redmi", "tcl"} {
		refused(t, m.Run("session", "clear", name, "com.example.app"), 1, "permanent", "downloads", "pairing")
	}
	m.OK(pair...)
	m.OK("session", "close", "redmi")
	if phone.Get("downloads") != "present" || tv.Get("permanent") != "present" {
		t.Fatal("cleanup erased protected data")
	}
	for _, d := range []string{tv.Get("ran"), phone.Get("ran")} {
		if strings.Contains(d, "pm clear") || strings.Contains(d, "logout") {
			t.Fatal("destroyed personal data")
		}
	}
}

func TestRollbackReadiness(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	queue(t, m, nil)
	m.OK("rollback-check")
	evidence(t, m, nil, true)
	id := queue(t, m, fields{"requirements": fields{"hardware": "tv"}})
	m.OK("cancel", id)
	head := w.Head()
	refused(t, m.Run("rollback-check"), 1, "request 2", "requirements", "compatible recovery build")
	if w.Head() != head {
		t.Fatal("rollback check changed the queue")
	}
	contains(t, m.OK("show", id, "--raw"), "requirements", "cancelled")
}
