package command

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/autostart"
	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/guard"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
	"github.com/YgorPerez/devq/internal/taildrop"
	"github.com/YgorPerez/devq/internal/userpath"
)

const doctorAbout = `say what is wrong with devq on this machine and how to mend it; changes nothing;
      exit code 1 when there is a problem. Run it from an agent of each T3 server here.
      --devices also contacts the devices of this machine's keepers;
      --rebuild replaces a damaged local copy of the queue with a new one`

// checkup prints one line for each thing it looked at.
type checkup struct {
	env
	devq     string // how the caller starts it
	home     string
	here     string
	machine  *guard.Installed // or nil
	settings *watchSettings   // or nil
	problems int
}

func (c *checkup) ok(format string, args ...any) {
	fmt.Fprintf(c.stdout, "ok       %s\n", inOneLine(format, args...))
}

func (c *checkup) bad(fix, format string, args ...any) {
	c.problems++
	fmt.Fprintf(c.stdout, "PROBLEM  %s\n         Fix: %s\n", inOneLine(format, args...), fix)
}

func inOneLine(format string, args ...any) string {
	const limit = 600 // git can say a lot about a damaged copy
	line := strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ")
	if len(line) > limit {
		line = strings.ToValidUTF8(line[:limit], "") + " ..."
	}
	return line
}

func doctor(e env, args []string) error {
	flags := newFlags()
	devices := flags.Bool("devices", false, "")
	rebuild := flags.Bool("rebuild", false, "")
	if _, err := parse(flags, args); err != nil {
		return err
	}
	c := &checkup{env: e, devq: guard.Devq()}
	var err error
	if c.home, err = dirs.Settings(); err != nil {
		return err
	}
	if c.here, err = thisMachine(); err != nil {
		return err
	}
	if c.machine, err = guard.ReadInstalled(); err != nil {
		return err
	}
	var settingsErr error
	c.settings, settingsErr = readWatchSettings()
	c.program()
	c.tailnet()
	s := c.queue(*rebuild)
	c.guards()
	if settingsErr != nil {
		c.bad("mend the file, or "+c.devq+" install --settings with a new one", "the watcher's settings cannot be read: %v", settingsErr)
	} else {
		c.watcher(s)
	}
	if *devices {
		c.devices()
	}
	if c.problems > 0 {
		return exitError{exitFailed, fmt.Sprintf("problems found: %d", c.problems)}
	}
	return nil
}

// version is the commit this program was built from.
func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value[:min(12, len(s.Value))]
			}
		}
	}
	return "unknown"
}

func (c *checkup) program() {
	if c.machine == nil {
		c.bad(c.devq+" install --role primary, standby or requester", "devq is not installed on this machine")
		return
	}
	self, err := os.Executable()
	if err != nil {
		c.bad("run the installed devq", "this program cannot find itself: %v", err)
		return
	}
	mine, err := hashOf(self)
	installed, otherErr := hashOf(c.machine.Program)
	if otherErr == nil {
		c.ok("installed build SHA-256 %s, role: %s", installed, c.machine.Role)
	}
	switch {
	case err != nil:
		c.bad("run the installed devq", "this program cannot be read: %v", err)
	case otherErr != nil:
		c.bad("download devq and run its install, see the README", "the installed program is gone: %v", otherErr)
	case mine != installed:
		c.bad("run this one's install, or the installed one's doctor", "this devq, %s, is not the installed one, %s", self, c.machine.Program)
	default:
		c.ok("devq %s is installed as %s, %s", version(), c.machine.Role, c.machine.Program)
	}
	if c.devq == "devq" {
		c.ok("devq is on this PATH")
		return
	}
	fix := "start the program that gave this PATH again, such as T3 Code"
	if has, known, err := userpath.Has(filepath.Dir(c.machine.Program)); err != nil || known && !has {
		fix = c.devq + " install"
	} else if !known {
		fix = "put its folder on that PATH"
	}
	c.bad(fmt.Sprintf("%s. If a script fixes that PATH, use %s install --bin with a folder that is on it. Until then %s works", fix, c.devq, c.devq),
		"%s is not on the PATH of this shell", filepath.Dir(c.machine.Program))
	if other, err := exec.LookPath("devq"); err == nil {
		c.bad("delete it", "another devq comes first on PATH: %s", other)
	}
}

