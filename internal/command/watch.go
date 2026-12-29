package command

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/filelock"
	"github.com/YgorPerez/devq/internal/guard"
	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
	"github.com/YgorPerez/devq/internal/t3"
)

// The first group is measured in watched time.
const (
	passEvery     = 30 * time.Second
	signEvery     = 3 * time.Minute  // between two signs of life
	takeoverAfter = 10 * time.Minute // of the primary's silence
	leaseGrace    = 3 * time.Minute  // for a keeper to renew a lease that ended
	answerIn      = 10 * time.Minute // for a woken keeper to claim a batch
	refusedLimit  = 10 * time.Minute // of T3 refusing to wake a keeper, before the Owner hears of it
	awayLimit     = 30 * time.Minute // of a device out of reach that a request needs
	undelivered   = time.Hour        // of failing to send results
	wakeAgain     = time.Hour        // between the wakes of a keeper the Owner knows is stuck

	guardLimit = 5 * time.Minute // of a guard that cannot be put back; an SDK update may be at work

	lostLimit = 2 * time.Hour   // of a queue that cannot be reached
	sendEvery = 5 * time.Minute // between two looks for results to send
	lookAgain = 2 * time.Minute // at a device that was in use
	callAgain = 5 * time.Minute // at one that was out of reach, which can take most of a minute

	nap = 5 * time.Minute // a longer gap between two passes means that this machine slept
)

// watchState is what the watcher remembers when it is killed.
//
// It measures with watched time, which only runs from one successful look at the
// queue to the next. A machine that slept, was off or had no network has watched
// nothing in that time, so it neither takes over nor gives up on a keeper that
// had no chance to speak. No two machines' clocks are compared.
type watchState struct {
	PendingConnections []store.Event             `json:"pending_connections,omitempty"`
	Recovery           map[string]store.Incident `json:"recovery,omitempty"`
	Watched            time.Duration             `json:"watched"`
	Lost               time.Duration             `json:"lost"` // how long the queue has been out of reach
	Signs              map[string]seenSign       `json:"signs"`
	Late               map[int]lateLease         `json:"late"`              // by request
	Keepers            map[string]*woken         `json:"keepers"`           // by device
	Problems           map[problem]*trouble      `json:"problems"`          // what the Owner knows or will hear
	Away               map[string]string         `json:"away"`              // the devices out of reach, and why
	Refused            *time.Duration            `json:"refused,omitempty"` // since when T3 has taken no message at all
	Mute               bool                      `json:"mute"`              // nor the last alert
	Said               store.Sign                `json:"said"`              // this machine's own last sign
	SaidAt             time.Duration             `json:"said_at"`
}

// seenSign is the last sign of another machine.
type seenSign struct {
	Recovery map[string]store.Incident `json:"recovery,omitempty"`
	Commit   string                    `json:"commit"`
	Since    time.Duration             `json:"since"`
	Behind   time.Duration             `json:"behind"` // how far its clock is behind ours
	Stuck    []string                  `json:"stuck,omitempty"`
	Mute     bool                      `json:"mute,omitempty"`
}

type lateLease struct {
	Until time.Time     `json:"until"`
	Since time.Duration `json:"since"`
}

// woken is a keeper that was woken and has not yet done its work.
type woken struct {
	For     int           `json:"for"`   // the request it was woken for
	Times   int           `json:"times"` // it was woken without finishing a block since
	At      time.Duration `json:"at"`
	Claimed bool          `json:"claimed"` // somebody took a batch since then
	Broke   bool          `json:"broke"`   // and that keeper went silent
}

type trouble struct {
	deferOwner bool
	Pending    bool          `json:"pending,omitempty"`
	Since      time.Duration `json:"since"`
	After      time.Duration `json:"after"` // how long it may last before the Owner hears of it
	Text       string        `json:"text"`
	Told       bool          `json:"told"`
	seen       time.Time     // the pass that last met it
}

