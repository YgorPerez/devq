package session

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/seam"
)

var (
	// lookEvery is how often a watched run counts the device's adb clients. It is
	// well under the 40 seconds after which the script on the device gives up.
	lookEvery = seam.Duration("DEVQ_LOOK_EVERY", 10*time.Second, 30*time.Second)
	// lookLimit is how long the device may take to answer one. A watch that takes
	// longer sees nothing, so the run is not watched.
	lookLimit = seam.Duration("DEVQ_LOOK_LIMIT", 20*time.Second, time.Minute)
)

// The device writes a line to its events log whenever an activity comes to the
// front: am_ up to Android 10, wm_ after it.
const frontEvents = "-v epoch -s am_set_resumed_activity wm_set_resumed_activity"

// watchScript sends those lines as they are written, and the connections to the
// device's adb whenever the session asks. Between two lines it sleeps.
const watchScript = `: devq-watch
trap '' HUP PIPE
logcat -b events -T 1 ` + frontEvents + ` </dev/null &
while read -r -t 40 x; do echo NET; NETS; ` + visited + `; echo END; done
kill $!`

type watch struct {
	*dialogue
	stop chan struct{}
	over chan struct{} // closed when nothing more is noted
	ok   bool          // it lasted; read after over
}

// begin starts a run: looks at the device once, and then watches it unless the
// run is quiet.
func (h *holder) begin(o Order) (*Run, error) {
	h.mu.Lock()
	open := h.state.current()
	h.mu.Unlock()
	if open != nil {
		return nil, fmt.Errorf("the run of request %d has not ended: devq session end %d", open.Request, open.Request)
	}
	if err := h.allow(o.Apps); err != nil {
		return nil, err
	}
	run := &Run{Request: o.Request, Quiet: o.Quiet, BeganAt: h.now()}
	for _, x := range h.links {
		s, err := x.look()
		if err != nil {
			return nil, err
		}
		x.began, x.ahead = s.clock, h.now().Sub(s.clock)
		h.check(x, s, run)
	}
	h.mu.Lock()
	h.state.Runs = append(h.state.Runs, run)
	h.mu.Unlock()
	if !o.Quiet {
		for _, x := range h.links {
			if err := h.startWatch(x, run); err != nil {
				h.see(run, x, notWatched, err.Error(), h.now())
			}
		}
	}
	return h.copyOf(run), nil
}

func (h *holder) endRun(request int) (*Run, error) {
	h.mu.Lock()
	run := h.state.current()
	h.mu.Unlock()
	if run == nil {
		return nil, fmt.Errorf("no run has begun: devq session begin %d", request)
	}
	if run.Request != request {
		return nil, fmt.Errorf("the run that has begun is that of request %d", run.Request)
	}
	watched := h.stopWatch()
	for _, x := range h.links {
		if !watched[x] {
			h.readBack(x, run)
		}
		s, err := x.look()
		if err != nil {
			h.see(run, x, "no answer at the end", err.Error(), h.now())
			continue
		}
		h.check(x, s, run)
	}
	h.mu.Lock()
	now := h.now()
	run.EndedAt = &now
	h.mu.Unlock()
	return h.copyOf(run), nil
}

func (h *holder) copyOf(run *Run) *Run {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := *run
	c.Saw, c.Notes = slices.Clone(run.Saw), slices.Clone(run.Notes)
	return &c
}

func (h *holder) see(run *Run, x *hold, what, detail string, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	before := len(run.Saw)
	run.saw(Sighting{at, x.device.Name, what, detail})
	if len(run.Saw) > before && slices.Contains(h.state.Runs, run) {
		if err := h.state.save(); err != nil {
			fmt.Fprintln(h.problem, "the sighting was not saved:", err)
		}
	}
}

func (h *holder) note(run *Run, format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if text := fmt.Sprintf(format, args...); !slices.Contains(run.Notes, text) {
		run.Notes = append(run.Notes, text)
	}
}

// allowed says whether an app may be in front or play during a test.
func (h *holder) allowed(x *hold, name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return name == x.home || slices.Contains(h.state.Apps, name) || slices.Contains(harmless, name) || slices.Contains(helpers, name) ||
		strings.HasSuffix(name, ".permissioncontroller") || strings.HasSuffix(name, ".packageinstaller")
}

const (
	otherApp    = "another app in front"
	otherClient = "another adb client"
	notWatched  = "the run was not watched" // so nobody knows what it did not see
)

// check notes everything in one look that is not the test's own.
func (h *holder) check(x *hold, s *sight, run *Run) {
	now := h.now()
	for _, activity := range s.front {
		if !h.allowed(x, packageOf(activity)) {
			h.see(run, x, otherApp, activity, now)
		}
	}
	playing := slices.Clone(s.playing)
	if len(s.sound) > 0 {
		playing = append(playing, x.names(s.sound)...)
	}
	for _, name := range playing {
		if !h.allowed(x, name) {
			h.see(run, x, "another app playing", name, now)
		}
	}
	if s.call {
		h.see(run, x, "a phone call", "ringing or in progress", now)
	}
	for _, p := range s.ps {
		if strings.Contains(p.args, "scrcpy") {
			h.see(run, x, "a mirror", p.args[:min(len(p.args), 120)], now)
		}
	}
	h.checkPeers(x, s.peers, s.visit, run)
}

