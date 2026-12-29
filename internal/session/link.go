package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/guard"
	"github.com/YgorPerez/devq/internal/proc"
)

// Offline says that a device cannot be reached.
type Offline struct {
	msg     string
	Failure string
}

// verifiedLink checks the hardware before writing a visit marker or taking a lock.
func verifiedLink(d device.Device, log io.Writer) (*link, error) {
	l, err := connect(d, log)
	if err != nil {
		return nil, err
	}
	out, err := l.probeShell(": devq-identity\necho serial=$(getprop ro.serialno); echo model=$(getprop ro.product.model)")
	if err == nil {
		err = verify(d, identity(strings.Split(out, "\n")))
	}
	if err != nil {
		l.stop()
		return nil, err
	}
	return l, nil
}

func verify(d device.Device, got device.Identity) error {
	if d.Serial != "" && !strings.EqualFold(d.Serial, got.Serial) || d.Model != "" && d.Model != got.Model || d.Model == "" && d.Serial == "" {
		return &Offline{d.Name + ": identity does not match the configured hardware", "identity"}
	}
	return nil
}

func unreachable(name, why string) *Offline {
	category := "route"
	detail := strings.ToLower(why)
	switch {
	case strings.Contains(detail, "unauthorized"), strings.Contains(detail, "authenticate"), strings.Contains(detail, "no permissions"):
		category = "authorization"
	case strings.Contains(detail, "offline"), strings.Contains(detail, "version mismatch"), strings.Contains(detail, "doesn't match this client"):
		category = "stale_client"
	case strings.Contains(detail, "daemon"), strings.Contains(detail, "server"), strings.Contains(detail, "no answer"):
		category = "service"
	}
	return &Offline{fmt.Sprintf("%s cannot be reached: %s failure", name, category), category}
}

func (e *Offline) Error() string { return e.msg }

// Reach is how a program reaches the one device of a session.
type Reach struct {
	ADB    string `json:"adb"`    // the adb on PATH, which may be the guard
	Serial string `json:"serial"` // as the keeper's own server lists it
	Port   int    `json:"port"`   // of that server
	USB    bool   `json:"usb,omitempty"`
}

// link is a connection to one device through an adb server of its own.
type link struct {
	device device.Device
	Reach
	real   string // the program behind ADB
	log    io.Writer
	server *exec.Cmd
	ended  chan struct{} // closed when the server ends
}

// connect starts the server and connects it to the device: at its address, at
// the one it announces, or over USB. What the server says goes to log.
func connect(d device.Device, log io.Writer) (*link, error) {
	if d.Address == "" {
		return nil, &Offline{msg: fmt.Sprintf("%s needs an IP in devices.json", d.Name)}
	}
	found := guard.Found()
	if len(found) == 0 {
		return nil, errors.New("there is no adb on PATH or in the SDK")
	}
	// agent-device puts the SDK's adb first, and two versions of adb end each
	// other's server. So the SDK's is the one, where there is an SDK.
	path := found[0]
	for _, p := range found {
		if sdkOf(p) != "" {
			path = p
			break
		}
	}
	real, err := guard.Real(path)
	if err != nil {
		return nil, err
	}
	l := &link{device: d, Reach: Reach{ADB: path, Serial: d.Address, Port: d.KeeperPort}, real: real, log: log}
	if err := l.start(); err != nil {
		return nil, err
	}
	said := l.dial(d.Address)
	if said == "" {
		return l, nil
	}
	if d.Serial == "" {
		l.stop()
		return nil, unreachable(d.Name, said)
	}
	for start := time.Now(); time.Since(start) < patience; time.Sleep(500 * time.Millisecond) {
		out, err := l.adb(10*time.Second, "mdns", "services")
		if err != nil {
			break // no mDNS here; there is still USB
		}
		if address := announced(out, d); address != "" {
			// A failed get-state can leave a transport reconnecting in the
			// background. Replace only our own child before trying another route.
			l.stop()
			if err := l.start(); err != nil {
				return nil, err
			}
			if why := l.dial(address); why == "" {
				return l, nil
			} else {
				said += " " + why
			}
			break
		}
	}
	l.stop()
	l.Serial, l.USB = d.Serial, true
	if err := l.start(); err != nil {
		return nil, err
	}
	if state := l.state(patience); state != "" {
		l.stop()
		return nil, unreachable(d.Name, said+" "+state)
	}
	return l, nil
}

