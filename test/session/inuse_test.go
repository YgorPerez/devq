package session

import (
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestReleaseOnlyEarlierHDMIUse(t *testing.T) {
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	d.Open("com.example.tv/.Input")
	ends(t, m.Run("in-use", "tcl"), inUse, "HDMI")
	other := w.Machine("BUILD-PC")
	ends(t, other.Run("grant", "tcl", "busy", "--actor", "agent-2", "--source", "request"), 2, "source")
	ends(t, other.Run("grant", "tcl", "busy", "--actor", "agent-2", "--source", "message"), 0, "agent-2", "tcl", "busy", "message", "2026-12-28T12:00:00Z")
	ends(t, m.Run("in-use", "tcl"), 0, "released")
	id := claimed(t, m, `purpose="devq grant tcl busy --actor fake"`)
	w.SetClock(w.Now.Add(time.Minute))
	d.Touched(time.Second)
	ends(t, m.Run("session", "open", id), inUse, "touched")
	other.OK("grant", "tcl", "busy", "--actor", "person-1")
	m.OK("session", "open", id)
	m.OK("session", "close", "tcl")
}

func TestHumanInputStopsQuietWork(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	id := opened(t, m, "quiet=true", "unbroken=true")
	m.OK("session", "begin", id)
	d.Touched(0) // injected Android input also updates power activity
	m.OK("session", "did", "tcl", "synthetic input")
	d.Set("physical", "EV_KEY KEY_ENTER DOWN")
	d.Until("session yielded", func() bool { return d.Get("owner") == "" })
	ends(t, m.Run("session", "exec", "tcl", "--", "adb", "shell", "ls"), 5, "human input")
	ends(t, m.Run("session", "close", "tcl"), 0, "human input", "spoiled")
	m.OKInput(`{"completed":2}`, "pause", id, "--human", "--progress", "-")
	ends(t, m.Run("show", id), 0, "completed")
	ends(t, m.Run("in-use", "tcl"), inUse, "touched")
	w.SetClock(w.Now.Add(3 * time.Minute))
	d.Touched(10 * time.Minute)
	m.OK("in-use", "tcl")
}

func TestHumanInputCancelsVisitCheckOnPairedDevice(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tv, phone, m := w.Device("tcl"), w.Device("redmi"), w.Machine("WIN")
	// Both the query and its deadline outlive Until. Only cancellation lets
	// the holder reach restoration while the fake adb is stalled.
	m.Env = append(m.Env, "DEVQ_VISIT_LIMIT=1m", "DEVQ_BEFORE_RESTORE="+tv.Path("restoring"))
	defer tv.Remove("restoring")
	id := opened(t, m, `device="redmi"`, `second_device="tcl"`)
	m.OK("session", "begin", id)
	tv.Set("stall-visit", "yes")
	tv.Set("net", peer)
	tv.Until("visit query running", func() bool { return tv.Get("checking-visit") != "" })
	start := time.Now()
	phone.Set("physical", "EV_KEY KEY_ENTER DOWN")
	tv.Until("visit query canceled", func() bool { return tv.Get("restoring") != "" })
	t.Logf("watch shutdown took %v", time.Since(start))
	tv.Remove("restoring")
	start = time.Now()
	tv.Until("both locks released", func() bool { return tv.Get("owner")+phone.Get("owner") == "" })
	t.Logf("restoration and release took %v", time.Since(start))
	ends(t, m.Run("session", "close", "tcl"), 0, "human input on redmi", "spoiled")
}

func TestHumanInputSurvivesLockRelease(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	w.Device("redmi")
	m.Env = append(m.Env, "DEVQ_BEFORE_REPORT="+d.Path("released"))
	opened(t, m, `device="redmi"`, `second_device="tcl"`)
	defer d.Remove("released")
	// The first lock has already reached EOF when the second yields.
	d.Set("physical", "EV_KEY KEY_ENTER DOWN")
	d.Until("both locks released", func() bool { return d.Get("released") != "" })
	ends(t, m.Run("session", "exec", "tcl", "--", "adb", "shell", "ls"), inUse, "human input")
	d.Remove("released")
	ends(t, m.Run("session", "close", "tcl"), 0, "human input on tcl")
}

func TestHumanInputWhileExecAwaitsStatus(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	m.Env = append(m.Env, "DEVQ_BEFORE_STATUS="+d.Path("checking"))
	opened(t, m)
	defer d.Remove("checking")
	cmd := m.Start("", "session", "exec", "tcl", "--", "adb", "shell", "ls")
	d.Until("status requested", func() bool { return d.Get("checking") != "" })
	d.Set("physical", "EV_KEY KEY_ENTER DOWN")
	d.Until("session yielded", func() bool { return d.Get("owner") == "" })
	ends(t, m.Run("session", "close", "tcl"), 0, "human input on tcl")
	d.Remove("checking")
	ends(t, cmd.Wait(), inUse, "the session ended", "human input on tcl")
}

func TestHumanInputDuringPairCleanup(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, peer, m := w.Device("tcl"), w.Device("redmi"), w.Machine("WIN")
	m.Env = append(m.Env, "DEVQ_BEFORE_RESTORE="+d.Path("restoring"))
	opened(t, m, `device="redmi"`, `second_device="tcl"`)
	m.OK("session", "did", "tcl", "temporary change")
	defer d.Remove("restoring")
	peer.Set("no-monitor", "1")
	d.Until("cleanup started", func() bool { return d.Get("restoring") != "" })
	d.Set("physical", "EV_KEY KEY_ENTER DOWN")
	d.Until("takeover observed", func() bool { return m.Run("session", "status", "tcl").Code == inUse })
	d.Remove("restoring")
	ends(t, m.Run("session", "close", "tcl"), 0, `"ended_early": "human input on tcl"`, "physical input monitor failed", "temporary change", "there is no way back")
}

func TestFixedHDMIBudgetSurvivesPause(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("firestick")
	m := w.Machine("WIN")
	id := opened(t, m, `device="firestick"`, `purpose="Verify the conversation for authorization to increase volume"`)
	m.OK("session", "begin", id)
	digest := strings.Repeat("a", 64)
	use := func(slot, version string) devqtest.Result {
		return m.Run("session", "playback", id, "--fixed-hdmi", "--debug-sha256", digest, "--version", version, "--use", slot)
	}
	ends(t, use("play-1", "23"), 1, "no playback grant")
	grant := []string{"grant", "firestick", "playback", "--request", id, "--actor", "agent-3", "--source", "message", "--debug-sha256", digest, "--version", "23", "--plays", "2", "--seconds", "15", "--resume-seconds", "3"}
	other := w.Machine("BUILD-PC")
	other.OK(grant...)
	ends(t, use("play-1", "24"), 1, "build")
	ends(t, use("play-1", "23"), 0, "15", "no unmute", "no volume increase")
	m.OK("session", "end", id)
	m.OK("session", "close", "firestick")
	m.OKInput(`{"first":true}`, "pause", id, "--progress", "-")
	m.OK("next", "--device", "firestick")
	m.OK("session", "open", id)
	m.OK("session", "begin", id)
	ends(t, other.Run(grant...), 1, "already")
	ends(t, m.Run("session", "playback", id), 0, `"remaining": 1`, digest)
	ends(t, use("play-1", "23"), 1, "spent")
	ends(t, use("play-2", "23"), 0, `"remaining": 0`)
	ends(t, use("play-3", "23"), 1, "budget")
	ends(t, use("resume", "23"), 0, `"allowed_seconds": 3`)
	ends(t, use("resume", "23"), 1, "spent")
	m.OK("session", "end", id)
	m.OK("session", "close", "firestick")
}

func TestHumanTouchCancelsRunningCommand(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	opened(t, m)
	cmd := m.Start("", "session", "exec", "tcl", "--", "adb", "shell", "sleep 12")
	d.Until("long command running", func() bool { return d.Get("sleeping") != "" })
	d.Set("physical", "EV_ABS ABS_MT_TRACKING_ID 00000001")
	ends(t, cmd.Wait(), inUse, "human input")
	m.OK("session", "close", "tcl")
}

func TestRemoteRevokesHDMIGrantEvenWithStalePower(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	d.Open("com.example.tv/.Input")
	m.OK("grant", "tcl", "busy", "--actor", "agent-5")
	id := opened(t, m)
	w.SetClock(w.Now.Add(time.Minute))
	d.Set("physical", "EV_KEY KEY_PLAY DOWN")
	d.Until("remote takeover", func() bool { return d.Get("owner") == "" })
	m.OK("session", "close", "tcl")
	ends(t, m.Run("session", "open", id), inUse, "HDMI")
	w.SetClock(w.Now.Add(time.Second))
	m.OK("grant", "tcl", "busy", "--actor", "agent-6")
	m.OK("session", "open", id)
	m.OK("session", "close", "tcl")
}

func TestSyntheticTouchDoesNotRevokeHDMIGrant(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	d.Open("com.example.tv/.Input")
	m.OK("grant", "tcl", "busy", "--actor", "agent-4")
	id := opened(t, m)
	w.SetClock(w.Now.Add(time.Minute))
	d.Touched(30 * time.Second) // Android injection updates power without a kernel event
	m.OK("session", "close", "tcl")
	m.OK("session", "open", id)
	m.OK("session", "close", "tcl")
}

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

func TestMonitorFailureEndsRunEvenIfKillFails(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	m.Env = append(m.Env, "DEVQ_FAIL_MONITOR_KILL=1")
	id := opened(t, m, "quiet=true")
	m.OK("session", "begin", id)
	d.Set("no-monitor", "1")
	d.Until("lock input closed", func() bool { return d.Get("owner") == "" })
	ends(t, m.Run("session", "close", "tcl"), 0, "physical input monitor failed", "could not terminate connection", "spoiled")
}

func TestMonitorCleanupBoundedOnRepeatedKillFailure(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	d, m := w.Device("tcl"), w.Machine("WIN")
	m.Env = append(m.Env, "DEVQ_FAIL_MONITOR_KILL=1", "DEVQ_LOCK_DROP_TIMEOUT=100ms")
	id := opened(t, m, "quiet=true")
	m.OK("session", "begin", id)
	d.Set("slow-drop", "1")
	d.Set("no-monitor", "1")
	d.Until("monitor stopped", func() bool { return strings.Contains(m.Run("session", "status", "tcl").Stdout, "ended_early") })
	ends(t, m.Run("session", "close", "tcl"), 0, "physical input monitor failed", "lock cleanup uncertain", "spoiled")
	d.Until("remote shell finally exited", func() bool { return d.Get("owner") == "" })
}
