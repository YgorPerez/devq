package test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// phone is a machine with an SDK whose adb has a guard.
type phone struct {
	*devqtest.Machine
	t   *testing.T
	w   *devqtest.World
	adb string
}

func adbIn(dir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(dir, "adb.exe")
	}
	return filepath.Join(dir, "adb")
}

// unguarded is a machine with adb 1 in its SDK, the only one in its sight.
func unguarded(t *testing.T) *phone {
	t.Helper()
	w := devqtest.New(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &phone{w.Machine("WIN"), t, w, adbIn(filepath.Join(dir, "Meus Arquivos", "platform-tools"))}
	w.PutADB(p.adb, "1")
	p.Env = append(p.Env, "PATH="+filepath.Dir(p.adb))
	return p
}

func guarded(t *testing.T) *phone {
	t.Helper()
	p := unguarded(t)
	p.OK("guard", "install", p.adb)
	return p
}

// with sets variables for one call.
func (p *phone) with(env ...string) *phone {
	m := *p.Machine
	m.Env = append(slices.Clone(m.Env), env...)
	return &phone{&m, p.t, p.w, p.adb}
}

func (p *phone) run(args ...string) devqtest.Result {
	p.t.Helper()
	c := p.Command(p.adb, args...)
	c.Start()
	return c.Wait()
}

type adbCall struct {
	Args        []string
	Version     string
	AutoConnect string `json:"auto_connect"`
}

// reached returns the calls the real adb got, without the guard's own questions.
func (p *phone) reached() []adbCall {
	p.t.Helper()
	var calls []adbCall
	for _, line := range p.ADBCalls() {
		var c adbCall
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			p.t.Fatal(err)
		}
		asked := strings.Join(c.Args, " ")
		if asked != "version" && !strings.HasSuffix(asked, "devices -l") && asked != "mdns services" {
			calls = append(calls, c)
		}
	}
	return calls
}

const (
	usbRedmi  = "TESTPHONE0000001       device usb:1-2 product:viva model:Redmi_Note_11_Pro device:viva transport_id:3"
	wifiRedmi = "10.123.45.77:41234    device product:viva model:Redmi_Note_11_Pro device:viva transport_id:4"
	mdnsRedmi = "adb-TESTPHONE0000001-a1B2c3 (2)._adb-tls-connect._tcp device product:viva model:Redmi_Note_11_Pro device:viva transport_id:5"
	tcl       = "10.123.45.56:5555     offline transport_id:6"
	emulator  = "emulator-5554          device product:sdk model:sdk_gphone device:emu64 transport_id:1"
	otherUSB  = "R5CX000000A            device usb:1-3 product:e1q model:SM_S921B device:e1q transport_id:2"
	otherWifi = "10.123.45.90:5555     device product:x model:Other device:x transport_id:7"
	noPerm    = "TESTPHONE0000001       no permissions (missing udev rules? user is in the plugdev group); see [http://developer.android.com/tools/device.html] usb:1-2 transport_id:3"
)

type guardCase struct {
	args    string
	devices []string
	env     []string
	mdns    string
}

func (c guardCase) on(p *phone) *phone {
	return p.with(append([]string{
		"FAKE_ADB_DEVICES=" + strings.Join(c.devices, "\n"), "FAKE_ADB_MDNS=" + c.mdns,
	}, c.env...)...)
}

