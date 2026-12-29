package test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

const measured = `{"verdict": "pass", "first_frame_ms": [812, 798]}`

func TestNextClaimsTheOldestRequestOfTheDevice(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, fields{"device": "redmi"})
	queue(t, win, fields{"minutes": 20})
	queue(t, win, fields{"setup": "another"})

	want(t, "claimed", ids(t, object(t, win.OK("next", "--device", "tcl", "--keeper", "tcl thread"))), "2")
	if s := show(t, win, "2")["state"]; s != "running" {
		t.Errorf("request 2 is %v", s)
	}
	run, _ := show(t, win, "2")["run"].(map[string]any)
	for field, want := range map[string]any{
		"machine": "WIN", "keeper": "tcl thread",
		"started_at": "2026-12-28T12:00:00Z", "lease_until": "2026-12-28T12:20:00Z",
	} {
		if run[field] != want {
			t.Errorf("run.%s is %v, want %v", field, run[field], want)
		}
	}
	if s := show(t, win, "3")["state"]; s != "waiting" {
		t.Errorf("request 3 is %v", s)
	}
}

func TestNextGivesNothingWhenNothingCanRun(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	refused(t, win.Run("next", "--device", "tcl"), 4, "no request", "tcl")
	refused(t, win.Run("next"), 2, "--device")
	refused(t, win.Run("next", "--device", "toaster"), 2, "toaster")

	queue(t, win, nil)
	queue(t, win, nil)
	win.OK("next", "--device", "tcl")
	head := w.Head()
	refused(t, w.Machine("BUILD-PC").Run("next", "--device", "tcl"), 4, "request 1", "running", "WIN")
	if w.Head() != head {
		t.Error("the queue changed")
	}
}

func TestATwoDeviceRequestNeedsBothDevicesFree(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, fields{"device": "redmi"})
	queue(t, win, fields{"second_device": "redmi"})
	win.OK("next", "--device", "redmi")
	refused(t, win.Run("next", "--device", "tcl"), 4, "request 1", "redmi")
	win.OKInput(measured, "finish", "1", "done", "--result", "-")
	win.OK("next", "--device", "tcl")
	queue(t, win, fields{"device": "redmi"})
	refused(t, win.Run("next", "--device", "redmi"), 4, "request 2")
}

func TestFinish(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		outcome string
		args    []string
		reason  any
		result  bool
	}{
		{"done", []string{"--result", "-"}, nil, true},
		{"failed", []string{"--reason", "black screen", "--result", "-"}, "black screen", true},
		{"returned", []string{"--reason", "the page needs a login"}, "the page needs a login", false},
	} {
		t.Run(c.outcome, func(t *testing.T) {
			t.Parallel()
			w := devqtest.New(t)
			win := w.Machine("WIN")
			id := queue(t, win, nil)
			win.OK("next", "--device", "tcl")
			w.Now = w.Now.Add(12 * time.Minute)
			win.OKInput(measured, append([]string{"finish", id, c.outcome}, c.args...)...)
			got := show(t, win, id)
			if got["state"] != c.outcome || got["reason"] != c.reason || got["closed_at"] != "2026-12-28T12:12:00Z" {
				t.Errorf("state %v, reason %v, closed_at %v", got["state"], got["reason"], got["closed_at"])
			}
			result, _ := got["result"].(map[string]any)
			if (result["verdict"] == "pass") != c.result {
				t.Errorf("result %v", got["result"])
			}
			refused(t, win.Run("finish", id, "failed", "--reason", "again"), 1, "already "+c.outcome)
		})
	}
}

func TestFinishRefusals(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	id := queue(t, win, nil)
	refused(t, win.RunInput(measured, "finish", id, "done", "--result", "-"), 1, "request 1 is waiting")
	win.OK("next", "--device", "tcl")
	head := w.Head()
	refused(t, win.Run("cancel", id), 1, "running", "WIN", "cannot be cancelled")
	refused(t, win.Run("finish", id, "great"), 2, `"great"`, "done, failed, returned")
	refused(t, win.Run("finish", id), 2, "missing")
	refused(t, win.Run("finish", id, "failed"), 2, "--reason")
	refused(t, win.Run("finish", id, "returned", "--reason", " "), 2, "--reason")
	refused(t, win.Run("finish", id, "done"), 2, "--result")
	refused(t, win.RunInput(`[1]`, "finish", id, "done", "--result", "-"), 2, "JSON object")
	refused(t, win.RunInput(`{"a": 1`, "finish", id, "done", "--result", "-"), 2, "JSON object")
	refused(t, win.Run("finish", "8", "failed", "--reason", "x"), 1, "no request 8")
	refused(t, w.Machine("BUILD-PC").Run("finish", id, "failed", "--reason", "x"), 1, "WIN")
	if w.Head() != head {
		t.Error("a refused command changed the queue")
	}
	path := filepath.Join(t.TempDir(), "result.json")
	if err := os.WriteFile(path, []byte(measured), 0o600); err != nil {
		t.Fatal(err)
	}
	win.OK("finish", id, "done", "--result", path)
}

