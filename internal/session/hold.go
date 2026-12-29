package session

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/proc"
	"github.com/YgorPerez/devq/internal/seam"
)

// holder is the process that has the session.
type holder struct {
	visits context.Context // canceled when any device needs to yield
	lane   *laneProcess
	now    func() time.Time
	links  []*hold

	orders  sync.Mutex // one order at a time
	ended   bool       // guarded by orders
	done    chan struct{}
	mu      sync.Mutex // guards state
	state   State
	problem io.Writer
}

// hold is one device of the session.
type hold struct {
	*link
	lock     *lock
	dir      string
	home     string        // the package of its home screen
	before   []process     // what ran before the session
	began    time.Time     // the run, by the device's clock
	ahead    time.Duration // how far this machine's clock is ahead of the device's
	keyboard string
	watch    *watch
}

// Hold is the life of the process that Open starts. It reads the plan from in,
// answers on out once and closes it, and returns when the session ended.
func Hold(in io.Reader, out io.WriteCloser, problems io.Writer) error {
	var plan Plan
	if err := json.NewDecoder(in).Decode(&plan); err != nil {
		return err
	}
	now, err := clock.Running()
	if err != nil {
		return err
	}
	h := &holder{now: now, done: make(chan struct{}), problem: problems}
	h.state = State{Plan: plan, OpenedAt: now(), PID: os.Getpid(), Token: rand.Text(), Reach: map[string]Reach{}, Runs: []*Run{}, Changes: []Change{}}
	reply := func(a answer) {
		json.NewEncoder(out).Encode(a) // the opener may be gone; the lease ends us then
		out.Close()
	}
	// Always in the same order, so that two sessions cannot each hold one device
	// of the other's.
	order := slices.Sorted(slices.Values(plan.Devices))
	err = alone(order, func() error {
		listener, err := h.open(order)
		if err != nil {
			// Opening can already have changed a setting. A normal goodbye
			// discards the device's undo list, so restore it first.
			for _, c := range slices.Backward(h.state.Changes) {
				x, undoErr := h.on(c.Device)
				if undoErr == nil {
					undoErr = x.restore(c)
				}
				if undoErr != nil {
					err = errors.Join(err, fmt.Errorf("could not restore %s on %s: %w", c.What, c.Device, undoErr))
				}
			}
			err = errors.Join(err, h.stopLane())
			return errors.Join(err, h.release())
		}
		reply(answer{State: &h.state})
		h.run(listener)
		return nil
	})
	if err != nil {
		reply(failure(err))
	}
	return nil
}

