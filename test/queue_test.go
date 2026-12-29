package test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// queue submits a request and returns its id.
func queue(t *testing.T, m *devqtest.Machine, with fields) string {
	t.Helper()
	return strings.TrimSpace(m.OKInput(valid(with), "submit", "-"))
}

// object reads one JSON object a command printed.
func object(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v in:\n%s", err, text)
	}
	return out
}

func show(t *testing.T, m *devqtest.Machine, id string) map[string]any {
	t.Helper()
	return object(t, m.OK("show", id))
}

func TestSubmittedRequestIsSeenFromAnotherMachine(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win, note := w.Machine("WIN"), w.Machine("demo-note")
	first := queue(t, win, fields{"purpose": "ação & <first>"})
	second := queue(t, note, fields{"device": "redmi", "follows": 1, "urgency": "urgent", "urgency_reason": "app is down"})
	if first != "1" || second != "2" {
		t.Fatalf("ids %q and %q, want 1 and 2", first, second)
	}

	got := show(t, note, first)
	for field, want := range map[string]any{
		"format": 1.0, "id": 1.0, "device": "tcl", "purpose": "ação & <first>", "urgency": "normal",
		"state": "waiting", "submitted_at": "2026-12-28T12:00:00Z", "minutes": 15.0,
	} {
		if got[field] != want {
			t.Errorf("%s is %v, want %v", field, got[field], want)
		}
	}
	list := win.OK("list")
	contains(t, list, "ação & <first>", "redmi", "waiting", "urgent", "filmes, ticket 12, first server")
	if one := win.OK("list", "--device", "redmi"); strings.Contains(one, "tcl") || !strings.Contains(one, "redmi") {
		t.Errorf("list --device redmi printed:\n%s", one)
	}
	if calls := append(win.ADBCalls(), note.ADBCalls()...); len(calls) > 0 {
		t.Errorf("adb was called: %v", calls)
	}
}

func TestSubmitReadsAFileAsPowerShellWritesIt(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	path := filepath.Join(t.TempDir(), "request.json")
	if err := os.WriteFile(path, []byte("\ufeff"+valid(nil)+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if id := w.Machine("WIN").OK("submit", path); strings.TrimSpace(id) != "1" {
		t.Errorf("id %q", id)
	}
	refused(t, w.Machine("WIN").Run("submit", path+".absent"), 1, "request.json.absent")
}

func TestSubmitRefusesToFollowAnUnknownRequest(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	refused(t, w.Machine("WIN").RunInput(valid(fields{"follows": 7}), "submit", "-"), 2, "follows", "7")
	if w.Head() != "" {
		t.Error("a refused request reached the queue")
	}
}

func TestListOfAnEmptyQueue(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	contains(t, w.Machine("WIN").OK("list"), "empty")
	if got := strings.TrimSpace(w.Machine("WIN").OK("list", "--json")); got != "[]" {
		t.Errorf("list --json printed %q", got)
	}
	refused(t, w.Machine("WIN").Run("list", "--device", "toaster"), 2, "toaster", "tcl")
}

func TestListKeepsEachRequestOnOneLine(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, fields{"purpose": "one\ntwo\x1b[31m"})
	if out := win.OK("list"); strings.Count(out, "\n") != 2 || strings.Contains(out, "\x1b") {
		t.Errorf("list printed %q", out)
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	id := queue(t, win, nil)
	win.OK("cancel", id, "--reason", "wrong build")
	got := show(t, win, id)
	if got["state"] != "cancelled" || got["reason"] != "wrong build" {
		t.Errorf("state %v, reason %v", got["state"], got["reason"])
	}
	refused(t, win.Run("cancel", id), 1, "1", "cancelled")
	if out := win.OK("list"); strings.Contains(out, "cancelled") {
		t.Errorf("list shows a closed request:\n%s", out)
	}
	contains(t, win.OK("list", "--all"), "cancelled")
}

func TestCommandsSayWhichRequestIsUnknown(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	refused(t, win.Run("show", "9"), 1, "no request 9")
	refused(t, win.Run("cancel", "9"), 1, "no request 9")
	refused(t, win.Run("show", "x"), 2, `"x"`)
	refused(t, win.Run("show"), 2, "missing", "id")
	refused(t, win.Run("dance"), 2, "dance", "submit")
}

func TestAnUnreadableRequestIsReportedAndDoesNotStopTheQueue(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	queue(t, win, nil)
	w.Commit("requests/2.json", `{"format": 2, "id": 2}`)
	if id := queue(t, win, nil); id != "3" {
		t.Errorf("id %s, want 3: 2 is taken", id)
	}
	r := win.Run("list")
	if r.Code != 0 {
		t.Errorf("exit %d", r.Code)
	}
	contains(t, r.Stderr, "requests/2.json", "format 2")
	refused(t, win.Run("show", "2"), 1, "requests/2.json", "format 2")
}