func (c *checkup) tailnet() {
	found, sure, err := taildrop.Self(c.here)
	switch {
	case err != nil:
		c.bad("start Tailscale and sign in", "results cannot travel to or from this machine: %v", err)
		return
	case !found:
		c.bad(c.devq+" install --machine "+sure, "devq calls this machine %s, but it is %s on the tailnet, so its results do not find it", c.here, sure)
	default:
		c.ok("this machine is %s on the tailnet", c.here)
	}
	if _, err := taildrop.List(0); err != nil {
		fix := "see that Tailscale runs"
		if runtime.GOOS != "windows" {
			fix = "sudo tailscale set --operator=$USER"
		}
		c.bad(fix, "devq fetch cannot take what arrives: %v", err)
	} else {
		c.ok("devq fetch can take what arrives")
	}
}

// queue returns nil when the queue cannot be reached.
func (c *checkup) queue(rebuild bool) *store.Store {
	if _, err := exec.LookPath("git"); err != nil {
		c.bad("install Git", "%v", err)
		return nil
	}
	s, err := store.Inspect()
	if err != nil {
		c.bad("mend or delete the file it names, then "+c.devq+" install", "%v", err)
		return nil
	}
	damage := s.CheckCopy()
	if damage != nil && rebuild {
		if err := s.Rebuild(); err != nil {
			c.bad("mend the connection first, then repeat", "the damaged copy of the queue could not be replaced: %v", err)
		} else if damage = s.CheckCopy(); damage == nil {
			c.ok("the local copy of the queue was damaged and is new now")
		}
	} else if damage == nil {
		c.ok("the local copy of the queue is whole")
	}
	if damage != nil {
		c.bad(c.devq+" doctor --rebuild", "%v", damage)
	}
	head, err := s.Reach()
	if err != nil {
		c.bad("check the network, and sign the queue's account in with gh auth login", "%v", err)
		return nil
	}
	c.ok("the queue answers, and the login of its account works")
	if c.keepers() {
		c.leases(s, head)
	}
	return s
}

func (c *checkup) leases(s *store.Store, head string) {
	q, err := s.Snapshot(head)
	if err != nil {
		c.bad("check the queue with devq list", "cannot inspect leases: %v", err)
		return
	}
	if q == nil {
		c.ok("leases unknown: the local copy has not caught up with the queue")
		return
	}
	now, err := clock.Now()
	if err != nil {
		c.bad("check the clock", "%v", err)
		return
	}
	for _, r := range q.Requests {
		if r.State != request.Running || r.Run == nil || !strings.EqualFold(r.Run.Machine, c.here) {
			continue
		}
		last := "unknown"
		if at, err := s.LastRenewal(r.ID); err != nil {
			c.bad("check the local queue history", "cannot read renewal of request %d: %v", r.ID, err)
		} else if !at.IsZero() {
			last = at.UTC().Format(time.RFC3339)
		}
		line := fmt.Sprintf("request %d on %s, lease until %s, last renewal: %s", r.ID, r.KeeperDevice(), r.Run.LeaseUntil.UTC().Format(time.RFC3339), last)
		if !now.Before(r.Run.LeaseUntil) {
			c.bad("check keeper recovery in "+filepath.Join(c.home, "watch.log"), "expired lease: %s", line)
		} else {
			c.ok("%s", line)
		}
	}
}

