// Package session tests the keeper's session on a fake device.
package session

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestMain(m *testing.M) { devqtest.Main(m) }

const finder = "com.example.finder"

// The exit codes of the commands under test.
const (
	inUse   = 5
	held    = 6
	offline = 7
	spoiled = 8
)

// claimed queues a request with these fields besides the usual ones, and claims it.
func claimed(t *testing.T, m *devqtest.Machine, fields ...string) string {
	t.Helper()
	request := map[string]any{
		"device": "tcl", "requester": "test", "purpose": "test", "build": map[string]any{"installed": true},
		"setup": "s", "steps": []string{"open it"}, "measure": []string{"time"}, "minutes": 10, "apps": []string{finder},
	}
	for _, field := range fields {
		name, value, _ := strings.Cut(field, "=")
		var v any
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			t.Fatal(err)
		}
		request[name] = v
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(m.OKInput(string(data), "submit", "-"))
	keeper := request["device"].(string)
	if request["second_device"] == "tcl" {
		keeper = "tcl"
	}
	m.OK("next", "--device", keeper)
	return id
}

// opened is a session for a new request on the TCL.
func opened(t *testing.T, m *devqtest.Machine, fields ...string) string {
	t.Helper()
	id := claimed(t, m, fields...)
	m.OK("session", "open", id)
	return id
}

func object(t *testing.T, text string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("%v in %q", err, text)
	}
	return v
}

// ends checks the exit code and that the output, both streams, holds each text.
func ends(t *testing.T, r devqtest.Result, code int, texts ...string) {
	t.Helper()
	if r.Code != code {
		t.Errorf("exit %d, want %d\n%s%s", r.Code, code, r.Stdout, r.Stderr)
	}
	for _, text := range texts {
		if !strings.Contains(r.Stdout+r.Stderr, text) {
			t.Errorf("no %q in\n%s%s", text, r.Stdout, r.Stderr)
		}
	}
}

func TestASessionHoldsTheDeviceUntilItCloses(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl := w.Device("tcl")
	win, lt := w.Machine("WIN"), w.Machine("BUILD-PC")
	id := opened(t, win)

	// Later commands work inside it.
	if got := win.OK("session", "exec", "tcl", "--", "adb", "shell", "settings put global seen yes"); got != "" {
		t.Errorf("adb says %q", got)
	}
	if tcl.Get("settings/global/seen") != "yes" {
		t.Error("the command did not reach the device")
	}
	ends(t, win.Run("session", "open", id), held, "tcl", "already open")

	// The other machine believes that it holds a request: only the lock is left.
	other := claimed(t, lt, `device="redmi"`)
	path := "requests/" + other + ".json"
	w.Commit(path, strings.ReplaceAll(w.Git("show", "queue:"+path), `"redmi"`, `"tcl"`))
	ends(t, lt.Run("session", "open", other, "--keeper", "redmi keeper"), held, "tcl keeper on WIN")

	win.OK("session", "close", "tcl")
	ends(t, win.Run("session", "exec", "tcl", "--", "adb", "shell", "ls"), 1, "no session")
	lt.OK("session", "open", other, "--keeper", "redmi keeper")
}

// calls returns the adb calls of the machine that hold the text.
func calls(m *devqtest.Machine, text string) []string {
	return slices.DeleteFunc(m.ADBCalls(), func(c string) bool { return !strings.Contains(c, text) })
}