// patience is how long a device gets to appear.
var patience = func() time.Duration {
	if lookEvery < time.Second { // under test
		return 300 * time.Millisecond
	}
	return 5 * time.Second
}()

// announced returns the address where the device offers wireless debugging.
func announced(services string, d device.Device) string {
	for line := range strings.Lines(services) {
		f := strings.Fields(line)
		if len(f) >= 3 && strings.Contains(line, "_adb-tls-connect") && d.Named(f[0]) {
			return f[len(f)-1]
		}
	}
	return ""
}

func sdkOf(adb string) string {
	dir := filepath.Dir(adb)
	if sdk := filepath.Dir(dir); filepath.Base(dir) == "platform-tools" {
		if name := strings.ToLower(filepath.Base(sdk)); name == "sdk" || same(sdk, os.Getenv("ANDROID_HOME")) || same(sdk, os.Getenv("ANDROID_SDK_ROOT")) {
			return sdk
		}
	}
	return ""
}

func same(a, b string) bool {
	return b != "" && strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// environ is what makes any adb in this environment use the session's server.
func (r Reach) environ() []string {
	usb := "0"
	if r.USB {
		usb = "1"
	}
	env := []string{
		"ANDROID_ADB_SERVER_PORT=" + strconv.Itoa(r.Port),
		"ANDROID_SERIAL=" + r.Serial,
		"ADB_MDNS_AUTO_CONNECT=0",
		"ADB_EMU=0",
		"ADB_USB=" + usb,
	}
	// A key that is not in the user's own folder, as the Fire Stick's on one machine.
	if home, err := dirs.Settings(); err == nil {
		if keys := filepath.Join(home, "adb-keys"); isDir(keys) {
			env = append(env, "ADB_VENDOR_KEYS="+keys)
		}
	}
	return env
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// elsewhere are the variables that would send adb or agent-device to another
// server or daemon.
func elsewhere(name string) bool {
	return slices.Contains([]string{"ADB_SERVER_SOCKET", "ANDROID_ADB_SERVER_ADDRESS"}, name) || strings.HasPrefix(name, "AGENT_DEVICE_")
}

func (l *link) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, l.real, args...)
	cmd.Env = l.environment()
	cmd.WaitDelay = time.Second
	return cmd
}

func (l *link) environment() []string {
	return append(slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return elsewhere(strings.ToUpper(name))
	}), l.environ()...)
}

func (l *link) port() string { return "127.0.0.1:" + strconv.Itoa(l.Port) }

