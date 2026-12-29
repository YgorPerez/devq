package test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// Three machines, one of them with several devq at once on one local copy.
func machines(w *devqtest.World) []*devqtest.Machine {
	win := w.Machine("WIN")
	return []*devqtest.Machine{win, w.Machine("BUILD-PC"), win, w.Machine("demo-note"), win, win}
}

func TestConcurrentSubmitsLoseNothing(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	started := map[string]*devqtest.Process{}
	for i, m := range append(machines(w), machines(w)...) {
		purpose := fmt.Sprintf("test %d", i)
		started[purpose] = m.Start(valid(fields{"purpose": purpose}), "submit", "-")
	}
	ids := map[string]string{}
	for purpose, p := range started {
		r := p.Wait()
		if r.Code != 0 {
			t.Errorf("%s: exit %d\n%s", purpose, r.Code, r.Stderr)
			continue
		}
		id := strings.TrimSpace(r.Stdout)
		if other, taken := ids[id]; taken {
			t.Errorf("%s and %s both got id %s", purpose, other, id)
		}
		ids[id] = purpose
	}
	for id, purpose := range ids {
		if got := show(t, w.Machine("WIN"), id)["purpose"]; got != purpose {
			t.Errorf("request %s is %v, want %s", id, got, purpose)
		}
	}
	if n := w.Git("rev-list", "--count", "refs/heads/queue"); n != "12" {
		t.Errorf("%s commits, want one for each of the 12 writes", n)
	}
}

// Every caller has the same name and the same time, so nothing but the queue
// itself can tell them apart.
func TestConcurrentNextGivesARequestToOneKeeper(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	devices := []string{"tcl", "redmi"}
	for _, device := range devices {
		queue(t, win, fields{"device": device})
		queue(t, win, fields{"device": device})
	}
	started := map[string][]*devqtest.Process{}
	for range 5 {
		for _, device := range devices {
			started[device] = append(started[device], win.Start("", "next", "--device", device))
		}
	}
	for device, processes := range started {
		won := 0
		for _, p := range processes {
			switch r := p.Wait(); r.Code {
			case 0:
				won++
			case 4:
			default:
				t.Errorf("exit %d\n%s", r.Code, r.Stderr)
			}
		}
		if won != 1 {
			t.Errorf("%d keepers of %s got a request, want 1", won, device)
		}
	}
}

func TestSubmitAndNextAtOnce(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win, laptop := w.Machine("WIN"), w.Machine("BUILD-PC")
	queue(t, win, nil)
	var submits []*devqtest.Process
	claim := laptop.Start("", "next", "--device", "tcl")
	for range 4 {
		submits = append(submits, win.Start(valid(fields{"setup": "another"}), "submit", "-"))
	}
	if r := claim.Wait(); r.Code != 0 || ids(t, object(t, r.Stdout)) != "1" {
		t.Errorf("next: exit %d\n%s%s", r.Code, r.Stdout, r.Stderr)
	}
	for _, p := range submits {
		if r := p.Wait(); r.Code != 0 {
			t.Errorf("submit: exit %d\n%s", r.Code, r.Stderr)
		}
	}
	list := win.OK("list")
	if strings.Count(list, "waiting") != 4 || strings.Count(list, "running") != 1 {
		t.Errorf("list printed:\n%s", list)
	}
}

func TestAWriteWhoseAnswerIsLostHappensOnce(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	win.LoseNextPush()
	if id := queue(t, win, nil); id != "1" {
		t.Errorf("id %s", id)
	}
	if n := w.Git("rev-list", "--count", "refs/heads/queue"); n != "1" {
		t.Errorf("%s commits, want 1", n)
	}
}

func TestSharedTVHasOneWinnerAcrossMachines(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	ms := machines(w)
	queue(t, ms[0], fields{"device": "tv"})
	started := map[string]*devqtest.Process{}
	for i, name := range []string{"firestick", "firestick2", "tcl"} {
		started[name] = ms[i].Start("", "next", "--device", name)
	}
	won := 0
	for name, p := range started {
		r := p.Wait()
		if r.Code == 4 {
			continue
		}
		if r.Code != 0 {
			t.Fatal(r.Stderr)
		}
		won++
		got := show(t, ms[0], "1")
		if got["device"] != name || got["pool"] != "tv" {
			t.Fatalf("winner %s, got %v", name, got)
		}
	}
	if won != 1 {
		t.Fatalf("%d winners", won)
	}
}
