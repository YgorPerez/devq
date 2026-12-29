package session

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestExplicitPersistenceSurvivesClose(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	opened(t, m)
	m.OK("session", "set", "tcl", "global", "display_mode", "2", "--persist")
	m.OK("session", "did", "tcl", "network administration", "--persist")
	m.OK("session", "set", "tcl", "global", "temporary", "1")
	ends(t, m.Run("session", "close", "tcl"), 0, "persistent", "network administration", "global display_mode")
	if d.Get("settings/global/display_mode") != "2" || d.Get("settings/global/temporary") != "" {
		t.Error("wrong settings after close")
	}
}

func TestSharedCleanupRequiresIdleAndNotice(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	id := opened(t, m)
	m.SetUpWatch("", "tcl")
	clear := []string{"session", "clear", "tcl", finder, "--shared", "--notify", "dev-a", "--notify", "dev-b"}
	ends(t, m.Run("session", "clear", "tcl", "com.example.personal"), 1, "test app")
	m.OK("session", "begin", id)
	ends(t, m.Run(clear...), 1, "active")
	m.OK("session", "end", id)
	restore := m.RefuseThread("dev-a", "offline")
	ends(t, m.Run(clear...), 1, "offline")
	restore()
	if strings.Contains(d.Get("ran"), "pm clear") {
		t.Fatal("cleared before notice")
	}
	m.OK(clear...)
	if m.Wakes("tcl") != 0 || !strings.Contains(d.Get("ran"), "pm clear "+finder) {
		t.Fatal("missing cleanup")
	}
	seen := map[string]bool{}
	for _, msg := range m.Messages() {
		seen[msg.Thread] = true
	}
	if !seen["dev-a"] || !seen["dev-b"] {
		t.Fatal("missing notice")
	}
}