func (h *holder) checkPeers(x *hold, peers []string, visit bool, run *Run) {
	h.mu.Lock()
	known := slices.ContainsFunc(run.Saw, func(s Sighting) bool { return s.Device == x.device.Name && s.What == otherClient })
	h.mu.Unlock()
	if len(peers) == x.own()+1 && !visit && !known {
		// Held must verify the hardware after connecting and before marking
		// its visit. Keep the original sighting even if the peer disconnects.
		visit = h.confirmVisit(x, run)
	}
	switch {
	case visit && len(peers) == x.own()+1:
	case len(peers) > x.own():
		h.see(run, x, otherClient, fmt.Sprintf("%d are connected, this session is %d of them: %s", len(peers), x.own(), join(peers)), h.now())
	case len(peers) < x.own():
		h.note(run, "%s does not show who is connected to its adb", x.device.Name)
	}
}

func (h *holder) confirmVisit(x *hold, run *Run) bool {
	limit := seam.Duration("DEVQ_VISIT_LIMIT", 10*time.Second, 2*time.Minute)
	ctx, cancel := context.WithTimeout(h.visits, limit)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
		out, err := x.adbContext(ctx, "-s", x.Serial, "shell", "-T", ": devq-visited\n"+visited)
		if err != nil {
			if h.visits.Err() != nil {
				return false
			}
			h.note(run, "%s could not confirm a visit: %v", x.device.Name, err)
		} else if out == "VISIT" {
			return true
		}
	}
}

// checkEvent notes an activity that came to the front at that time.
func (h *holder) checkEvent(x *hold, line string, run *Run) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return
	}
	at, ok := stamp(f[0])
	if !ok {
		return // "--------- beginning of events"
	}
	activity := component.FindString(line)
	if activity == "" || !at.After(x.began) || h.allowed(x, packageOf(activity)) {
		return
	}
	h.see(run, x, otherApp, activity, x.here(at))
}

// here is a time of the device by this machine's clock.
func (x *hold) here(at time.Time) time.Time { return at.Add(x.ahead).Truncate(time.Second).UTC() }

func (h *holder) startWatch(x *hold, run *Run) error {
	d, err := x.talk(strings.Replace(watchScript, "NETS", x.netScript(), 1))
	if err != nil {
		return err
	}
	w := &watch{dialogue: d, stop: make(chan struct{}), over: make(chan struct{})}
	x.watch = w
	ready := make(chan struct{})
	go h.follows(x, w, run, ready)
	select {
	case <-ready:
	case <-w.over: // it noted why
	}
	return nil
}

func (h *holder) follows(x *hold, w *watch, run *Run, ready chan struct{}) {
	defer close(w.over)
	var peers []string
	inNet, visit, first := false, false, true
	next := time.After(0)
	var late <-chan time.Time // runs while a look has no answer
	for {
		select {
		case line, open := <-w.lines:
			switch {
			case !open:
				h.see(run, x, notWatched, "the watch broke off", h.now())
				return
			case line == "NET":
				inNet, visit, peers = true, false, nil
			case line == "END":
				inNet, late = false, nil
				h.checkPeers(x, peersIn(peers), visit, run)
				if first {
					first = false
					close(ready)
				}
			case inNet && line == "VISIT":
				visit = true
			case inNet && strings.Contains(line, " 01 ") && !strings.Contains(line, "_activity"):
				peers = append(peers, line)
			default:
				h.checkEvent(x, line, run)
			}
		case <-next:
			w.say("look") // when it fails the lines end
			next = time.After(lookEvery)
			if late == nil {
				late = time.After(lookLimit)
			}
		case <-late:
			h.see(run, x, notWatched, fmt.Sprintf("the device did not answer the watch for %v", lookLimit), h.now())
			return
		case <-w.stop:
			w.ok = true
			return
		}
	}
}

// stopWatch ends the watches and says which devices were watched to the end.
func (h *holder) stopWatch() map[*hold]bool {
	watched := map[*hold]bool{}
	for _, x := range h.links {
		if x.watch == nil {
			continue
		}
		close(x.watch.stop)
		<-x.watch.over
		x.watch.finish(5 * time.Second)
		watched[x] = x.watch.ok
		x.watch = nil
	}
	return watched
}

// readBack reads from the device's own log what came to the front during a run
// that nobody watched.
func (h *holder) readBack(x *hold, run *Run) {
	oldest, err := x.shell("logcat -b events -d -v epoch -m 1")
	if err == nil {
		var out string
		if out, err = x.shell(fmt.Sprintf("logcat -b events -d -T %d.000 %s", x.began.Unix(), frontEvents)); err == nil {
			for line := range strings.Lines(out) {
				h.checkEvent(x, strings.TrimSpace(line), run)
			}
		}
	}
	if err != nil {
		h.note(run, "cannot read what came to the front on %s: %v", x.device.Name, err)
		return
	}
	for line := range strings.Lines(oldest) {
		if first, ok := stamp(strings.Fields(line + " ?")[0]); ok {
			if first.After(x.began) {
				h.note(run, "the log of %s begins at %s; nothing earlier was watched", x.device.Name, x.here(first).Format(time.RFC3339))
			}
			return
		}
	}
	h.note(run, "%s keeps no log of what comes to the front", x.device.Name)
}

func join(texts []string) string { return strings.Join(texts, "; ") }