type watcher struct {
	env
	settings  *watchSettings
	here      string
	devq      string // how a keeper starts it
	path      string // of the state
	store     *store.Store
	now       func() time.Time
	lap       func() time.Duration
	log       *watchLog
	state     watchState
	passed    time.Time                 // when the last pass began
	steady    bool                      // the last pass read the queue
	serves    bool                      // some device at least
	gone      bool                      // on a standby: the primary gives no sign of life
	inherited map[string]store.Incident // only on the first pass after takeover
	looks     map[string]looked
	locks     map[string]looked // what the devices say of their locks
	sentAt    time.Time
	sending   chan error // the result of a send that is under way, or nil

	releasing  chan error // the same of a devq release
	releasedAt time.Time  // when the last one that failed began
}

func watch(e env, args []string) error {
	if _, err := parse(newFlags(), args); err != nil {
		return err
	}
	home, err := dirs.Settings()
	if err != nil {
		return err
	}
	settings, err := readWatchSettings()
	if err != nil {
		return err
	}
	if settings == nil {
		return fmt.Errorf("there are no settings in %s; the README shows them", filepath.Join(home, settingsFile))
	}
	if err := settings.check(); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(home, settingsFile), err)
	}
	w := &watcher{env: e, settings: settings, path: filepath.Join(home, "watch-state.json"), looks: map[string]looked{}, locks: map[string]looked{}}
	if w.here, err = thisMachine(); err != nil {
		return err
	}
	if _, err := store.SignName(w.here); err != nil {
		return err
	}
	if strings.EqualFold(w.here, settings.StandbyFor) {
		return fmt.Errorf("standby_for names this machine, %s", w.here)
	}
	if w.now, err = clock.Running(); err != nil {
		return err
	}
	if w.lap, err = clock.Lap(); err != nil {
		return err
	}
	w.devq = "devq"
	if i, err := guard.ReadInstalled(); err != nil {
		return err
	} else if i != nil {
		w.devq = i.Command()
	}
	w.log = &watchLog{path: filepath.Join(home, "watch.log"), out: e.stdout, now: w.now, said: map[string]time.Time{}}
	if asked, err := stopAsked(home); err != nil {
		return err
	} else if asked {
		return errors.New("devq install is at work here and starts the watcher when it is done")
	}
	err = whileWatching(home, func() error {
		if err := w.load(); err != nil {
			return err
		}
		if w.store, err = store.Open(); err != nil {
			return err
		}
		if err := noteRunning(home); err != nil {
			return err
		}
		w.log.printf("Watching on %s.", w.here)
		stop := func() bool {
			asked, err := stopAsked(home)
			if err != nil {
				w.log.printf("cannot tell whether devq install wants this watcher to stop: %v", err)
			}
			return asked
		}
		for !stop() {
			w.pass()
			if err := clock.Sleep(passEvery, stop); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, filelock.ErrLocked) {
		return errors.New("another devq watch runs on this machine")
	}
	if err == nil {
		w.log.printf("Stopped, because devq install or uninstall asked for it.")
		return nil
	}
	w.log.printf("Stopped: %v", err)
	return err
}

func (w *watcher) load() error {
	data, err := os.ReadFile(w.path)
	if err == nil {
		if err := json.Unmarshal(data, &w.state); err != nil {
			// It only costs a second wake or alert, and a watcher that does not
			// start costs more.
			w.log.printf("%s cannot be read, starting without it: %v", w.path, err)
			w.state = watchState{}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s := &w.state
	if s.Signs == nil {
		s.Signs = map[string]seenSign{}
	}
	if s.Late == nil {
		s.Late = map[int]lateLease{}
	}
	if s.Keepers == nil {
		s.Keepers = map[string]*woken{}
	}
	if s.Problems == nil {
		s.Problems = map[problem]*trouble{}
	}
	if s.Recovery == nil {
		s.Recovery = map[string]store.Incident{}
	}
	if s.Away == nil {
		s.Away = map[string]string{}
	}
	// Older watchers saved raw adb output. Keep retry and alert timers,
	// but never replay that text, even when logging a resolved problem.
	for name := range s.Away {
		if _, classified := s.Recovery[name]; !classified {
			s.Away[name] = "connection failed before the last restart"
		}
	}
	for key, problem := range s.Problems {
		if problem.Pending {
			w.uncertain(key)
		}
		if key.is(outOfReach) || key.is(blindLook) {
			_, name, _ := strings.Cut(string(key), " ")
			problem.Text = "The watcher could not check " + name + " before restart. Check its connection and debugging permissions."
		}
	}
	return nil
}

func (w *watcher) save() error {
	data, err := json.MarshalIndent(w.state, "", "  ")
	if err != nil {
		return err
	}
	return guard.WriteFile(w.path, append(data, '\n'), 0o600)
}

func (w *watcher) primary() bool { return w.settings.StandbyFor == "" }

// pass looks once at everything. What fails is logged and tried again in the
// next pass.
func (w *watcher) pass() {
	lap, now := w.lap(), w.now()
	away := lap
	if !w.passed.IsZero() {
		away = max(lap, now.Sub(w.passed).Abs()) // on Linux a lap leaves out the time asleep
	}
	w.passed = now
	awake := away <= nap
	if !awake {
		w.log.printf("This machine was away for %v.", away.Round(time.Second))
	}
	w.healGuard()
	o := &opened{env{w.stdin, w.log, w.log}, w.store, now}
	q, err := o.store.Load()
	if err == nil && slices.ContainsFunc(q.Requests, (&queue{q, now}).backfillDue) {
		q, err = o.recheckBackfills()
	}
	w.steady = w.steady && awake
	if err != nil {
		w.log.printf("%v", err)
		w.steady = false
		if awake {
			w.state.Lost += lap
		}
		if w.primary() && w.state.Lost >= lostLimit {
			w.trouble(queueLost, 0, "The queue has been out of reach for %d hours, so no test starts. Check the network and that gh is signed in as the queue's account. It said: %v",
				lostLimit/time.Hour, err)
		}
	} else {
		steady := w.steady
		if steady {
			w.state.Watched += lap
		}
		w.steady, w.state.Lost = true, 0
		w.solved(queueLost)
		w.readSigns(o, steady)
		w.serve(o, q, steady)
		w.release(q)
	}
	w.sendResults()
	w.tell()
	if w.steady { // the pass may have found news
		if err := w.say(o); err != nil {
			w.log.printf("%v", err)
		}
	}
	if err := w.save(); err != nil {
		w.log.printf("cannot save what the watcher knows: %v", err)
	}
}

// healGuard looks at the guarded adb files, whether the queue answers or not.
func (w *watcher) healGuard() {
	did, err := guard.Heal()
	for _, line := range did {
		w.log.printf("%s", line)
	}
	if err == nil {
		w.solved(guardLost)
		return
	}
	w.log.printf("%v", err)
	w.trouble(guardLost, guardLimit, "The guard of an adb is gone and cannot be put back, so agents can reach the kept devices with it. Run devq guard repair on this machine and see why. It said: %v", err)
}

// readSigns notes which machines gave a new sign of life.
func (w *watcher) readSigns(o *opened, steady bool) {
	signs := maps.Clone(o.store.Signs())
	if primary, err := store.SignName(w.settings.StandbyFor); err == nil && signs[primary] == "" {
		signs[primary] = "none" // its silence counts from now
	}
	for name, commit := range signs {
		old, known := w.state.Signs[name]
		if name == strings.ToLower(w.here) || known && old.Commit == commit {
			continue
		}
		seen := old
		seen.Commit, seen.Since = commit, w.state.Watched
		if commit != "none" {
			if sign, err := o.store.Sign(name); err != nil {
				w.log.printf("%v", err)
			} else if sign != nil {
				seen.Stuck, seen.Mute = sign.Stuck, sign.Mute
				seen.Recovery = sign.Recovery
				if steady && known { // it was given since the last pass
					seen.Behind = o.now.Sub(sign.At)
				}
			}
		}
		w.state.Signs[name] = seen
	}
}

// serve does the work for the devices whose turn it is here.
func (w *watcher) serve(o *opened, q *store.Queue, steady bool) {
	if !w.primary() {
		w.standBy()
	}
	if w.serves = len(w.served()) > 0; !w.serves {
		clear(w.state.Away)
		clear(w.state.Recovery)
	}
	for name := range w.settings.Keepers {
		if !w.servesDevice(name) {
			delete(w.state.Keepers, name)
			for _, what := range []problemKind{stuckKeeper, refusedWake, blindLook} {
				w.solved(what.of(name))
			}
		}
	}
	if !steady {
		w.state.SaidAt = -signEvery // nobody heard of this machine for a while
	}
	// First of all, so that nothing below can make this machine look dead.
	if err := w.say(o); err != nil {
		w.log.printf("%v", err)
	}
	if !w.serves {
		return
	}
	if q = w.releaseLate(o, q); q == nil {
		return
	}
	if w.primary() {
		w.unreadable(q)
	}
	w.wakeKeepers(o, q)
}

// standBy looks at the primary's last sign.
func (w *watcher) standBy() {
	name, _ := store.SignName(w.settings.StandbyFor) // checked at the start
	last := w.state.Signs[name]
	silent := w.state.Watched - last.Since
	w.gone = silent >= takeoverAfter
	// Carry the incident across takeover, but probe our own routes immediately.
	// The primary's retry deadline is on another machine's clock.
	w.inherited = nil
	if w.gone && (!w.state.Said.Serves || len(w.state.Said.Only) > 0) {
		w.inherited = last.Recovery
	}
	before, now := "nothing", "nothing"
	if w.state.Said.Serves {
		before = "every device"
		if len(w.state.Said.Only) > 0 {
			before = strings.Join(w.state.Said.Only, " and ")
		}
	}
	served := strings.Join(w.served(), " and ")
	switch {
	case w.gone:
		now = "every device"
	case served != "":
		now = served
	}
	if now != before {
		w.log.printf("%s serves %s now. The last sign of %s is %v old and names as stuck: %s.",
			w.here, now, w.settings.StandbyFor, silent, cmp.Or(strings.Join(last.Stuck, ", "), "nothing"))
	}
	if w.gone {
		return // what it said last is old
	}
	if last.Mute && len(last.Stuck) > 0 {
		w.trouble(primaryMute, 0, "%s cannot wake its keepers, because T3 Code there takes no message. Start T3 Code on %s. Until then %s serves %s.",
			w.settings.StandbyFor, w.settings.StandbyFor, w.here, cmp.Or(served, "nothing in its place"))
	} else {
		w.solved(primaryMute)
	}
}

// servesDevice says whether this machine wakes the keeper of the device. The
// primary goes on trying those that are stuck, to learn when they work again.
func (w *watcher) servesDevice(name string) bool {
	if _, has := w.settings.Keepers[name]; !has {
		return false
	}
	if w.primary() || w.gone {
		return true
	}
	primary, _ := store.SignName(w.settings.StandbyFor)
	return slices.Contains(w.state.Signs[primary].Stuck, name)
}

func (w *watcher) served() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(w.settings.Keepers)), func(name string) bool { return !w.servesDevice(name) })
}