func TestCloseReportsWhatItCouldNotPutBack(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	win.PutAgentDevice("0.9.1")
	tcl.Set("settings/global/scale", "it's 1.0")
	opened(t, win)
	win.OK("session", "set", "tcl", "global", "scale", "0")
	win.OK("session", "set", "tcl", "global", "scale", "-1")
	win.OK("session", "set", "tcl", "system", "new", "1")
	win.OK("session", "set", "tcl", "secure", "sticky", "1")
	win.OK("session", "clear", "tcl", finder)
	tcl.Set("protected", finder)
	win.OK("session", "did", "tcl", "the screen size", "--undo", "wm size reset")
	win.OK("session", "exec", "tcl", "--", "agent-device", "open", finder)
	if tcl.Get("settings/global/scale") != "-1" {
		t.Error("the setting did not change")
	}
	tcl.Set("stuck", "sticky")
	tcl.Set("settings/secure/sticky", "1")
	tcl.Set("settings/secure/default_input_method", "com.callstack.agentdevice.imehelper/.Service")
	tcl.Set("ps", tcl.Get("ps")+" 5001 shell    uiautomator\n 5002 shell    immortal helper\n 5003 u0_a9    com.example.other\n")
	tcl.Open(finder + "/.Main")

	report := win.OK("session", "close", "tcl")
	for _, text := range []string{"the screen size", "the data of " + finder, "no way back", "5002, immortal helper", "the keyboard"} {
		if !strings.Contains(report, text) {
			t.Errorf("no %q in %s", text, report)
		}
	}
	if n := strings.Count(report, "global scale, was"); n != 1 || strings.Contains(report, "was 0") {
		t.Errorf("the setting changed twice is there %d times in %s", n, report)
	}
	if !strings.Contains(report, "Cannot force stop protected package") {
		t.Errorf("no word of the app that would not stop in %s", report)
	}
	for _, text := range []string{"5001", "5003", "ActivityManagerService.java"} {
		if strings.Contains(report, text) {
			t.Errorf("%q is in %s", text, report)
		}
	}
	for name, want := range map[string]string{
		"settings/global/scale": "it's 1.0", "settings/system/new": "", "settings/secure/default_input_method": "com.example.keyboard/.Service",
	} {
		if got := tcl.Get(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	if ran := tcl.Get("ran"); !strings.Contains(ran, "wm size reset") || strings.Contains(ran, "kill 5003") {
		t.Errorf("it ran %s", ran)
	}
	if strings.Contains(tcl.Get("ps"), "5001") {
		t.Error("something of the test still runs")
	}
	if node := win.NodeCalls(); !strings.Contains(node[len(node)-1], `"stop"`) {
		t.Errorf("the daemon was not stopped: %v", node)
	}
}

func TestASettingThatStaysIsReported(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	tcl.Set("settings/global/rate", "60")
	opened(t, win)
	win.OK("session", "set", "tcl", "global", "rate", "50")
	tcl.Set("stuck", "rate")
	lost := object(t, win.OK("session", "close", "tcl"))["not_put_back"].([]any)
	if len(lost) != 1 || lost[0].(map[string]any)["why"] != "it is 50" {
		t.Errorf("not put back: %v", lost)
	}
}

func TestTheSessionEndsWithTheLease(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	id := opened(t, win) // for 10 minutes
	win.OK("session", "begin", id)
	win.OK("session", "set", "tcl", "global", "rate", "50")
	w.SetClock(w.Now.Add(10 * time.Minute))
	tcl.Until("closed", func() bool { return strings.Contains(win.Run("session", "status", "tcl").Stdout, "ended_early") })
	ends(t, win.Run("session", "exec", "tcl", "--", "adb", "shell", "ls"), 1, "the keeper's lease ended")
	ends(t, win.Run("session", "end", id), spoiled, "the keeper's lease ended")
	if tcl.Get("settings/global/rate") != "" {
		t.Error("the setting was not put back")
	}
	ends(t, win.Run("session", "close", "tcl"), 0, `"ended_early": "the keeper's lease ended"`, "global rate")
	ends(t, win.Run("session", "close", "tcl"), 1, "no session")
	// The device is free.
	win.OK("renew", id)
	win.OK("session", "open", id)
}

func TestRenewKeepsTheSession(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := w.Machine("WIN")
	id := opened(t, win) // for 10 minutes
	win.OK("renew", id, "--minutes", "30")
	w.SetClock(w.Now.Add(29 * time.Minute))
	win.OK("session", "exec", "tcl", "--", "adb", "shell", "ls")
	w.SetClock(w.Now.Add(time.Minute))
	ends(t, win.Run("session", "exec", "tcl", "--", "adb", "shell", "ls"), 1, "the keeper's lease ended")
}

func TestADroppedConnectionEndsTheSession(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	id := opened(t, win)
	win.OK("session", "set", "tcl", "global", "rate", "50")
	win.OK("session", "clear", "tcl", finder)
	win.OK("session", "begin", id)
	tcl.Drop()
	tcl.Until("ended", func() bool { return strings.Contains(win.Run("session", "status", "tcl").Stdout, "ended_early") })
	ends(t, win.Run("session", "end", id), spoiled, "the connection to tcl dropped")
	ends(t, win.Run("session", "close", "tcl"), 0, "not confirmed", "no way back")
	// The device put itself back.
	tcl.Until("put back", func() bool { return tcl.Get("settings/global/rate") == "" })
}

func TestAKilledSessionFreesTheDevice(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	id := opened(t, win)
	win.OK("session", "set", "tcl", "global", "rate", "50")
	tcl.Open(finder + "/.Main")
	holder, err := os.FindProcess(int(object(t, win.OK("session", "status", "tcl"))["pid"].(float64)))
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Kill(); err != nil {
		t.Fatal(err)
	}
	tcl.Until("free", func() bool { return tcl.Get("owner") == "" && tcl.Get("undo") == "" })
	if tcl.Get("settings/global/rate") != "" || strings.Contains(tcl.Get("window"), finder) {
		t.Error("the device did not put itself back")
	}
	ends(t, win.Run("session", "set", "tcl", "global", "rate", "50"), 1, "its process is gone")
	win.OK("session", "open", id)
}

// A force-stopped Cast receiver stays away until somebody starts it or the TV
// restarts, and nobody can cast until then.
func TestTheDevicesOwnServicesAreNeverStopped(t *testing.T) {
	t.Parallel()
	const cast = "com.google.android.apps.mediashell"
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	win.OK("session", "open", claimed(t, win), "--app", cast)
	if strings.Contains(tcl.Get("undo"), cast) {
		t.Error("the device would stop it after a drop")
	}
	win.OK("session", "close", "tcl")
	if ran := tcl.Get("ran"); strings.Contains(ran, "force-stop "+cast) || !strings.Contains(ran, "force-stop "+finder) {
		t.Errorf("it ran %s", ran)
	}
}

func TestStickServicesSurviveCleanup(t *testing.T) {
	for _, name := range []string{"firestick", "firestick2", "tcl", "redmi"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var d *devqtest.Device
			var win *devqtest.Machine
			if name == "firestick2" {
				d, win = secondStick(t)
			} else {
				w := devqtest.New(t)
				d = w.Device(name)
				win = w.Machine("WIN")
			}
			id := claimed(t, win, `device="`+name+`"`)
			apps := []string{"com.termux", "com.termux.boot", "com.tailscale.ipn", "com.spocky.projengmenu", "com.termux.extra"}
			args := []string{"session", "open", id}
			for _, app := range apps {
				args = append(args, "--app", app)
			}
			win.OK(args...)
			undo := d.Get("undo")
			if name == "firestick" || name == "firestick2" {
				ends(t, win.Run("session", "clear", name, "com.termux"), 1, "disposable test app")
			}
			win.OK("session", "close", name)
			for _, app := range apps {
				stick := name == "firestick" || name == "firestick2"
				keep := stick && (app == "com.termux" || app == "com.termux.boot" || app == "com.spocky.projengmenu")
				if app == "com.tailscale.ipn" {
					keep = name == "firestick"
				}
				for _, log := range []string{undo, d.Get("ran")} {
					stopped := strings.Contains("\n"+log+"\n", "\nam force-stop "+app+"\n")
					if stopped == keep {
						t.Errorf("cleanup for %s (keep=%t): %q", app, keep, log)
					}
				}
			}
		})
	}
}
