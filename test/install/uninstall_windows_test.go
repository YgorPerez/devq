package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestUninstallCanBeRepeatedWhenTaskSchedulerCannotStart(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()

	// Fail before the fake can log a call. Replace only this machine's link.
	tool := filepath.Join(win.User(), "tools", "schtasks.exe")
	original := bytesOf(t, tool)
	w.PutProgram(tool, []byte("invalid executable"))
	r := win.RunProgram("", win.Installed(), "uninstall")
	says(t, r, 1, "schtasks")
	if strings.Contains(r.Stdout, "watcher: removed") || !exists(filepath.Join(win.Home(), "devq-watch.xml")) {
		t.Fatalf("uninstall forgot the task after %q: %v", r.Stdout, win.ServiceCalls())
	}

	w.PutProgram(tool, []byte(original))
	says(t, win.RunProgram("", win.Installed(), "uninstall"), 0, "watcher: removed")
	if _, err := os.Stat(win.Home() + "-service.log.xml"); !os.IsNotExist(err) {
		t.Fatalf("expected the scheduled task to be gone, stat returned %v", err)
	}
}

func TestUninstallFinishesWhenTheTaskIsAlreadyGone(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()
	if err := os.Remove(win.Home() + "-service.log.xml"); err != nil {
		t.Fatal(err)
	}
	says(t, win.RunProgram("", win.Installed(), "uninstall"), 0, "original adb is back")
}

func TestUninstallFindsTheTaskAfterAFailedQuery(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()
	win.Env = append(win.Env, "FAKE_SCHTASKS_QUERY_FAILS=Access is denied")
	says(t, win.RunProgram("", win.Installed(), "uninstall"), 0, "watcher: removed")
	if _, err := os.Stat(win.Home() + "-service.log.xml"); !os.IsNotExist(err) {
		t.Fatalf("expected the scheduled task to be gone, stat returned %v", err)
	}
}
