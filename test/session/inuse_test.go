package session

import (
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

const movie = "  package=com.example.films\n    state=PlaybackState {state=PLAYING(3), position=1}\n"

func TestInUseSaysWhy(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		device func(d *devqtest.Device)
		code   int
		why    string
	}{
		"home screen":              {func(d *devqtest.Device) {}, 0, "home screen"},
		"screen off":               {func(d *devqtest.Device) { d.Open("com.example.films/.Main"); d.Sleep() }, 0, "screen is off"},
		"app in front":             {func(d *devqtest.Device) { d.Open("com.example.films/.Main") }, inUse, "com.example.films is in front"},
		"touched just now":         {func(d *devqtest.Device) { d.Touched(20 * time.Second) }, inUse, "touched it 20 seconds ago"},
		"app left idle":            {func(d *devqtest.Device) { d.Open("com.example.films/.Main"); d.Touched(45 * time.Minute) }, 0, "45 minutes"},
		"HDMI is not idle so soon": {func(d *devqtest.Device) { d.Open("com.example.tv/.Input"); d.Touched(45 * time.Minute) }, inUse, "TV or HDMI"},
		"nor for ever":             {func(d *devqtest.Device) { d.Open("com.example.tv/.Input"); d.Touched(5 * time.Hour) }, 0, "300 minutes"},
		"a film for hours": {func(d *devqtest.Device) {
			d.Touched(9 * time.Hour)
			d.Set("media", d.Get("media")+movie)
			d.Set("audio", "  players:\n  ID:15 u/pid:10123/4567 state:started\n")
			d.Set("packages", "package:com.example.films uid:10123\n")
		}, inUse, "com.example.films plays sound"},
		"music with the screen off": {func(d *devqtest.Device) {
			d.Sleep()
			d.Set("media", d.Get("media")+strings.Replace(movie, "PLAYING(3)", "3", 1))
		}, inUse, "com.example.films"},
		"the home screen's own preview": {func(d *devqtest.Device) {
			d.Set("media", d.Get("media")+strings.ReplaceAll(movie, "com.example.films", "com.example.launcher"))
			d.Set("audio", "  players:\n  ID:15 u/pid:10050/4567 state:started\n")
			d.Set("packages", "package:com.example.launcher uid:10050\n")
		}, 0, "home screen"},
		"a preview somebody just chose": {func(d *devqtest.Device) {
			d.Touched(20 * time.Second)
			d.Set("audio", "  players:\n  ID:15 u/pid:10050/4567 state:started\n")
			d.Set("packages", "package:com.example.launcher uid:10050\n")
		}, inUse, "touched it 20 seconds ago"},
		"music behind a preview": {func(d *devqtest.Device) {
			d.Set("audio", "  players:\n  ID:15 u/pid:10050/4567 state:started\n  ID:16 u/pid:10123/4568 state:started\n")
			d.Set("packages", "package:com.example.launcher uid:10050\npackage:com.example.films uid:10123\n")
		}, inUse, "com.example.films plays sound"},
		"paused": {func(d *devqtest.Device) {
			d.Set("media", d.Get("media")+strings.Replace(movie, "PLAYING(3)", "PAUSED(2)", 1))
		}, 0, "home screen"},
		"a paused film is somebody": {func(d *devqtest.Device) {
			d.Open("com.example.films/.Main")
			d.Set("media", d.Get("media")+strings.Replace(movie, "PLAYING(3)", "PAUSED(2)", 1))
			d.Touched(3 * time.Hour)
		}, inUse, "com.example.films is in front with something paused"},
		"but not for ever": {func(d *devqtest.Device) {
			d.Open("com.example.films/.Main")
			d.Set("media", d.Get("media")+strings.Replace(movie, "PLAYING(3)", "PAUSED(2)", 1))
			d.Touched(5 * time.Hour)
		}, 0, "300 minutes"},
		"phone call":        {func(d *devqtest.Device) { d.Sleep(); d.Set("calls", "    mCallState=2\n") }, inUse, "phone call"},
		"unreadable screen": {func(d *devqtest.Device) { d.Set("power", "Permission Denial") }, inUse, `"unclear": true`},
		"unreadable front":  {func(d *devqtest.Device) { d.Set("window", "") }, inUse, `"unclear": true`},
		"front only in the activity list": {func(d *devqtest.Device) {
			d.Set("window", "  mCurrentFocus=null\n")
			d.Set("activity", "    topResumedActivity=ActivityRecord{1 u0 com.example.films/.Main t9}\n")
		}, inUse, "com.example.films is in front"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := devqtest.New(t)
			c.device(w.Device("tcl"))
			ends(t, w.Machine("WIN").Run("in-use", "tcl"), c.code, c.why)
		})
	}
}