func (h *holder) open(order []string) (net.Listener, error) {
	h.state.Agent = findAgent()
	for _, name := range order {
		d, ok := device.Find(name)
		if !ok {
			return nil, fmt.Errorf("%q is not a kept device", name)
		}
		dir, err := dirOf(name)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(agentDir(dir), 0o700); err != nil {
			return nil, err
		}
		if len(h.state.Agent) > 0 {
			if err := putLauncher(dir, h.state.Agent); err != nil {
				return nil, err
			}
		}
		log, err := os.Create(filepath.Join(dir, "adb.log"))
		if err != nil {
			return nil, err
		}
		l, err := verifiedLink(d, log)
		if err != nil {
			return nil, err
		}
		x := &hold{link: l, dir: dir}
		h.links = append(h.links, x)
		h.state.Reach[name] = l.Reach
		if x.lock, err = l.lock(fmt.Sprintf("%s, request %d", h.state.Holder, h.state.Request)); err != nil {
			return nil, err
		}
	}
	for _, x := range h.links {
		if err := x.lock.order("monitor", 10*time.Second); err != nil {
			return nil, fmt.Errorf("cannot monitor physical input on %s: %w", x.device.Name, err)
		}
	}
	// Monitor every locked device while the read-only probes run. A press
	// revokes a prior release even before the session is published.
	if err := h.recheck(); err != nil {
		return nil, err
	}
	if err := h.humanInput(); err != nil {
		return nil, err
	}
	for _, x := range h.links {
		s, err := x.look()
		if err != nil {
			return nil, err
		}
		if v := x.judge(s, h.state.Apps, h.state.Released[x.device.Name], h.now()); v.InUse {
			return nil, &InUse{v}
		}
		x.home, x.before = s.home, s.ps
		if err := h.stopAgent(x); err != nil {
			return nil, fmt.Errorf("an agent-device daemon of an earlier session does not end: %w", err)
		}
		// What a session could not put back because the device restarted.
		said, err := x.lock.ask("leftover", time.Minute)
		if err == nil && said != "OK" && said != "LEFT" {
			err = fmt.Errorf("the device says %q", said)
		}
		if err != nil {
			return nil, fmt.Errorf("%s does not put back what the last session changed: %w", x.device.Name, err)
		}
		if said == "LEFT" {
			h.state.Leftover = append(h.state.Leftover, x.device.Name)
		}
		if x.keyboard, err = x.shell("settings get secure default_input_method"); err != nil {
			return nil, err
		}
		if x.keyboard != "" && x.keyboard != "null" {
			err = x.lock.order("undo settings put secure default_input_method "+quote(x.keyboard), 10*time.Second)
		}
		if err := errors.Join(err, x.stopLater(helpers)); err != nil {
			return nil, err
		}
	}
	if err := h.allow(h.state.Apps); err != nil {
		return nil, err
	}
	for _, x := range h.links {
		if x.device.Name == "firestick2" {
			if err := h.isolateCEC(x); err != nil {
				return nil, fmt.Errorf("firestick2: cannot isolate HDMI-CEC before wake: %w", err)
			}
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	h.state.Control = listener.Addr().String()
	if err := h.state.save(); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

// isolateCEC prevents One Touch Play on wake from switching the TCL to HDMI 4.
// The service observes settings asynchronously. Confirm it stopped before the
// keeper gets control. Later wake undos run before this setting is restored.
func (h *holder) isolateCEC(x *hold) error {
	if err := h.set(x.device.Name, "global", "hdmi_control_enabled", "0"); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		dump, err := x.shell("dumpsys hdmi_control")
		if err != nil {
			return err
		}
		for line := range strings.Lines(dump) {
			if strings.TrimSpace(line) == "mHdmiControlEnabled: false" {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.New("the HDMI service did not confirm that CEC stopped within 3 seconds")
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// helpers are the apps agent-device puts on a device to work with it.
var helpers = []string{"com.callstack.agentdevice.snapshothelper", "com.callstack.agentdevice.imehelper"}

// services are apps that the device needs and that do not come back by themselves
// after a force-stop. A test may name them, since Cast shows its page in one.
var services = []string{"com.google.android.apps.mediashell", "com.google.android.gms"}

// stays says whether an app runs on when the session ends.
func (x *hold) stays(app string) bool {
	return app == x.home || service(x.device.Name, app)
}

// Force-stopping a provisioned service also suppresses its boot receiver.
func service(device, app string) bool {
	switch app {
	case "com.termux", "com.termux.boot", "com.spocky.projengmenu":
		return device == "firestick" || device == "firestick2"
	case "com.tailscale.ipn":
		return device == "firestick"
	}
	return slices.Contains(services, app)
}

// stopLater makes the device stop these apps if the session ends without a word.
func (x *hold) stopLater(apps []string) error {
	for _, app := range apps {
		if err := x.lock.order("undo am force-stop "+app, 10*time.Second); err != nil {
			return fmt.Errorf("%s: %w", x.device.Name, err)
		}
	}
	return nil
}

// allow adds apps to the tests' own, on every device.
func (h *holder) allow(apps []string) error {
	for _, x := range h.links {
		if err := x.stopLater(slices.DeleteFunc(slices.Clone(apps), x.stays)); err != nil {
			return err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, app := range apps {
		if !slices.Contains(h.state.Apps, app) {
			h.state.Apps = append(h.state.Apps, app)
		}
	}
	return nil
}

// run serves the session until it ends.
func (h *holder) run(listener net.Listener) {
	var cancelVisits context.CancelFunc
	h.visits, cancelVisits = context.WithCancel(context.Background())
	defer cancelVisits()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	if h.lane != nil {
		go func() {
			<-h.lane.done
			h.end("emulator lane disconnected")
		}()
	}
	var answers sync.WaitGroup
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			answers.Go(func() { h.serve(c) })
		}
	}()
	for _, x := range h.links {
		go func() {
			select {
			case <-x.lock.human:
			case <-x.lock.failed:
			case <-h.done:
				return
			}
			// end may itself be waiting for a watch on the other device.
			cancelVisits()
			h.end("")
		}()
	}
	for {
		select {
		case <-h.done:
			listener.Close()
			answers.Wait()
			return
		case <-stop:
			h.end("its process was told to stop")
		case <-time.After(200 * time.Millisecond):
			h.endWithLease()
		}
	}
}

func (h *holder) endWithLease() {
	h.mu.Lock()
	over := !h.now().Before(h.state.LeaseUntil)
	h.mu.Unlock()
	if over {
		h.end("the keeper's lease ended")
	}
}

func (h *holder) serve(c net.Conn) {
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var o Order
	if err := json.NewDecoder(c).Decode(&o); err != nil || subtle.ConstantTimeCompare([]byte(o.Token), []byte(h.state.Token)) != 1 {
		return // not one of ours
	}
	json.NewEncoder(c).Encode(h.follow(o)) // the caller may be gone, what it asked is done
}

func (h *holder) humanDevice() string {
	for _, x := range h.links {
		select {
		case <-x.lock.human:
			return x.device.Name
		default:
		}
	}
	return ""
}

func (h *holder) humanInput() error {
	var failure error
	for _, x := range h.links {
		if x.gone() {
			failure = x.lock.failure
			break
		}
	}
	// Check every device after observing EOF. Yield closes the connection,
	// and a paired device may already have been released.
	if name := h.humanDevice(); name != "" {
		return &InUse{Verdict{Device: name, InUse: true, Why: []string{"human input"}}}
	}
	return failure
}

func (h *holder) follow(o Order) answer {
	if o.Do == "status" {
		seam.Pause("DEVQ_BEFORE_STATUS")
	}
	h.endWithLease() // nothing is done after it, however late the timer is
	if o.Do != "close" && o.Do != "end" {
		// Expiry releases the locks before publishing the report. Preserve
		// that final reason instead of treating normal EOF as a new failure.
		select {
		case <-h.done:
			return failure(&Ended{h.state.Report})
		default:
		}
		if err := h.humanInput(); err != nil {
			return failure(err)
		}
	}
	if o.Do == "status" { // also while a long order runs
		return answer{}
	}
	if o.Do == "close" {
		return answer{Report: h.end("")}
	}
	h.orders.Lock()
	defer h.orders.Unlock()
	if h.ended {
		return failure(&Ended{h.state.Report})
	}
	var a answer
	var err error
	switch o.Do {
	case "lease":
		h.mu.Lock()
		if h.state.BackfillFor == 0 && o.Until.After(h.state.LeaseUntil) {
			h.state.LeaseUntil = o.Until
		}
		h.mu.Unlock()
	case "playing":
		if run := h.state.current(); run == nil || run.Request != o.Request {
			err = errors.New("playback requires this request's active run")
		}
	case "begin":
		if h.state.Mixed != nil && (len(h.state.Runs) > 0 || o.Request != h.state.Request) {
			err = errors.New("mixed session only allows one run of its reserved request")
		} else {
			a.Run, err = h.begin(o)
		}
	case "end":
		a.Run, err = h.endRun(o.Request)
	case "persist":
		err = h.writeSetting(o.Device, o.Args[0], o.Args[1], o.Args[2], true)
	case "keep":
		err = h.keep(Change{Device: o.Device, What: o.Args[0]})
	case "set":
		err = h.set(o.Device, o.Args[0], o.Args[1], o.Args[2])
	case "pair":
		err = h.pair(o.Device, o.Args[0])
	case "clear", "can-clear", "shared-clear":
		if !slices.Contains(h.state.Apps, o.Args[0]) || service(o.Device, o.Args[0]) {
			err = errors.New("cleanup requires a disposable test app in this session")
		} else if h.state.current() != nil {
			err = errors.New("cannot clear data during an active test")
		} else if err = h.checkCleanup(o.Device, o.Args[0]); err == nil && o.Do != "can-clear" {
			err = h.clear(o.Device, o.Args[0])
		}
	case "did":
		err = h.did(Change{Device: o.Device, What: o.Args[0], Undo: o.Args[1]})
	default:
		err = fmt.Errorf("the session does not know %q; was devq updated while it was open?", o.Do)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err = errors.Join(err, h.state.save()); err != nil {
		return failure(err)
	}
	return a
}

func (h *holder) on(name string) (*hold, error) {
	for _, x := range h.links {
		if x.device.Name == name {
			return x, nil
		}
	}
	return nil, fmt.Errorf("the session does not hold %s", name)
}

// change notes a change, on the device first: it must know the way back before
// anything changes.
func (h *holder) change(x *hold, c Change) error {
	if c.Undo != "" {
		if err := x.lock.order("undo "+c.Undo, 10*time.Second); err != nil {
			return fmt.Errorf("nothing was changed, because the way back could not be noted: %w", err)
		}
	}
	h.mu.Lock()
	h.state.Changes = append(h.state.Changes, c)
	h.mu.Unlock()
	return nil
}

func (h *holder) keep(c Change) error {
	if _, err := h.on(c.Device); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Persistent = append(h.state.Persistent, c)
	return h.state.save()
}

func (h *holder) set(name, space, key, value string) error {
	return h.writeSetting(name, space, key, value, false)
}

func (h *holder) writeSetting(name, space, key, value string, persist bool) error {
	x, err := h.on(name)
	if err != nil {
		return err
	}
	get := "settings get " + space + " " + quote(key)
	old, err := x.shell(get)
	if err != nil {
		return err
	}
	c := Change{Device: name, What: fmt.Sprintf("%s %s, was %s", space, key, old), Check: get, Want: old}
	if old == "null" {
		c.Undo = "settings delete " + space + " " + quote(key)
	} else {
		c.Undo = "settings put " + space + " " + quote(key) + " " + quote(old)
	}
	// Set again, it still goes back to its first value, which is noted.
	temporary := slices.ContainsFunc(h.state.Changes, func(o Change) bool { return o.Device == name && o.Check == get })
	if persist {
		if temporary || (space == "secure" && key == "default_input_method") {
			return errors.New("this session already restores that setting")
		}
		if err := h.keep(Change{Device: name, What: space + " " + key}); err != nil {
			return err
		}
	} else if !temporary {
		if err := h.change(x, c); err != nil {
			return err
		}
	}
	if _, err := x.shell("settings put " + space + " " + quote(key) + " " + quote(value)); err != nil {
		return err
	}
	if got, err := x.shell(get); err != nil {
		return err
	} else if got != value {
		return fmt.Errorf("%s did not take it: %s %s is %s", name, space, key, got)
	}
	return nil
}

func (h *holder) clear(name, app string) error {
	x, err := h.on(name)
	if err != nil {
		return err
	}
	if err := h.change(x, Change{Device: name, What: "the data of " + app}); err != nil {
		return err
	}
	out, err := x.shell("pm clear " + app)
	if err == nil && !strings.Contains(out, "Success") {
		err = fmt.Errorf("%s did not clear %s: %s", name, app, out)
	}
	return err
}

func (h *holder) did(c Change) error {
	x, err := h.on(c.Device)
	if err != nil {
		return err
	}
	return h.change(x, c)
}

// end closes the session, once, and returns its report. After a drop the device
// puts itself back; there is no way to see that from here.
func (h *holder) end(early string) *Report {
	h.orders.Lock()
	defer h.orders.Unlock()
	if h.ended {
		return h.state.Report
	}
	for _, x := range h.links {
		if x.gone() {
			early = x.lock.reason(x.device.Name)
		}
	}
	if name := h.humanDevice(); name != "" {
		early = "human input on " + name
	}
	h.ended = true
	h.stopWatch()
	h.mu.Lock()
	report := h.state.report(h.now(), early)
	changes := h.state.Changes
	h.mu.Unlock()
	seam.Pause("DEVQ_BEFORE_RESTORE")
	for _, x := range h.links {
		if err := h.stopAgent(x); err != nil {
			report.Left = append(report.Left, fmt.Sprintf("the agent-device daemon of %s on this machine: %v", x.device.Name, err))
		}
		if x.gone() {
			report.lost(changes, x.device.Name)
			continue
		}
		h.putBack(x, changes, report)
	}
	if err := h.stopLane(); err != nil {
		report.Left = append(report.Left, err.Error())
	}
	// Remember failures before normal release produces EOF on every lock.
	var failures []string
	for _, x := range h.links {
		if x.gone() {
			failures = append(failures, x.lock.reason(x.device.Name))
		}
	}
	if err := h.release(); err != nil {
		report.Left = append(report.Left, err.Error())
	}
	// A person can take over while we are putting the devices back.
	if name := h.humanDevice(); name != "" {
		report.EndedEarly = "human input on " + name
	}
	for _, reason := range failures {
		if reason != report.EndedEarly {
			report.Left = append(report.Left, reason)
		}
	}
	seam.Pause("DEVQ_BEFORE_REPORT")
	h.mu.Lock()
	h.state.Report = report
	err := h.state.save()
	h.mu.Unlock()
	if err != nil {
		fmt.Fprintln(h.problem, "the report was not saved:", err)
	}
	close(h.done)
	return report
}

func (x *hold) gone() bool {
	select {
	case <-x.lock.failed:
		return true
	default:
		return false
	}
}

func (x *hold) restore(c Change) error {
	if c.Undo == "" {
		return errors.New("there is no way back")
	}
	if _, err := x.shell(c.Undo); err != nil || c.Check == "" {
		return err
	}
	now, err := x.shell(c.Check)
	if err == nil && now != c.Want {
		return fmt.Errorf("it is %s", now)
	}
	return err
}

// putBack undoes the changes on one device, last first, and ends what still runs
// there.
func (h *holder) putBack(x *hold, changes []Change, report *Report) {
	name := x.device.Name
	fail := func(what string, err error) {
		report.NotPutBack = append(report.NotPutBack, Loss{name, what, err.Error()})
	}
	for _, app := range slices.Concat(h.state.Apps, helpers) {
		if x.stays(app) {
			continue
		}
		if _, err := x.shell("am force-stop " + app); err != nil {
			why, _, _ := strings.Cut(err.Error(), "\n") // the rest is a stack trace
			report.Left = append(report.Left, fmt.Sprintf("%s on %s: %s", app, name, why))
		}
	}
	get := "settings get secure default_input_method"
	if now, err := x.shell(get); err != nil {
		fail("the keyboard", err)
	} else if now != x.keyboard && x.keyboard != "" && x.keyboard != "null" {
		changes = append([]Change{{name, "the keyboard", "settings put secure default_input_method " + quote(x.keyboard), get, x.keyboard}}, changes...)
	}
	for _, c := range slices.Backward(changes) {
		if c.Device != name {
			continue
		}
		if err := x.restore(c); err != nil {
			fail(c.What, err)
			continue
		}
		report.PutBack = append(report.PutBack, name+": "+c.What)
	}
	for _, err := range x.sweep() {
		report.Left = append(report.Left, fmt.Sprintf("%s: %v", name, err))
	}
}

// sweep ends the shell's processes that began during the session and returns
// those that remain.
func (x *hold) sweep() []error {
	fresh := func() ([]process, bool, error) {
		s, err := x.look()
		if err != nil {
			return nil, false, err
		}
		return slices.DeleteFunc(s.ps, func(p process) bool {
			return p.user != "shell" || strings.Contains(p.args, ": devq-") || strings.Contains(p.args, "adbd") || strings.HasPrefix(p.args, "ps ") ||
				slices.Contains(x.before, p)
		}), len(s.peers) > x.own(), nil
	}
	left, others, err := fresh()
	if err != nil {
		return []error{fmt.Errorf("cannot see what still runs: %w", err)}
	}
	if len(left) > 0 && !others { // they may belong to another client
		for _, p := range left {
			if _, err := x.shell("kill " + p.pid); err != nil {
				fmt.Fprintln(x.log, "kill:", err) // it may just have ended; the next look tells
			}
		}
		time.Sleep(200 * time.Millisecond)
		if left, _, err = fresh(); err != nil {
			return []error{fmt.Errorf("cannot see what still runs: %w", err)}
		}
	}
	var errs []error
	for _, p := range left {
		errs = append(errs, fmt.Errorf("process %s, %s", p.pid, p.args))
	}
	return errs
}

// own is how many connections to the device's adb are this session's.
func (l *link) own() int {
	if l.USB {
		return 0
	}
	return 1
}

// release gives the devices back.
func (h *holder) release() error {
	var failure error
	for _, x := range h.links {
		if x.lock != nil {
			if err := x.lock.drop(h.now()); err != nil {
				failure = errors.Join(failure, fmt.Errorf("%s: release lock: %w", x.device.Name, err))
			}
		}
		x.stop()
	}
	return failure
}

// stopAgent ends the agent-device daemon of the device's session, if one runs.
func (h *holder) stopAgent(x *hold) error {
	dir := agentDir(x.dir)
	if _, err := os.Stat(filepath.Join(dir, "daemon.json")); err != nil {
		return nil
	}
	if len(h.state.Agent) == 0 {
		return errNoAgent
	}
	cmd := exec.Command(h.state.Agent[0], append(slices.Clone(h.state.Agent[1:]), "daemon", "stop", "--state-dir", dir)...)
	cmd.Env = append(x.command(context.Background()).Env, "AGENT_DEVICE_STATE_DIR="+dir)
	cmd.WaitDelay = time.Second
	proc.Hide(cmd)
	timer := time.AfterFunc(90*time.Second, func() { cmd.Process.Kill() })
	defer timer.Stop()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