func TestWaitEndsWithTheResult(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win, note := w.Machine("WIN"), w.Machine("demo-note")
	id := queue(t, note, nil)
	wait := note.Start("", "wait", id, "--every", "50ms")
	win.OK("next", "--device", "tcl")
	win.OKInput(measured, "finish", id, "done", "--result", "-")
	r := wait.Wait()
	if r.Code != 0 {
		t.Fatalf("exit %d\n%s", r.Code, r.Stderr)
	}
	got := object(t, r.Stdout)
	result, _ := got["result"].(map[string]any)
	if got["id"] != 1.0 || got["state"] != "done" || result["verdict"] != "pass" {
		t.Errorf("wait printed:\n%s", r.Stdout)
	}
}

func TestWaitHasOneExitCodePerOutcome(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	for i, c := range []struct {
		state string
		code  int
	}{{"failed", 10}, {"returned", 11}, {"cancelled", 12}} {
		id := queue(t, win, nil)
		if id != strconv.Itoa(i+1) {
			t.Fatalf("id %s", id)
		}
		if c.state == "cancelled" {
			win.OK("cancel", id, "--reason", "because")
		} else {
			win.OK("next", "--device", "tcl")
			win.OK("finish", id, c.state, "--reason", "because")
		}
		r := win.Run("wait", id)
		refused(t, r, c.code, c.state, "because")
		if got := object(t, r.Stdout); got["state"] != c.state || got["reason"] != "because" {
			t.Errorf("wait printed:\n%s", r.Stdout)
		}
	}
}

func TestWaitStopsAtItsTimeLimit(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	id := queue(t, win, nil)
	r := win.Run("wait", id, "--every", "20ms", "--limit", "200ms")
	refused(t, r, 13, "still waiting")
	if r.Stdout != "" {
		t.Errorf("printed %q", r.Stdout)
	}
	refused(t, win.Run("wait", "5"), 1, "no request 5")
	refused(t, win.Run("wait", id, "--every", "0s"), 2, "--every")
}

func TestAnOutageChangesNothingAndSaysSo(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, nil)
	queue(t, win, nil)
	win.OK("next", "--device", "tcl")
	head := w.Head()
	restore := w.TakeDown()
	for _, args := range [][]string{
		{"submit", "-"}, {"list"}, {"show", "1"}, {"cancel", "2"}, {"next", "--device", "tcl"},
		{"finish", "1", "failed", "--reason", "x"}, {"wait", "1"},
	} {
		r := win.RunInput(valid(nil), args...)
		refused(t, r, 3, "devq "+args[0], "cannot reach the queue", "nothing was changed")
		if r.Stdout != "" {
			t.Errorf("%v printed %q", args, r.Stdout)
		}
	}
	restore()
	if w.Head() != head {
		t.Error("the queue changed")
	}
	if id := queue(t, win, nil); id != "3" {
		t.Errorf("id %s after the outage, want 3", id)
	}
}

func TestWaitOutlastsAnOutage(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	id := queue(t, win, nil)
	note := w.Machine("demo-note")
	note.WatchGit()
	wait := note.Start("", "wait", id, "--every", "20ms")
	looks := func() int { return strings.Count(strings.Join(note.GitCalls(), "\n"), "ls-remote") }
	until := func(n int) {
		t.Helper()
		for start := time.Now(); looks() < n; time.Sleep(10 * time.Millisecond) {
			if time.Since(start) > 30*time.Second {
				t.Fatal("wait stopped looking at the queue")
			}
		}
	}
	until(2) // it has read the queue once
	restore := w.TakeDown()
	until(looks() + 4)
	restore()
	win.OK("cancel", id)
	r := wait.Wait()
	refused(t, r, 12, "cannot reach the queue", "again")
	if n := strings.Count(r.Stderr, "cannot reach the queue"); n > 3 {
		t.Errorf("reported the outage %d times", n)
	}
}

func TestARefusedPushIsReported(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, nil)
	head := w.Head()
	hook := "#!/bin/sh\necho 'the branch is protected' >&2\nexit 1\n"
	if err := os.MkdirAll(filepath.Join(w.Remote, "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Remote, "hooks", "pre-receive"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	refused(t, win.RunInput(valid(nil), "submit", "-"), 1, "refused", "nothing was changed", "the branch is protected")
	if w.Head() != head {
		t.Error("the queue changed")
	}
}