func (l *link) listening() bool {
	// The system itself answers for an open port here, at once. Windows does not
	// say that a port is closed but tries again, for as long as it may.
	c, err := net.DialTimeout("tcp", l.port(), 250*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// start runs the server as a child, so that it ends with this process.
func (l *link) start() error {
	if l.listening() {
		if err := l.endLeftover(); err != nil {
			return fmt.Errorf("the port %d of the %s session is taken: %w", l.Port, l.device.Name, err)
		}
	}
	args := []string{"-P", strconv.Itoa(l.Port)}
	if l.USB {
		args = append(args, "--one-device", l.Serial)
	}
	l.server = l.command(context.Background(), append(args, "nodaemon", "server")...)
	l.server.Stdout, l.server.Stderr = l.log, l.log
	if err := proc.StartTied(l.server); err != nil {
		return err
	}
	ended := make(chan struct{})
	l.ended = ended
	go func(server *exec.Cmd) { server.Wait(); close(ended) }(l.server)
	for start := time.Now(); !l.listening(); time.Sleep(20 * time.Millisecond) {
		select {
		case <-ended:
			return fmt.Errorf("the adb server of the %s session ended at once: %v", l.device.Name, l.server.ProcessState)
		default:
		}
		if time.Since(start) > 20*time.Second {
			l.stop()
			return fmt.Errorf("the adb server of the %s session does not listen on port %d", l.device.Name, l.Port)
		}
	}
	return nil
}

// endLeftover ends an adb server that a client left on the session's port. Only
// sessions use it and none is open, since this process holds the machine's lock
// for the device. Whatever is not our adb stays.
func (l *link) endLeftover() error {
	pid, _, err := proc.Listener(l.Port)
	if err != nil || pid == 0 {
		return err
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer p.Release()
	// Asked again, because the PID can only pass to another process before p is open.
	again, program, err := proc.Listener(l.Port)
	if err != nil {
		return err
	}
	ours, err := os.Stat(l.real)
	if err != nil {
		return err
	}
	theirs, err := os.Stat(program)
	if again != pid || err != nil || !os.SameFile(ours, theirs) {
		return fmt.Errorf("the process %d, %s, listens there and is not the adb of a session; end it yourself", again, program)
	}
	if err := p.Kill(); err != nil {
		return fmt.Errorf("the adb server %d that was left there does not end: %w", pid, err)
	}
	fmt.Fprintf(l.log, "ended the adb server %d, which a client left on the port %d\n", pid, l.Port)
	for start := time.Now(); l.listening(); time.Sleep(50 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			return fmt.Errorf("the adb server %d that was left there does not end", pid)
		}
	}
	return nil
}

// stop ends the server, which closes the connection to the device.
func (l *link) stop() {
	l.server.Process.Kill() // fails only when it already ended
	<-l.ended
}

// adb runs one command and returns its output, both streams.
func (l *link) adb(limit time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := l.adbContext(ctx, args...)
	if ctx.Err() != nil {
		err = fmt.Errorf("no answer in %v", limit)
	}
	return out, err
}

func (l *link) adbContext(ctx context.Context, args ...string) (string, error) {
	cmd := l.command(ctx, args...)
	proc.Hide(cmd)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// dial connects the server to an address and returns why that failed, or "".
func (l *link) dial(address string) string {
	out, err := l.adb(20*time.Second, "connect", address)
	if err != nil {
		return fmt.Sprintf("%s: %v %s", address, err, out)
	}
	if out == "" {
		return "no answer from adb server"
	}
	if !strings.HasPrefix(out, "connected to ") && !strings.HasPrefix(out, "already connected to ") {
		return out
	}
	was := l.Serial
	l.Serial = address
	if state := l.state(2 * patience); state != "" {
		l.Serial = was
		return address + ": " + state
	}
	return ""
}

// state returns why the device is not ready after that long, or "".
func (l *link) state(limit time.Duration) string {
	for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		out, err := l.adb(10*time.Second, "-s", l.Serial, "get-state")
		if err == nil && out == "device" {
			return ""
		}
		if time.Since(start) > limit {
			if out == "" {
				return fmt.Sprintf("no answer from adb server: %v", err)
			}
			return strings.TrimSpace(strings.TrimPrefix(out, "error: "))
		}
	}
}

// Probe failures reach watcher logs and alerts. Even a partial reply may
// contain the hardware serial, so expose only the failure category.
func (l *link) probeShell(script string) (string, error) {
	out, err := l.shell(script)
	if err != nil {
		return "", unreachable(l.device.Name, err.Error())
	}
	return out, nil
}

// shell runs a script on the device.
func (l *link) shell(script string) (string, error) {
	out, err := l.adb(45*time.Second, "-s", l.Serial, "shell", "-T", script)
	if err != nil {
		return out, fmt.Errorf("%s: %w: %s", l.device.Name, err, out)
	}
	return out, nil
}

// talk starts a script that reads lines from the session and answers with lines.
func (l *link) talk(script string) (*dialogue, error) {
	cmd := l.command(context.Background(), "-s", l.Serial, "shell", "-T", script)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = l.log
	if err := proc.StartTied(cmd); err != nil {
		return nil, err
	}
	d := &dialogue{cmd: cmd, in: in, lines: make(chan string, 64), ended: make(chan struct{})}
	go d.read(out)
	return d, nil
}

// quote makes a word of the device's shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