func TestGuardRefusesAKeptDevice(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	for device, cases := range map[string][]guardCase{
		"tcl": {
			{args: "-s 10.123.45.56:5555 shell ls"},
			{args: "-s10.123.45.56 shell"},
			{args: "-s tcp:10.123.45.56:5555 logcat"},
			{args: "-s 10.123.45.56:40001 install app.apk"},
			{args: "-P 5038 -s 10.123.45.56:5555 get-state"},
			{args: "shell input", env: []string{"ANDROID_SERIAL=10.123.45.56:5555"}},
			{args: "-t 6 reboot", devices: []string{emulator, tcl}},
			{args: "-t6 reboot", devices: []string{emulator, tcl}},
			{args: "shell ls", devices: []string{tcl}},
			{args: "-e shell ls", devices: []string{tcl, otherUSB}},
			{args: "wait-for-device shell ls", devices: []string{tcl}},
			{args: "connect 10.123.45.56"},
			{args: "connect 10.123.45.56:5555"},
			{args: "pair 10.123.45.56:37001 123456"},
			{args: "-P 15043 devices"},
			{args: "-P15043 kill-server"},
			{args: "-L tcp:localhost:15043 shell"},
			{args: "devices", env: []string{"ANDROID_ADB_SERVER_PORT=15043"}},
			{args: "devices", env: []string{"ADB_SERVER_SOCKET=tcp:15043"}},
		},
		"firestick": {
			{args: "-s 10.123.45.30:5555 shell"},
			{args: "connect 10.123.45.30:5555"},
		},
		"redmi": {
			{args: "-s TESTPHONE0000001 push a b"},
			{args: "-s 100.64.9.19:5555 shell"},
			{args: "-s adb-TESTPHONE0000001-a1B2c3._adb-tls-connect._tcp shell"},
			{args: "-s model:Redmi_Note_11_Pro shell", devices: []string{emulator, usbRedmi}},
			{args: "-s usb:1-2 shell", devices: []string{otherUSB, usbRedmi}},
			{args: "-s 10.123.45.77:41234 shell getprop", devices: []string{usbRedmi, wifiRedmi}},
			{args: "-s 10.123.45.77 shell getprop", devices: []string{wifiRedmi}},
			{args: "-t 5 shell", devices: []string{emulator, mdnsRedmi}},
			{args: "exec-out screencap -p", devices: []string{usbRedmi}},
			{args: "-d shell", devices: []string{emulator, usbRedmi}},
			{args: "-d shell", devices: []string{emulator, usbRedmi}, env: []string{"ANDROID_SERIAL=emulator-5554"}},
			{args: "connect 100.64.9.19"},
			{args: "pair adb-TESTPHONE0000001-a1B2c3 123456"},
			{args: "connect 10.123.45.77:41234", mdns: "adb-TESTPHONE0000001-a1B2c3\t_adb-tls-connect._tcp\t10.123.45.77:41234"},
		},
	} {
		for _, c := range cases {
			t.Run(device+" "+c.args, func(t *testing.T) {
				t.Parallel()
				r := c.on(p).run(strings.Fields(c.args)...)
				refused(t, r, 1, "refused", device+" keeper", "devq submit")
				if r.Stdout != "" {
					t.Errorf("stdout %q", r.Stdout)
				}
			})
		}
	}
	t.Cleanup(func() {
		if calls := p.reached(); len(calls) > 0 {
			t.Errorf("the real adb got %v", calls)
		}
	})
}

// Each kept device at an address nobody knows, on USB and as the only target.
func TestGuardKnowsAKeptDeviceByItsModel(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	for device, model := range map[string]string{"tcl": "Smart_TV_Pro", "firestick": "AFTSS", "redmi": "Redmi_Note_11_Pro"} {
		wifi := "10.123.45.99:5555     device product:x model:" + model + " device:x transport_id:8"
		usb := "0123456789AB           device usb:1-4 product:x model:" + model + " device:x transport_id:9"
		for _, c := range []guardCase{
			{args: "-s 10.123.45.99:5555 shell", devices: []string{emulator, wifi}},
			{args: "-s 0123456789AB shell", devices: []string{emulator, usb}},
			{args: "-d shell", devices: []string{emulator, usb}},
			{args: "shell", devices: []string{wifi}},
			{args: "shell", devices: []string{usb}},
		} {
			refused(t, c.on(p).run(strings.Fields(c.args)...), 1, "refused", device+" keeper")
		}
	}
	const s24 = "R5CX000000B            device usb:1-3 product:e3q model:SM_S928B device:e3q transport_id:2"
	for _, c := range []guardCase{
		{args: "-s R5CX000000B shell", devices: []string{s24, usbRedmi}},
		{args: "shell", devices: []string{s24}},
		{args: "-s emulator-5554 shell", devices: []string{emulator, usbRedmi}},
		{args: "shell", devices: []string{emulator}},
	} {
		if r := c.on(p).run(strings.Fields(c.args)...); r.Code != 0 {
			t.Errorf("%q: exit %d\n%s", c.args, r.Code, r.Stderr)
		}
	}
	if n := len(p.reached()); n != 4 {
		t.Errorf("the real adb got %d calls, want 4", n)
	}
}

