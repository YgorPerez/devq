package test

import (
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestWaitEvidence(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	id := queue(t, m, nil)
	w.Now = w.Now.Add(3 * time.Minute)
	for _, out := range []string{m.OK("list", "--json"), m.OK("show", id), m.OK("explain", id)} {
		contains(t, out, `"age_seconds": 180`, `"last_evidence": "2026-12-28T12:00:00Z"`, `"role": "keeper"`, `"reason": "by arrival"`, `"next_step"`, `"uncertainty"`)
	}
	contains(t, m.OK("list"), "3m0s", "keeper", "2026-12-28T12:00:00Z", "estimate")
	m.OK("next", "--device", "tcl")
	w.Now = w.Now.Add(time.Minute)
	m.OK("renew", id, "--minutes", "30")
	contains(t, m.OK("explain", id), "12:04:00Z")
	w.Now = w.Now.Add(time.Hour)
	contains(t, m.OK("explain", id), "lease expired", "recovery", "standby", `"failure": "lease"`, "restoration unverified")
}

func TestWaitMetrics(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	start := w.Now
	queue(t, m, alone("private-marker", 5, nil))
	queue(t, m, alone("other", 5, nil))
	queue(t, m, fields{"device": "redmi"})
	w.Now = start.Add(time.Minute)
	m.OK("next", "--device", "tcl")
	m.OK("stage", "1", "readiness")
	w.Now = start.Add(3 * time.Minute)
	m.OK("stage", "1", "measurement")
	contains(t, m.OK("explain", "1"), `"stage": "measurement"`, "12:03:00Z")
	w.Now = start.Add(4 * time.Minute)
	m.OK("stage", "1", "restoration", "--outcome", "verified")
	m.OK("finish", "1", "failed", "--reason", "private-marker")
	w.Now = start.Add(5 * time.Minute)
	m.OK("next", "--device", "tcl")
	m.OK("finish", "2", "returned", "--reason", "private-marker")
	out := w.Machine("NOTE").OK("metrics", "--events")
	if strings.Contains(out, "private-marker") || strings.Contains(out, "WIN") {
		t.Fatal(out)
	}
	targets := object(t, out)["targets"].(map[string]any)
	tv := targets["tcl"].(map[string]any)
	for key, want := range map[string]float64{"closed": 2, "failed": 1, "returned": 1, "open": 0, "missing_measurement": 1} {
		if tv[key] != want {
			t.Errorf("%s: %v", key, tv)
		}
	}
	if targets["redmi"].(map[string]any)["open"] != 1.0 {
		t.Fatal(targets)
	}
	check := func(key string, n, p50, p90 float64) {
		s := tv[key].(map[string]any)
		if s["samples"] != n || s["p50_seconds"] != p50 || s["p90_seconds"] != p90 {
			t.Errorf("%s: %v", key, s)
		}
	}
	check("first_claim", 2, 60, 300)
	check("first_measurement", 1, 180, 180)
	contains(t, out, `"readiness": 120`, `"measurement": 60`, `"restoration": "verified"`)
	w.Now = start.Add(30 * 24 * time.Hour)
	out = m.OK("metrics", "--events")
	if strings.Contains(out, "12:00:00Z") {
		t.Fatal(out)
	}
	contains(t, out, "12:01:00Z")
	w.Now = w.Now.Add(6 * time.Minute)
	contains(t, m.OK("metrics", "--events"), `"events": []`, `"open": 1`)
	contains(t, m.OK("show", "1"), "private-marker")
}

func TestHeldPairAndPausedMeasurement(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	prepare(t, w, alone("first", 5, fields{"device": "redmi", "passed": 2}), alone("pair", 5, fields{"second_device": "redmi", "passed": 2}))
	// Both have priority. The older request takes the phone first.
	m.OK("next", "--device", "redmi")
	contains(t, m.OK("explain", "2"), `"stage": "hold"`, "redmi")
	w.Now = w.Now.Add(2 * time.Minute)
	m.OKInput(measured, "finish", "1", "done", "--result", "-")
	m.OK("next", "--device", "tcl")
	refused(t, m.Run("stage", "2", "measurement", "--keeper", "other"), 1)
	m.OK("stage", "2", "measurement")
	w.Now = w.Now.Add(time.Minute)
	m.OKInput("{}", "pause", "2", "--progress", "-", "--left", "3")
	w.Now = w.Now.Add(time.Minute)
	contains(t, m.OK("explain", "2"), `"stage": "pause"`, "12:03:00Z")
	m.OK("next", "--device", "tcl")
	m.OK("stage", "2", "measurement")
	out := m.OK("metrics", "--events")
	contains(t, out, `"hold": 120`, `"pause": 60`, `"attempt": 2`)
	pair := object(t, out)["targets"].(map[string]any)["tcl+redmi"].(map[string]any)
	if pair["first_measurement"].(map[string]any)["samples"] != 1.0 {
		t.Fatal(pair)
	}
}

func TestInstallationMetrics(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	id := queue(t, m, nil)
	claim(t, m, "tcl")
	refused(t, m.Run("stage", id, "installation", "--outcome", "free-text"), 2)
	m.OK("stage", id, "installation", "--outcome", "mismatched")
	m.OK("stage", id, "installation", "--outcome", "mismatched")
	refused(t, m.Run("finish", id, "failed", "--reason", "x", "--return-class", "avoidable"), 2)
	m.OK("finish", id, "returned", "--reason", "private-marker", "--return-class", "avoidable")
	contains(t, m.OK("metrics"), `"classified_returns": 1`, `"avoidable_returns": 1`, `"installation_checks": 1`, `"mismatched_installations": 1`, `"missing_measurement": 1`)
}

func TestCompareMetricsAndPruneOnWrite(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	start := w.Now
	id := queue(t, m, nil)
	claim(t, m, "tcl")
	m.OK("finish", id, "returned", "--reason", "private-marker")
	w.Now = start.Add(7 * 24 * time.Hour)
	queue(t, m, nil)
	w.Now = w.Now.Add(time.Hour)
	refused(t, m.Run("metrics", "--compare-days", "16"), 2, "15")
	out := object(t, m.OK("metrics", "--compare-days", "7"))
	comparison := out["comparison"].(map[string]any)
	for period, want := range map[string]float64{"previous": 1, "current": 0} {
		tv := comparison[period].(map[string]any)["tcl"].(map[string]any)
		if tv["returned"] != want || tv["open"] != 1-want {
			t.Fatal(tv)
		}
	}
	w.Now = start.Add(30 * 24 * time.Hour)
	queue(t, m, nil)
	w.Now = w.Now.Add(-time.Second)
	if strings.Contains(m.OK("metrics", "--events"), "2026-12-28T12:00:00Z") {
		t.Fatal("expired events survived queue write")
	}
	contains(t, m.OK("show", id, "--raw"), "private-marker")
}