func (c *checkup) guards() {
	if err := device.Problem(); err != nil {
		c.bad("mend or delete the file it names", "what install was told about the devices cannot be read: %v", err)
	}
	known, err := guard.Known()
	if err != nil {
		c.bad("mend or delete the file it names, then "+c.devq+" install", "%v", err)
		return
	}
	paths := slices.Clone(known)
	for _, path := range guard.Found() {
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	guarded, found := 0, 0
	for _, path := range paths {
		s := guard.Look(path, slices.Contains(known, path))
		if s.Gone {
			continue
		}
		found++
		if s.Bad || s.Old {
			c.bad(c.devq+" install", "%s: %s", s.Path, s.Text)
		} else {
			guarded++
			c.ok("%s: %s", s.Path, s.Text)
		}
	}
	fmt.Fprintf(c.stdout, "info     guard coverage: %d/%d adb paths\n", guarded, found)
	if found == 0 && c.keepers() {
		c.bad("install the Android platform-tools, then "+c.devq+" install", "there is no adb here, and keepers need one")
	} else if found == 0 {
		c.ok("there is no adb here, so no guard is needed")
	}
	lifted, err := guard.Lifted(device.Names())
	if err != nil {
		c.bad("mend or delete the file it names, then "+c.devq+" install", "%v", err)
	}
	for _, line := range lifted {
		c.ok("%s", line)
	}
}

// keepers says whether this machine is meant to have some.
func (c *checkup) keepers() bool {
	return c.settings != nil || c.machine != nil && c.machine.Role != roleRequester
}

func (c *checkup) watcher(s *store.Store) {
	if !c.keepers() {
		if c.machine != nil {
			c.ok("policy: requester only, watcher and keeper model: not applicable")
		}
		return
	}
	if c.settings == nil {
		c.bad(c.devq+" install --settings with the threads of the keepers, see the README", "the watcher has no settings")
		return
	}
	if err := c.settings.check(); err != nil {
		c.bad("give what is missing with "+c.devq+" install --settings", "the watcher's settings are wrong: %v", err)
	} else {
		c.threads()
	}
	if err := autostart.Check(); err != nil {
		c.bad(c.devq+" install", "%v", err)
	} else {
		c.ok("the watcher starts when you sign in")
	}
	r, err := watching(c.home)
	if err != nil {
		c.bad("mend or delete the file it names, then "+c.devq+" install", "%v", err)
		return
	}
	if r == nil {
		c.bad(c.devq+" install; if it does not stay up, read "+filepath.Join(c.home, "watch.log"), "the watcher does not run")
		return
	}
	if c.machine != nil {
		if want, err := wantRunning(c.home, c.machine.Program); err != nil {
			c.bad(c.devq+" install", "whether the running watcher has the installed devq and settings could not be checked: %v", err)
		} else if r.Program != want.Program || r.Settings != want.Settings {
			c.bad(c.devq+" install", "the watcher runs with an older devq or older settings")
		} else {
			c.ok("the watcher runs")
		}
	}
	if s != nil {
		c.signs(s)
	}
}

// signs looks at the signs of life that the queue has.
func (c *checkup) signs(s *store.Store) {
	now, err := clock.Now()
	if err != nil {
		c.bad("mend or delete the file it names, then "+c.devq+" install", "%v", err)
		return
	}
	log := filepath.Join(c.home, "watch.log")
	primary := c.settings.StandbyFor
	if primary != "" {
		if name, err := store.SignName(primary); err != nil || s.Signs()[name] == "" {
			c.bad(fmt.Sprintf("check the name with devq doctor on the primary and give it with %s install --standby-for; or start the watcher there", c.devq),
				"%s, which this machine stands in for, has never given a sign of life", primary)
		} else {
			c.ok("%s, which this machine stands in for, is known to the queue", primary)
		}
	}
	name, err := store.SignName(c.here)
	if err != nil {
		c.bad(c.devq+" install --machine", "%v", err)
		return
	}
	sign, err := s.OwnSign(name)
	switch {
	case err != nil:
		c.bad("read "+log+"; right after a new copy of the queue, wait a few minutes", "the watcher's sign of life could not be checked: %v", err)
	case primary != "" && (sign == nil || !sign.Standby || !sign.Serves):
		c.ok("standby waiting for %s", primary)
	case sign == nil:
		c.bad("read "+log+"; right after a start, wait a minute", "the queue has no sign of life of this machine's watcher")
	case now.Sub(sign.At) > takeoverAfter:
		c.bad("read "+log, "the watcher's last sign of life is from %s", sign.At.Format(timeStamp+" MST"))
	default:
		if primary != "" {
			c.ok("standby serving for %s on %s", primary, cmp.Or(strings.Join(sign.Only, ", "), "all devices"))
		}
		c.ok("the watcher's last sign of life: %s", sign.At.UTC().Format(time.RFC3339))
		for _, d := range sign.Stuck {
			c.bad("read "+log, "the keeper of %s does not wake", d)
		}
		for _, d := range slices.Sorted(maps.Keys(sign.Away)) {
			c.bad("turn it on and check its network", "the watcher does not reach %s: %s", d, sign.Away[d])
		}
	}
}

// threads asks T3 Code about the keepers' and the Owner's threads. It sends none
// of them anything, and names them by their device only.
func (c *checkup) threads() {
	t3 := c.settings.server()
	if fresh, err := t3.KnowsFresh(); err != nil {
		c.bad("give the right t3 with "+c.devq+" install --settings", "%v", err)
		return
	} else if !fresh {
		c.bad("update T3 Code", "this t3 cannot start a fresh session (thread send --fresh), so no keeper can be woken")
	} else {
		c.ok("t3 can start a fresh session (policy: fresh sessions for keeper wakes, any model or effort)")
	}
	const keeperOf = "the keeper of "
	threads := map[string]string{"the Owner": c.settings.Owner}
	for name, thread := range c.settings.Keepers {
		threads[keeperOf+name] = thread
	}
	for _, who := range slices.Sorted(maps.Keys(threads)) {
		if err := t3.HasThread(threads[who]); err != nil {
			c.bad("start T3 Code; if the thread is gone, give another with "+c.devq+" install --settings", "the thread of %s: %v", who, err)
		} else {
			c.ok("the thread of %s exists", who)
			if name, is := strings.CutPrefix(who, keeperOf); is {
				model, effort, err := t3.Runs(threads[who])
				if err != nil {
					c.bad("look in T3 Code at the keeper thread configuration", "the model of the keeper of %s could not be checked: %v", name, err)
				} else {
					c.ok("the keeper of %s runs on %s with effort %s", name, model, cmp.Or(effort, "unknown"))
				}
			}
		}
	}
}

// identity compares what the guard knows of a device with what it says itself.
func (c *checkup) identity(name string, says device.Identity) {
	known, _ := device.Find(name)
	if says.Serial == "" || says.Model == "" {
		c.bad("read ro.serialno and ro.product.model on the device by hand", "%s does not say its serial and model, so what the guard knows of it could not be checked", name)
		return
	}
	if strings.EqualFold(says.Serial, known.Serial) && says.Model == known.Model {
		c.ok("the guard knows %s by its serial and model", name)
		return
	}
	fix, err := json.Marshal(map[string]any{"devices": map[string]device.Identity{name: says}})
	if err != nil {
		c.bad("report this", "%s: %v", name, err)
		return
	}
	c.bad(fmt.Sprintf("on every machine, %s install --settings with %s", c.devq, fix),
		"%s says it is %s, %s, but the guard knows it as %s, %s", name, says.Serial, says.Model, cmp.Or(known.Serial, "no serial"), cmp.Or(known.Model, "no model"))
}

// devices contacts each device that has a keeper here, in the way in-use does.
func (c *checkup) devices() {
	if c.settings == nil {
		c.ok("no keeper works on this machine, so no device was contacted")
		return
	}
	for _, name := range slices.Sorted(maps.Keys(c.settings.Keepers)) {
		v, err := lookAt(c.env, name)
		var exit exitError
		switch {
		case err == nil && v.InUse:
			c.ok("%s can be reached; a person uses it", name)
			c.identity(name, v.Says)
		case err == nil:
			c.ok("%s can be reached and is free", name)
			c.identity(name, v.Says)
		case errors.As(err, &exit) && (exit.code == exitHeld || exit.code == exitInUse):
			c.ok("%s was left alone: %v", name, err)
		default:
			c.bad("turn it on, check its network and that it allows debugging", "%v", err)
		}
	}
}