// stuck are the primary's devices whose keepers do not wake: T3 has refused the
// message for a while, or they were woken twice for nothing.
func (w *watcher) stuck() []string {
	var names []string
	if !w.primary() {
		return nil
	}
	long := func(since time.Duration) bool { return w.state.Watched-since >= refusedLimit }
	for _, name := range slices.Sorted(maps.Keys(w.settings.Keepers)) {
		refused := w.state.Problems[refusedWake.of(name)]
		if w.state.Problems[stuckKeeper.of(name)] != nil ||
			refused != nil && (long(refused.Since) || w.state.Refused != nil && long(*w.state.Refused)) {
			names = append(names, name)
		}
	}
	return names
}

// say leaves this machine's sign when it is due or says something new.
func (w *watcher) say(o *opened) error {
	sign := store.Sign{Machine: w.here, At: w.now(), Standby: !w.primary(), Serves: w.serves,
		Recovery: maps.Clone(w.state.Recovery), Away: maps.Clone(w.state.Away), Stuck: w.stuck(), Mute: w.primary() && w.state.Mute}
	sign.HumanUntil = map[string]time.Time{}
	for d, l := range w.looks {
		if l.err == nil && sign.At.Before(l.humanUntil) && !sign.At.Before(l.at) && w.servesDevice(d) {
			sign.HumanUntil[d] = l.humanUntil
		}
	}
	if !w.primary() && !w.gone {
		sign.Only = w.served()
	}
	said := w.state.Said
	news := !maps.Equal(sign.HumanUntil, said.HumanUntil) || !maps.Equal(sign.Recovery, said.Recovery) || sign.Serves != said.Serves || sign.Mute != said.Mute || !maps.Equal(sign.Away, said.Away) ||
		!slices.Equal(sign.Only, said.Only) || !slices.Equal(sign.Stuck, said.Stuck)
	due := w.serves && w.state.Watched-w.state.SaidAt >= signEvery
	if !news && !due {
		return nil
	}
	if err := o.store.Say(sign); err != nil {
		return err
	}
	w.state.Said, w.state.SaidAt = sign, w.state.Watched
	return nil
}

