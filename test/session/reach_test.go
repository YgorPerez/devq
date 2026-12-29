package session

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestSessionAcceptsMatchingCRLFIdentity(t *testing.T) {
	t.Parallel()
	d, win := secondStick(t)
	d.Set("id", "serial=OTHERSTICK\r\nmodel=AFTMM\r\n")
	opened(t, win, `device="firestick2"`)
	win.OK("session", "close", "firestick2")
}

func TestSessionRejectsMismatchedCRLFIdentity(t *testing.T) {
	for _, tc := range []struct{ name, serial, model string }{
		{"wrong serial", "DIFFERENT", "AFTMM"},
		{"wrong model", "OTHERSTICK", "DIFFERENT"},
		{"leading space", " OTHERSTICK", "AFTMM"},
		{"trailing space", "OTHERSTICK ", "AFTMM"},
		{"extra carriage return", "OTHERSTICK\r", "AFTMM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, win := secondStick(t)
			d.Set("id", "serial="+tc.serial+"\r\nmodel="+tc.model+"\r\n")
			id := claimed(t, win, `device="firestick2"`)
			r := win.Run("session", "open", id)
			if r.Code != offline || !strings.Contains(r.Stderr, "identity does not match") {
				t.Fatalf("expected identity refusal, got %v", r)
			}
		})
	}
}

func TestEachDeviceOfATwoDeviceRequestHasItsOwnTools(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, redmi, win := w.Device("tcl"), w.Device("redmi"), w.Machine("WIN")
	win.PutAgentDevice("0.9.1")
	win.PutAgentDevice("0.10.0")
	win.Env = append(win.Env, "AGENT_DEVICE_DAEMON_BASE_URL=http://elsewhere", "ADB_SERVER_SOCKET=tcp:5037", "ANDROID_SERIAL=other")
	opened(t, win, `device="redmi"`, `second_device="tcl"`)
	win.OK("session", "exec", "redmi", "--", "adb", "shell", "settings put global who redmi")
	win.OK("session", "exec", "tcl", "--", "adb", "shell", "settings put global who tcl")
	if a, b := tcl.Get("settings/global/who"), redmi.Get("settings/global/who"); a != "tcl" || b != "redmi" {
		t.Errorf("tcl has %q and redmi has %q", a, b)
	}
	for _, name := range []string{"tcl", "redmi"} {
		list := win.OK("session", "exec", name, "--", "adb", "devices")
		if strings.Count(list, " device ") != 1 {
			t.Errorf("%s sees %s", name, list)
		}
		win.OK("session", "exec", name, "--", "agent-device", "snapshot", "--json")
	}
	node := win.NodeCalls()
	for i, name := range []string{"tcl", "redmi"} {
		call := object(t, node[i])
		if !strings.Contains(call["state"].(string), name) || call["url"] != "" || call["allow"] == "" || !strings.Contains(node[i], "0.10.0") {
			t.Errorf("agent-device for %s got %v", name, call)
		}
	}
	if object(t, node[0])["port"] == object(t, node[1])["port"] {
		t.Error("both use one server")
	}
	win.OK("session", "close", "redmi")
	ends(t, win.Run("session", "status", "tcl"), 1, "no session")
}

func TestOnlyAnAdbServerOfOursIsEndedOnASessionsPort(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := w.Machine("WIN")
	id := opened(t, win)
	var state struct{ Reach map[string]struct{ Port int } }
	if err := json.Unmarshal([]byte(win.OK("session", "status", "tcl")), &state); err != nil {
		t.Fatal(err)
	}
	win.OK("session", "close", "tcl")
	port := strconv.Itoa(state.Reach["tcl"].Port)

	// A client left a server there.
	left := win.Command("adb", "-P", port, "nodaemon", "server")
	left.Start()
	t.Cleanup(func() { left.Cmd.Process.Kill() }) // when the test fails
	devqtest.Until(t, "it listens", func() bool {
		c, err := net.Dial("tcp", "127.0.0.1:"+port)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	win.OK("session", "open", id)
	if r := left.Wait(); r.Code == 0 {
		t.Errorf("it ended by itself: %+v", r)
	}
	win.OK("session", "close", "tcl")

	other, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ends(t, win.Run("session", "open", id), 1, "the port "+port+" of the tcl session is taken", strconv.Itoa(os.Getpid()), "end it yourself")
}

func TestAStateThatCannotBeReadIsNotNoSession(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := w.Machine("WIN")
	id := opened(t, win)
	path := filepath.Join(win.Home(), "session", "tcl", "state.json")
	state, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"session", "open", id}, {"uninstall"}} {
		ends(t, win.Run(args...), 1, "cannot tell whether a session of tcl is open", "state.json")
	}
	if r := win.Run("renew", id); r.Code != 0 || !strings.Contains(r.Stderr, "the session still ends with the old lease") {
		t.Errorf("%+v", r)
	}
	if err := os.WriteFile(path, state, 0o600); err != nil {
		t.Fatal(err)
	}
	win.OK("session", "close", "tcl")
}