func TestGuardPassesEverythingElse(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	var want []string
	for _, c := range []guardCase{
		{args: ""},
		{args: "help"},
		{args: "devices", devices: []string{tcl}, env: []string{"ANDROID_SERIAL=10.123.45.56:5555"}},
		{args: "-s emulator-5554 shell ls", devices: []string{emulator, usbRedmi}},
		{args: "shell ls", devices: []string{emulator}},
		{args: "shell ls"},
		{args: "shell ls", devices: []string{emulator, usbRedmi}}, // adb itself refuses two
		{args: "shell ls", devices: []string{emulator, noPerm}},
		{args: "-e shell ls", devices: []string{emulator, usbRedmi}},
		{args: "-d install a.apk", devices: []string{otherUSB, tcl}},
		{args: "shell ls", devices: []string{usbRedmi}, env: []string{"ANDROID_SERIAL=emulator-5554"}},
		{args: "-s R5CX000000A shell 10.123.45.56:5555"},
		{args: "-s 10.123.45.90:5555 shell", devices: []string{otherWifi, usbRedmi}},
		{args: "-s model:SM_S921B shell", devices: []string{otherUSB, usbRedmi}},
		{args: "-t 1 shell", devices: []string{emulator, usbRedmi}},
		{args: "emu kill", devices: []string{usbRedmi}},
		{args: "forward --list", devices: []string{usbRedmi}},
		{args: "wait-for-device", devices: []string{emulator}},
		{args: "connect 10.123.45.90:5555", mdns: "adb-TESTPHONE0000001-a1B2c3\t_adb-tls-connect._tcp\t10.123.45.77:41234"},
		{args: "connect localhost:5555"},
		{args: "disconnect 10.123.45.56:5555"},
		{args: "kill-server"},
		{args: "-P 5038 start-server"},
		{args: "nodaemon server"},
	} {
		if r := c.on(p).run(strings.Fields(c.args)...); r.Code != 0 {
			t.Errorf("%q: exit %d\n%s", c.args, r.Code, r.Stderr)
		}
		want = append(want, c.args)
	}
	var got []string
	for _, c := range p.reached() {
		got = append(got, strings.Join(c.Args, " "))
		if c.AutoConnect != "0" {
			t.Errorf("%v: ADB_MDNS_AUTO_CONNECT is %q", c.Args, c.AutoConnect)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the real adb got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if r := p.with("ADB_MDNS_AUTO_CONNECT=1").run("usb"); r.Code != 0 {
		t.Error(r.Stderr)
	}
	if calls := p.reached(); calls[len(calls)-1].AutoConnect != "1" {
		t.Error("the caller's own ADB_MDNS_AUTO_CONNECT was changed")
	}
}

func TestGuardKeepsArgumentsStreamsAndExitCode(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	input := strings.Repeat("\x00\r\n\xffbinary", 100_000)
	c := p.Command(p.adb, "shell", "exit", "7")
	c.Cmd.Stdin = strings.NewReader(input)
	c.Start()
	if r := c.Wait(); r.Code != 7 || r.Stdout != input || strings.TrimSpace(r.Stderr) != "from the device" {
		t.Errorf("exit %d, %d bytes of output for %d of input, stderr %q", r.Code, len(r.Stdout), len(input), r.Stderr)
	}
	odd := []string{"-s", "emulator-5554", "push", `a "quoted" b\`, "", `C:\x y\`, "it's $HOME %PATH% ção", "*"}
	p.run(odd...)
	calls := p.reached()
	if got := calls[len(calls)-1].Args; !slices.Equal(got, odd) {
		t.Errorf("arguments %q, want %q", got, odd)
	}
}

func TestAnInterruptReachesTheRealProgram(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	c := p.Interrupt(p.adb, "logcat")
	c.Start()
	if r := c.Wait(); r.Code != 42 || strings.TrimSpace(r.Stdout) != "stopped" {
		t.Errorf("exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
	}
}

// A long command runs on, and dies with the guard.
func TestKillingTheGuardStopsTheRealProgram(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	c := p.Command(p.adb, "logcat")
	c.Cmd.Stdout = nil
	out, err := c.Cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c.Start()
	ready := make([]byte, 5)
	if _, err := io.ReadFull(out, ready); err != nil || string(ready) != "ready" {
		t.Fatalf("read %q, %v", ready, err)
	}
	if err := c.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { io.Copy(io.Discard, out); close(ended) }()
	select {
	case <-ended: // nobody holds the output any more
	case <-time.After(20 * time.Second):
		t.Error("the real program still runs")
	}
	c.Cmd.Wait()
}

func TestTheServerOutlivesTheCallThatStartedIt(t *testing.T) {
	t.Parallel()
	serverOutlives(t, 0, "start-server")
}

// The server that a question starts keeps the pipe of the answer open, and the
// guard uses the answer all the same.
func TestTheServerOutlivesTheQuestionThatStartedIt(t *testing.T) {
	t.Parallel()
	serverOutlives(t, 1, "shell") // the answer names a kept device
}

func serverOutlives(t *testing.T, code int, args ...string) {
	t.Helper()
	p := guarded(t)
	server := filepath.Join(t.TempDir(), "server")
	if r := p.with("FAKE_ADB_SERVER="+server, "FAKE_ADB_DEVICES="+usbRedmi).run(args...); r.Code != code {
		t.Fatalf("exit %d, stderr %q", r.Code, r.Stderr)
	}
	if err := os.WriteFile(server+".ask", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(server + ".answer"); err == nil {
			return
		}
		if time.Since(start) > 20*time.Second {
			t.Fatal("the server is gone")
		}
	}
}

func TestAKeeperSessionReachesOnlyItsOwnDevice(t *testing.T) {
	t.Parallel()
	p := guarded(t).with("DEVQ_SESSION=tcl")
	for _, args := range []string{"-s 10.123.45.56:5555 shell", "connect 10.123.45.56:5555", "-P 15043 shell"} {
		if r := p.with("FAKE_ADB_DEVICES=" + tcl).run(strings.Fields(args)...); r.Code != 0 {
			t.Errorf("%s: exit %d\n%s", args, r.Code, r.Stderr)
		}
	}
	if n := len(p.reached()); n != 3 {
		t.Errorf("the real adb got %d calls, want 3", n)
	}
	for _, args := range []string{"-s TESTPHONE0000001 shell", "connect 10.123.45.30", "-P 15042 devices", "shell"} {
		refused(t, p.with("FAKE_ADB_DEVICES="+usbRedmi).run(strings.Fields(args)...), 1, "keeper")
	}
	refused(t, p.with("DEVQ_SESSION=toaster").run("connect", "10.123.45.56"), 1, "tcl keeper")
}

func TestGuardOffComesBackByItself(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	contains(t, p.OK("guard", "off", "tcl"), "tcl", "2026-12-28 13:00 UTC")
	contains(t, p.OK("guard", "status"), "tcl: the guard is off until 2026-12-28 13:00 UTC")
	connect := []string{"connect", "10.123.45.56:5555"}
	if r := p.run(connect...); r.Code != 0 {
		t.Errorf("exit %d\n%s", r.Code, r.Stderr)
	}
	refused(t, p.run("connect", "10.123.45.30"), 1, "firestick")
	p.w.Now = p.w.Now.Add(time.Hour)
	refused(t, p.run(connect...), 1, "tcl keeper")

	p.OK("guard", "off", "tcl", "--for", "10m")
	if r := p.run(connect...); r.Code != 0 {
		t.Errorf("exit %d\n%s", r.Code, r.Stderr)
	}
	p.OK("guard", "on", "tcl")
	refused(t, p.run(connect...), 1, "tcl keeper")

	refused(t, p.Run("guard", "off", "toaster"), 2, "toaster")
	refused(t, p.Run("guard", "off"), 2, "missing")
	refused(t, p.Run("guard", "off", "tcl", "--for", "13h"), 2, "12h")
	refused(t, p.Run("guard", "off", "tcl", "--for", "0s"), 2, "--for")
}

// check fails unless adb is there, works and is the version, guarded or not.
func (p *phone) check(version string, isGuarded bool) {
	p.t.Helper()
	if r := p.run("version"); r.Code != 0 || !strings.Contains(r.Stdout, "Version "+version+"\n") {
		p.t.Errorf("adb version: exit %d, want version %s\n%s%s", r.Code, version, r.Stdout, r.Stderr)
	}
	if r := p.run("connect", "10.123.45.56"); (r.Code == 1) != isGuarded {
		p.t.Errorf("guarded is %v, want %v\n%s", !isGuarded, isGuarded, r.Stderr)
	}
	r := p.Run("guard", "status")
	if (r.Code == 0) != isGuarded || strings.Contains(r.Stdout, "NOT GUARDED") == isGuarded {
		p.t.Errorf("status: exit %d\n%s", r.Code, r.Stdout)
	}
}

func (p *phone) files() string {
	p.t.Helper()
	entries, err := os.ReadDir(filepath.Dir(p.adb))
	if err != nil {
		p.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, strings.TrimSuffix(e.Name(), ".exe"))
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

func TestInstallUpdateRepairUninstall(t *testing.T) {
	t.Parallel()
	p := unguarded(t)
	p.check("1", false)
	refused(t, p.Run("guard", "repair"), 1, "guard install")
	contains(t, p.OK("guard", "install"), p.adb, "guarded")
	p.check("1", true)
	contains(t, p.OK("guard", "install", p.adb), "already guarded")
	contains(t, p.OK("guard", "repair"), "already guarded")
	p.check("1", true)

	p.w.PutADB(p.adb, "2") // the SDK's update
	p.check("2", false)
	contains(t, p.Run("guard", "status").Stdout, "SDK update", "guard repair")
	p.OK("guard", "repair")
	p.check("2", true)
	if got := p.files(); got != "adb adb-devq-real" {
		t.Errorf("files: %s", got)
	}

	// An update that replaces the whole folder.
	if err := os.RemoveAll(filepath.Dir(p.adb)); err != nil {
		t.Fatal(err)
	}
	contains(t, p.OK("guard", "repair"), "gone")
	p.w.PutADB(p.adb, "3")
	p.OK("guard", "repair")
	p.check("3", true)

	contains(t, p.OK("guard", "uninstall"), "original adb is back")
	p.check("3", false)
	if got := p.files(); got != "adb" {
		t.Errorf("files: %s", got)
	}
	contains(t, p.OK("guard", "uninstall"), "No adb has a guard")
	contains(t, p.OK("guard", "uninstall", p.adb), "has no guard")
	p.check("3", false)
}

// A requester has no watcher, so its own commands look after the guard.
func TestAnyCommandPutsTheGuardBackOnARequester(t *testing.T) {
	t.Parallel()
	p := unguarded(t)
	m := p.w.Machine(p.Name) // which finds git
	p.OK("guard", "install", p.adb)
	p.check("1", true)

	p.w.PutADB(p.adb, "2") // the SDK's update
	m.OK("rollback-check")
	p.check("2", false)
	r := m.Run("list")
	if r.Code != 0 || strings.TrimSpace(r.Stdout) != "The queue is empty." {
		t.Errorf("exit %d, stdout %q", r.Code, r.Stdout)
	}
	contains(t, r.Stderr, p.adb, "guard is back")
	p.check("2", true)
	if r := m.Run("list"); r.Stderr != "" {
		t.Errorf("a second time: %s", r.Stderr)
	}

	p.w.PutProgram(p.adb, []byte("half of a download"))
	r = m.Run("list") // does its work all the same
	if r.Code != 0 {
		t.Errorf("exit %d", r.Code)
	}
	contains(t, r.Stderr, "warning", "does not work")
	p.w.PutADB(p.adb, "3")
	m.Run("list")
	p.check("3", true)

	if err := os.RemoveAll(filepath.Dir(p.adb)); err != nil {
		t.Fatal(err)
	}
	if r := m.Run("list"); r.Stderr != "" {
		t.Errorf("while there is no adb: %s", r.Stderr)
	}
	p.w.PutADB(p.adb, "4")
	m.Run("list")
	p.check("4", true)

	// Who takes the guard off does not get it back.
	p.OK("guard", "uninstall")
	m.OK("list")
	p.check("4", false)
}

func TestTheRealProgramIsPutBackWhenItIsLost(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	lose := func() {
		t.Helper()
		if err := os.Remove(adbNamed(p.adb, "adb-devq-real")); err != nil {
			t.Fatal(err)
		}
	}
	lose()
	refused(t, p.Run("guard", "status"), 1, "not guarded everywhere")
	contains(t, p.OK("guard", "repair"), "kept copy")
	p.check("1", true)
	lose()
	r := p.run("version")
	if r.Code != 0 {
		t.Error("adb stopped working")
	}
	contains(t, r.Stderr, "was missing", "put a copy back")
	p.check("1", true)
	lose()
	p.OK("guard", "uninstall")
	p.check("1", false)
}

func adbNamed(adb, name string) string {
	return filepath.Join(filepath.Dir(adb), name+filepath.Ext(adb))
}

func TestAnAdbThatDoesNotWorkIsLeftAlone(t *testing.T) {
	t.Parallel()
	p := unguarded(t)
	junk := []byte("half of a download")
	p.w.PutProgram(p.adb, junk)
	refused(t, p.Run("guard", "install", p.adb), 1, "does not work")
	if got, err := os.ReadFile(p.adb); err != nil || string(got) != string(junk) {
		t.Errorf("adb is now %d bytes, %v", len(got), err)
	}
	refused(t, p.Run("guard", "install", adbIn(t.TempDir())), 1, "there is no adb")
	refused(t, p.Run("guard", "install", filepath.Join(filepath.Dir(p.adb), "fastboot")), 1, "not called adb")
	refused(t, p.Run("guard", "install", "--force"), 2, "force")
	refused(t, p.Run("guard", "explode"), 2, "explode")

	// After a good install, a broken file in its place does not cost the good one.
	p.w.PutADB(p.adb, "1")
	p.OK("guard", "install", p.adb)
	p.w.PutProgram(p.adb, junk)
	p.OK("guard", "repair")
	p.check("1", true)
	p.w.PutProgram(p.adb, junk)
	p.OK("guard", "uninstall")
	p.check("1", false)
}

func TestStatusNamesACopyWithoutAGuard(t *testing.T) {
	t.Parallel()
	p := unguarded(t)
	sdk := t.TempDir()
	inSDK, onPath, elsewhere := adbIn(filepath.Join(sdk, "platform-tools")), adbIn(t.TempDir()), adbIn(t.TempDir())
	for _, path := range []string{inSDK, onPath, elsewhere} {
		p.w.PutADB(path, "1")
	}
	q := p.with("ANDROID_HOME="+sdk, "PATH="+filepath.Dir(p.adb)+string(os.PathListSeparator)+filepath.Dir(onPath))
	contains(t, q.OK("guard", "install", p.adb, elsewhere), "platform-tools", "NOT GUARDED", "guard install")
	r := q.Run("guard", "status")
	refused(t, r, 1, "not guarded")
	for path, want := range map[string]string{p.adb: "guarded", elsewhere: "guarded", inSDK: "NOT GUARDED", onPath: "NOT GUARDED"} {
		if !slices.ContainsFunc(strings.Split(r.Stdout, "\n"), func(line string) bool {
			return strings.Contains(strings.ToLower(line), strings.ToLower(filepath.Base(filepath.Dir(path)))) && strings.Contains(line, ": "+want)
		}) {
			t.Errorf("%s is not shown as %s:\n%s", path, want, r.Stdout)
		}
	}
	q.OK("guard", "install")
	q.OK("guard", "status")
	q.OK("guard", "uninstall")
	if out := q.Run("guard", "status").Stdout; strings.Count(out, "NOT GUARDED") != 3 {
		t.Errorf("after uninstall:\n%s", out)
	}
}

func TestALinkToAdbIsGuardedAtItsTarget(t *testing.T) {
	t.Parallel()
	p := unguarded(t)
	link := adbIn(t.TempDir())
	if err := os.Symlink(p.adb, link); err != nil {
		t.Fatal(err)
	}
	p.OK("guard", "install", link)
	p.check("1", true)
	target := p.adb
	p.adb = link
	p.check("1", true)
	p.OK("guard", "uninstall", link)
	p.check("1", false)
	p.adb = target
	p.check("1", false)
}

// Whatever step a crash follows, adb works, and the same command then ends the job.
//
// The number of steps is exact, so that a stop point cannot get lost. Putting a
// file in place takes one step, a rename. Windows needs one more before it: the
// second name of the file that is replaced.
func TestInterruptedAtEveryStep(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		prepare func(p *phone)
		do      string
		version string
		steps   int // outside Windows
		windows int
	}{
		"install": {func(p *phone) {}, "install", "1", 6, 8},
		"repair after an update": {func(p *phone) {
			p.OK("guard", "install", p.adb)
			p.w.PutADB(p.adb, "2")
		}, "repair", "2", 6, 8},
		"repair without the real program": {func(p *phone) {
			p.OK("guard", "install", p.adb)
			if err := os.Remove(adbNamed(p.adb, "adb-devq-real")); err != nil {
				p.t.Fatal(err)
			}
		}, "repair", "1", 3, 4},
		"repair another guard": {func(p *phone) {
			p.OK("guard", "install", p.adb)
			data, err := os.ReadFile(p.adb)
			if err != nil {
				p.t.Fatal(err)
			}
			p.w.PutProgram(p.adb, append(data, "older"...))
		}, "repair", "1", 3, 4},
		"uninstall": {func(p *phone) { p.OK("guard", "install", p.adb) }, "uninstall", "1", 4, 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			steps := c.steps
			if runtime.GOOS == "windows" {
				steps = c.windows
			}
			for stop := 1; stop <= steps+1; stop++ {
				t.Run(strconv.Itoa(stop), func(t *testing.T) {
					t.Parallel()
					p := unguarded(t)
					c.prepare(p)
					want := 99
					if stop > steps {
						want = 0 // there is no such step
					}
					if r := p.with("DEVQ_GUARD_STOP="+strconv.Itoa(stop)).Run("guard", c.do); r.Code != want {
						t.Fatalf("exit %d, want %d\n%s", r.Code, want, r.Stderr)
					}
					if r := p.run("version"); r.Code != 0 || !strings.Contains(r.Stdout, "Version "+c.version+"\n") {
						t.Errorf("adb does not work: exit %d\n%s%s", r.Code, r.Stdout, r.Stderr)
					}
					p.OK("guard", c.do)
					p.check(c.version, c.do != "uninstall")
					files := "adb adb-devq-real"
					if c.do == "uninstall" {
						files = "adb"
					}
					if got := p.files(); got != files {
						t.Errorf("files left: %s", got)
					}
				})
			}
		})
	}
}

// Other programs call adb, and some of them stay in it, while the guard comes
// and goes. No call fails.
func TestAdbNeverStopsWhileTheGuardComesAndGoes(t *testing.T) {
	t.Parallel()
	p := unguarded(t)
	stop := make(chan struct{})
	var callers sync.WaitGroup
	for range 3 {
		callers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				c := p.Command(p.adb, "shell", "exit", "7")
				if err := c.Cmd.Start(); err != nil {
					t.Errorf("adb did not start: %v", err)
					return
				}
				if r := c.Wait(); r.Code != 7 {
					t.Errorf("adb: exit %d\n%s", r.Code, r.Stderr)
					return
				}
			}
		})
	}
	var staying []*devqtest.Process
	stay := func() {
		c := p.Command(p.adb, "logcat")
		c.Start()
		staying = append(staying, c)
	}
	for range 3 {
		stay()
		p.OK("guard", "install", p.adb)
		stay()
		p.OK("guard", "uninstall", p.adb)
	}
	close(stop)
	callers.Wait()
	for _, c := range staying {
		if err := c.Cmd.Process.Kill(); err != nil {
			t.Errorf("a long command ended early: %v", err)
		}
		c.Wait()
	}
	p.check("1", false)
}

func TestSecondStickGuard(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	if err := os.WriteFile(filepath.Join(p.Home(), "devices.json"), []byte(`{"firestick2":{"ip":"10.123.45.79","serial":"OTHERSTICK"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	refused(t, p.run("connect", "10.123.45.79"), 1, "firestick2")
	refused(t, p.run("-s", "OTHERSTICK", "shell", "id"), 1, "firestick2")
}