// message sends one through T3, and notes since when T3 takes none.
func (w *watcher) message(thread, text string) error {
	err := w.settings.server().Send(thread, text)
	if err != nil && !errors.As(err, new(t3.Unsure)) {
		if w.state.Refused == nil {
			since := w.state.Watched
			w.state.Refused = &since
		}
		return err
	}
	w.state.Refused, w.state.Mute = nil, false
	return err
}

// releaseLate puts back what a silent keeper holds, and returns the queue
// afterwards, or nil when that failed.
func (w *watcher) releaseLate(o *opened, q *store.Queue) *store.Queue {
	running := map[int]bool{}
	for _, r := range q.Requests {
		if r.State != request.Running {
			continue
		}
		running[r.ID] = true
		if !w.servesDevice(r.KeeperDevice()) && !(w.primary() && w.settings.Keepers[r.KeeperDevice()] == "") {
			continue
		}
		lapsed := false // the primary that gave the lease is gone
		if w.gone && strings.EqualFold(r.Run.Machine, w.settings.StandbyFor) {
			if _, is := (&queue{q, o.now}).ownersDevice(r); is {
				continue // the device is not asked while the Owner uses it
			}
			held, err := w.held(r)
			if held {
				continue // its keeper still works
			}
			lapsed = err == nil
		}
		there := o.now // by the clock of the machine that gave the lease
		if name, err := store.SignName(r.Run.Machine); err == nil && !strings.EqualFold(r.Run.Machine, w.here) {
			there = there.Add(-w.state.Signs[name].Behind)
		}
		until := r.Run.LeaseUntil
		if there.Before(until) && !lapsed {
			delete(w.state.Late, r.ID)
			continue
		}
		late, known := w.state.Late[r.ID]
		if !lapsed && (!known || !late.Until.Equal(until)) {
			w.state.Late[r.ID] = lateLease{until, w.state.Watched}
			continue
		}
		if !lapsed && w.state.Watched-late.Since < leaseGrace {
			continue
		}
		var after *store.Queue
		var put []string
		errRenewed := errors.New("it was renewed or finished in the meantime")
		err := o.change(fmt.Sprintf("Put back request %d, whose keeper went silent", r.ID), func(q *queue) error {
			now, err := q.Get(r.ID)
			if err != nil {
				return err
			}
			if now.State != request.Running || !now.Run.LeaseUntil.Equal(until) {
				return errRenewed
			}
			put = nil
			for _, m := range order.Mates(q.Requests, now) {
				put = append(put, fmt.Sprint(m.ID))
			}
			order.Interrupt(q.Requests, now)
			after = q.Queue
			return nil
		})
		if errors.Is(err, errRenewed) {
			delete(w.state.Late, r.ID)
			continue
		}
		if err != nil {
			w.log.printf("%v", err)
			return nil
		}
		w.log.printf("The lease of %s %s, so request %s goes back to the front.", r.Run,
			map[bool]string{true: "does not count while " + r.Run.Machine + " is gone", false: "ended"}[lapsed], strings.Join(put, ", "))
		for _, d := range r.Devices() {
			if !strings.EqualFold(r.Run.Machine, w.here) {
				break // the keeper here did nothing wrong
			}
			if k := w.state.Keepers[d]; k != nil {
				k.Claimed, k.Broke = true, true
			} else if _, ours := w.settings.Keepers[d]; ours && d == r.KeeperDevice() {
				// Its first wake is no longer known here, but it was one.
				w.state.Keepers[d] = &woken{For: r.ID, Times: 1, At: w.state.Watched, Claimed: true, Broke: true}
			}
		}
		return w.releaseLate(o, after) // others may be late too
	}
	maps.DeleteFunc(w.state.Late, func(id int, _ lateLease) bool { return !running[id] })
	return q
}

