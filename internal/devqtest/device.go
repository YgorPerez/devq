package devqtest

import (
	"cmp"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/devqtest/fakedevice"
)

// Device is a fake kept device that every machine of the world reaches.
type Device struct {
	fakedevice.Folder
	t *testing.T
}

// Device puts a kept device in the world: awake on its home screen, untouched
// for ten minutes, playing nothing.
func (w *World) Device(name string) *Device {
	w.T.Helper()
	list := device.Fixtures()
	i := slices.IndexFunc(list, func(d device.Device) bool { return d.Name == name })
	if i < 0 {
		w.T.Fatalf("no device %q", name)
	}
	d := list[i]
	fake := w.DeviceAt(d.Address)
	fake.Says(cmp.Or(d.Serial, "SERIALOF"+strings.ToUpper(name)), strings.ReplaceAll(d.Model, "_", " "))
	return fake
}

// Says sets the serial and model that the device tells.
func (d *Device) Says(serial, model string) { d.Set("id", "serial="+serial+"\nmodel="+model+"\n") }

// DeviceAt is Device under another address, or under a serial for USB.
func (w *World) DeviceAt(serial string) *Device {
	w.T.Helper()
	root := filepath.Join(w.dir, "devices")
	if !slices.Contains(w.Env, "FAKE_DEVICES="+root) {
		w.Env = append(w.Env,
			"FAKE_DEVICES="+root,
			"DEVQ_PORT_SHIFT="+strconv.Itoa(freePorts(w.T)),
			"DEVQ_LOOK_EVERY=100ms",
			"DEVQ_NOW=@"+filepath.Join(w.dir, "clock"),
		)
		w.SetClock(w.Now)
		w.T.Cleanup(func() { // no session outlives its test
			homes, _ := filepath.Glob(filepath.Join(w.dir, "home-*", "session", "*", "state.json"))
			for _, state := range homes {
				home := filepath.Dir(filepath.Dir(filepath.Dir(state)))
				m := w.Machine(filepath.Base(home)[len("home-"):])
				m.Run("session", "close", filepath.Base(filepath.Dir(state)))
			}
		})
	}
	d := &Device{fakedevice.At(root, serial), w.T}
	d.Touched(10 * time.Minute)
	d.Set("window", fakedevice.Front("com.example.launcher/.Home"))
	d.Set("home", "com.example.launcher/.Home\n")
	d.Set("media", "MEDIA SESSION SERVICE (dumpsys media_session)\n")
	d.Set("audio", "  players:\n")
	d.Set("oldest", "--------- beginning of events\n1000.000  1  1 I boot_progress_start: 1\n")
	d.Set("ps", "  412 shell    adbd --root_seclabel=u:r:su:s0\n  900 system   system_server\n")
	d.Set("settings/secure/default_input_method", "com.example.keyboard/.Service")
	return d
}

// OwnPorts gives the machine ports of its own for its keepers' adb servers, as
// every real one has.
func (m *Machine) OwnPorts() {
	m.w.T.Helper()
	m.Env = append(m.Env, "DEVQ_PORT_SHIFT="+strconv.Itoa(freePorts(m.w.T)))
}

// SetClock moves the time in a world with a device, also for what already runs.
func (w *World) SetClock(now time.Time) {
	w.Now = now
	fakedevice.Folder(w.dir).Set("clock", now.Format(time.RFC3339))
}

// Touched says how long ago somebody last used the remote or the screen.
func (d *Device) Touched(ago time.Duration) { d.power("Awake", ago) }

// Sleep turns the screen off.
func (d *Device) Sleep() { d.power("Asleep", 10*time.Minute) }

func (d *Device) power(wakefulness string, ago time.Duration) {
	d.Set("power", fmt.Sprintf("  mWakefulness=%s\n  mLastUserActivityTime=90000000 (%d ms ago)\n", wakefulness, ago.Milliseconds()))
}

// Open brings an app to the front.
func (d *Device) Open(activity string) {
	d.Set("window", fakedevice.Front(activity))
	d.Set("events", d.Get("events")+fmt.Sprintf("%.3f  1000  1200  1300 I wm_set_resumed_activity: [0,%s,resumeTopActivity]\n", float64(time.Now().UnixMilli())/1000, activity))
}

// Drop breaks the connection to the device.
func (d *Device) Drop() { d.Set("offline", "") }

// Return ends Drop.
func (d *Device) Return() { d.Remove("offline") }

// Until waits until the condition holds.
func (d *Device) Until(what string, holds func() bool) {
	d.t.Helper()
	Until(d.t, what, holds)
}

// Until waits up to 40 seconds until the condition holds.
func Until(t *testing.T, what string, holds func() bool) {
	t.Helper()
	for start := time.Now(); !holds(); time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 40*time.Second {
			t.Fatalf("still not: %s", what)
		}
	}
}

// NodeCalls returns one JSON line per call the machine's fake Node received.
func (m *Machine) NodeCalls() []string { return m.calls("node") }

// PutAgentDevice installs an agent-device where T3 Code keeps it.
func (m *Machine) PutAgentDevice(version string) {
	m.w.T.Helper()
	path := filepath.Join(m.home+"-user", ".t3", "tools", "agent-device", version, "node_modules", "agent-device", "bin", "agent-device.mjs")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		m.w.T.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		m.w.T.Fatal(err)
	}
}

// ports are the keepers' ports that this test process gives out. The packages'
// tests run at the same time in processes of their own, so each process holds a
// block of 1000 by listening on its first port.
var ports struct {
	sync.Mutex
	block, next int
	held        []net.Listener
}

// freePorts returns how far to move the keepers' ports for one world.
func freePorts(t *testing.T) int {
	t.Helper()
	ports.Lock()
	defer ports.Unlock()
	for {
		if ports.held == nil || ports.next > 900 {
			takeBlock(t)
		}
		shift := ports.block + ports.next
		ports.next += 10
		free := true
		for _, d := range device.Fixtures() {
			l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(d.KeeperPort+shift))
			if err != nil {
				free = false
				break
			}
			l.Close()
		}
		if free {
			return shift
		}
	}
}

// takeBlock finds a block that no other test process holds, below the ports
// that systems give out by themselves.
func takeBlock(t *testing.T) {
	t.Helper()
	for block := ports.block + 1000; block <= 16000; block += 1000 {
		if l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(15000+block)); err == nil {
			ports.block, ports.next, ports.held = block, 0, append(ports.held, l)
			return
		}
	}
	t.Fatal("no free ports")
}