func TestInUseLeavesARunningRequestAlone(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := w.Machine("WIN")
	claimed(t, win)
	ends(t, w.Machine("BUILD-PC").Run("in-use", "tcl"), held, "request 1 runs on tcl", "WIN")
	if calls := w.Machine("BUILD-PC").ADBCalls(); len(calls) > 0 {
		t.Errorf("adb was called: %v", calls)
	}
}

func TestADeviceThatIsAway(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl").Drop()
	win := w.Machine("WIN")
	ends(t, win.Run("in-use", "tcl"), offline, "tcl cannot be reached")
	ends(t, win.Run("session", "open", claimed(t, win)), offline, "tcl cannot be reached")
}

func TestASessionDoesNotStartOnAPerson(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl := w.Device("tcl")
	tcl.Open("com.example.films/.Main")
	win := w.Machine("WIN")
	id := claimed(t, win)
	ends(t, win.Run("session", "open", id), inUse, "com.example.films is in front")
	if ran := tcl.Get("ran"); ran != "" {
		t.Errorf("it ran on the device: %s", ran)
	}
	// It let go, and the last test's own touch is not a person's.
	tcl.Open("com.example.launcher/.Home")
	win.OK("session", "open", id)
	win.OK("session", "close", "tcl")
	tcl.Touched(5 * time.Second)
	win.OK("session", "open", id)
}

func TestARefusedSessionLeavesNoTrace(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	tcl.Set("undo", "settings put global rate 60\n") // the device restarted in the middle of a session
	tcl.Touched(20 * time.Second)
	id := claimed(t, win)
	for range 2 { // the person is not taken for the session that was refused
		ends(t, win.Run("session", "open", id), inUse, "somebody touched it")
	}
	if tcl.Get("settings/global/rate") != "" {
		t.Error("a setting changed under a person's hands")
	}
	tcl.Touched(10 * time.Minute)
	ends(t, win.Run("session", "open", id), 0, "tcl: the last session left changes behind; they are put back now")
	if tcl.Get("settings/global/rate") != "60" {
		t.Error("the earlier session was not put back")
	}
	win.OK("session", "close", "tcl")
	if out := win.OK("session", "open", id); strings.Contains(out, "left changes behind") {
		t.Errorf("nothing was left, but it says %s", out)
	}
}

func TestSubmitRefusesAnAppThatIsNoPackage(t *testing.T) {
	t.Parallel()
	win := devqtest.New(t).Machine("WIN")
	ends(t, win.RunInput(`{"device": "tcl", "requester": "a", "purpose": "p", "build": {"installed": true}, "setup": "s", "steps": ["x"], "measure": ["y"], "minutes": 5, "apps": ["finder; reboot"]}`, "submit", "-"), 2, "apps", "finder; reboot")
}

func TestLegacyFireAudio(t *testing.T) {
	t.Parallel()
	const silent = "Output thread 0x123 type 0 (MIXER):\n  Standby: yes\n  0 Tracks\n"
	for name, tc := range map[string]struct {
		dump string
		code int
		why  string
	}{
		"silent":                {silent, 0, "home screen"},
		"another active output": {silent + "Output thread 0x234 type 1 (DIRECT):\n  Standby: no\n  1 Tracks\n", inUse, "cannot tell"},
		"incomplete":            {silent + "Output thread 0x234 type 1 (DIRECT):\n", inUse, "cannot tell"},
		"missing":               {"", inUse, "cannot tell"},
	} {
		t.Run(name, func(t *testing.T) {
			w := devqtest.New(t)
			d := w.Device("firestick")
			d.Says("TESTSERIAL", "AFTMM")
			d.Set("audio", "")
			d.Set("flinger", tc.dump)
			ends(t, w.Machine("WIN").Run("in-use", "firestick"), tc.code, tc.why)
		})
	}
}