func (w *watcher) unreadable(q *store.Queue) {
	current := map[problem]bool{}
	for _, err := range q.Broken() {
		w.log.printf("%v", err)
		key := unreadable.of(err.Error())
		current[key] = true
		w.trouble(key, 0, "A request cannot be read and will not run: %v. Update devq on this machine, or have it submitted again.", err)
	}
	for key := range w.state.Problems {
		if key.is(unreadable) && !current[key] {
			w.solved(key)
		}
	}
}

// sendResults runs devq send beside the passes, because a large file on a slow
// line must not keep the sign of life waiting.
func (w *watcher) sendResults() {
	select {
	case err := <-w.sending: // blocks for ever while it is nil
		w.sending = nil
		var exit exitError
		if err == nil || errors.As(err, &exit) && exit.code == exitNothing {
			if err != nil {
				w.log.printf("send: %v", err)
			}
			w.solved(sendFails) // or the other machine is offline, which is no fault
			break
		}
		if errors.Is(err, filelock.ErrLocked) {
			break // the keeper's own devq is sending them
		}
		w.log.printf("send: %v", err)
		if w.steady { // otherwise the queue is the problem
			w.trouble(sendFails, undelivered, "Results on this machine cannot be sent to who waits for them. Run devq send here and see why. It said: %v", err)
		}
	default:
	}
	if now := w.now(); w.sending == nil && now.Sub(w.sentAt).Abs() >= sendEvery {
		w.sentAt = now
		done := make(chan error, 1)
		w.sending = done
		go func() { done <- send(env{strings.NewReader(""), w.log, w.log}, nil) }()
	}
}