func TestASecondDeviceInUseLeavesTheFirstAlone(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, redmi, win := w.Device("tcl"), w.Device("redmi"), w.Machine("WIN")
	redmi.Open("com.example.films/.Main")
	id := claimed(t, win, `second_device="redmi"`)
	ends(t, win.Run("session", "open", id), inUse, "redmi is in use")
	if tcl.Get("owner")+redmi.Get("owner") != "" {
		t.Error("a device is still held")
	}
	ends(t, win.Run("session", "exec", "tcl", "--", "adb", "devices"), 1, "no session")
}

func TestTheRedmiIsFoundWhereItAnnouncesItselfOrOverUSB(t *testing.T) {
	t.Parallel()
	const serial = "TESTPHONE0000001"
	for name, c := range map[string]struct{ at, mdns string }{
		"wireless debugging": {"10.123.45.77:41234", "adb-" + serial + "-a1B2c3\t_adb-tls-connect._tcp\t10.123.45.77:41234"},
		"USB":                {serial, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := devqtest.New(t)
			redmi, win := w.DeviceAt(c.at), w.Machine("WIN")
			redmi.Says(serial, "Redmi Note 11 Pro")
			win.Env = append(win.Env, "FAKE_ADB_MDNS="+c.mdns)
			id := opened(t, win, `device="redmi"`)
			win.OK("session", "exec", "redmi", "--", "adb", "shell", "settings put global seen yes")
			if redmi.Get("settings/global/seen") != "yes" {
				t.Error("the command did not arrive")
			}
			win.OK("session", "begin", id)
			win.OK("session", "end", id)
		})
	}
}

func TestTheGuardLetsASessionThroughToItsOwnDevice(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	w.Device("redmi")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	adb := filepath.Join(dir, "Sdk", "platform-tools", "adb")
	if runtime.GOOS == "windows" {
		adb += ".exe"
	}
	w.PutADB(adb, "9")
	win.Env = append(win.Env, "ANDROID_HOME="+filepath.Join(dir, "Sdk"))
	win.OK("guard", "install", adb)
	opened(t, win)
	win.OK("session", "exec", "tcl", "--", "adb", "shell", "settings put global seen yes")
	if tcl.Get("settings/global/seen") != "yes" {
		t.Error("the command did not arrive")
	}
	for _, call := range calls(win, "nodaemon") {
		if object(t, call)["version"] != "9" {
			t.Errorf("another adb runs the server: %s", call)
		}
	}
	ends(t, win.Run("session", "exec", "tcl", "--", "adb", "connect", "100.64.9.19:5555"), 1, "refused", "redmi")
}

func TestTheEnvironmentWorksInAShell(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl, win := w.Device("tcl"), w.Machine("WIN")
	win.PutAgentDevice("0.9.1")
	opened(t, win)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	run := func(shell string, args ...string) {
		t.Helper()
		p := win.Command(shell, args...)
		p.Start()
		if r := p.Wait(); r.Code != 0 || !strings.Contains(r.Stdout, "agent-device ran") {
			t.Errorf("exit %d\n%s%s", r.Code, r.Stdout, r.Stderr)
		}
	}
	run(sh, "-c", win.OK("session", "env", "tcl", "--shell", "sh")+"adb shell settings put global seen sh && agent-device snapshot")
	if tcl.Get("settings/global/seen") != "sh" {
		t.Error("the command did not arrive")
	}
	if runtime.GOOS == "windows" {
		run("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", win.OK("session", "env", "tcl")+"adb shell settings put global seen ps; agent-device snapshot")
		if tcl.Get("settings/global/seen") != "ps" {
			t.Error("the command did not arrive")
		}
	}
}

func TestStaleTransportIsGoneBeforeUsingAnnouncedRoute(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("redmi").Set("state-error", "device offline")
	const serial = "TESTPHONE0000001"
	const route = "10.123.45.77:41234"
	w.DeviceAt(route).Says(serial, "Redmi Note 11 Pro")
	win := w.Machine("WIN")
	win.Env = append(win.Env, "FAKE_ADB_MDNS=adb-"+serial+"-a1B2c3\t_adb-tls-connect._tcp\t"+route)
	opened(t, win, `device="redmi"`)
	list := win.OK("session", "exec", "redmi", "--", "adb", "devices")
	if strings.Count(list, " device ") != 1 || !strings.Contains(list, route) {
		t.Errorf("session routes: %s", list)
	}
	win.OK("session", "close", "redmi")
}