// trouble notes something that only the Owner can end. They hear of it once,
// when it has lasted for after.
func (w *watcher) trouble(key problem, after time.Duration, format string, args ...any) {
	t := w.state.Problems[key]
	if t == nil {
		t = &trouble{Since: w.state.Watched, After: after}
		w.state.Problems[key] = t
	}
	t.Text, t.seen = fmt.Sprintf(format, args...), w.passed
}

func (w *watcher) solved(key problem) {
	if t := w.state.Problems[key]; t != nil {
		if t.Told {
			w.log.printf("Solved: %s", t.Text)
		}
		delete(w.state.Problems, key)
	}
}

func (w *watcher) uncertain(key problem) {
	w.log.printf("Delivery of alert %s uncertain; inspect T3 before acting. If absent, notify the Owner manually. Automatic resend is disabled for this incident.", key)
}

// T3 cannot deduplicate an accepted send after a crash. Only a definite
// refusal releases the durable intent for retry.
func (w *watcher) tell() {
	for _, key := range slices.Sorted(maps.Keys(w.state.Problems)) {
		t := w.state.Problems[key]
		if t.deferOwner || (key.is(refusedWake) || key.is(outOfReach)) && !t.seen.Equal(w.passed) {
			continue // T3 may take it by now
		}
		if t.Pending || t.Told || w.state.Watched-t.Since < t.After {
			continue
		}
		t.Pending = true
		if err := w.save(); err != nil {
			t.Pending = false
			w.log.printf("cannot record alert intent: %v", err)
			continue
		}
		err := w.message(w.settings.Owner, fmt.Sprintf("Alert for the Owner from the device queue on %s. %s", w.here, t.Text))
		if err != nil {
			w.log.printf("the alert for the Owner: %v", err)
			if errors.As(err, new(t3.Unsure)) {
				w.uncertain(key)
				continue
			}
			t.Pending = false
			w.state.Mute = true
			continue
		}
		t.Pending = false
		w.log.printf("Told the Owner: %s", t.Text)
		t.Told = true
		if err := w.save(); err != nil {
			w.log.printf("cannot save what the watcher knows: %v", err)
		}
	}
}
