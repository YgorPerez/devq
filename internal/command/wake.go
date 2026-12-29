package command

import (
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/session"
	"github.com/YgorPerez/devq/internal/store"
	"github.com/YgorPerez/devq/internal/t3"
)

// wakeMessage is all a keeper is told. The playbook tells the rest, so that no
// text of a request reaches it as an instruction. An installed devq is named with
// its path, because nobody here knows the PATH of the keeper's T3 server.
const wakeMessage = "The test device %s has work and you are its keeper. Follow the playbook: %s help keeper"

// looked is what the last look at a device found.
type looked struct {
	humanUntil time.Time
	released   time.Time
	at         time.Time
	inUse      string // why a person uses it, or who holds its lock
	err        error
}

// wakeKeepers wakes the keeper of each device that has work and nobody at work.
func (w *watcher) wakeKeepers(o *opened, q *store.Queue) {
	before := maps.Clone(w.state.Recovery)
	off := q.OffAt(o.now)
	w.lookForAway(q, off)
	for { // a device found out of reach may change what goes next on the others
		before := len(w.state.Away)
		for _, name := range w.served() {
			w.keeper(o, q, name)
		}
		if len(w.state.Away) == before {
			break
		}
	}
	if err := w.recordConnections(o, before); err != nil {
		w.log.printf("cannot record connection metrics: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(w.state.Away)) {
		if w.primary() { // the standby is often away from home
			w.outage(q, name)
		}
	}
}

func (w *watcher) retryLater(name string) bool {
	i := w.state.Recovery[name]
	now := w.now()
	return !now.Before(i.Checked) && now.Before(i.Retry)
}

func (w *watcher) failed(name string, err error) {
	i := w.state.Recovery[name]
	if i.ID == "" {
		i.ID = w.inherited[name].ID
		if i.ID == "" {
			i.ID = rand.Text()
		}
	}
	delay := min(callAgain, max(time.Minute, 2*i.Retry.Sub(i.Checked)))
	i.Checked = w.now()
	i.Retry = i.Checked.Add(delay)
	i.Failure = "service"
	var offline *session.Offline
	if errors.As(err, &offline) {
		i.Failure = offline.Failure
		if i.Failure == "" {
			i.Failure = "route"
		}
	}
	w.state.Recovery[name] = i
	w.state.Away[name] = fmt.Sprintf("%s failure, last check %s, next retry %s", i.Failure, i.Checked.Format(time.RFC3339), i.Retry.Format(time.RFC3339))
}

// lookForAway looks again at the devices out of reach that a request needs.
func (w *watcher) lookForAway(q *store.Queue, off map[string]store.Off) {
	for name := range w.state.Away {
		if _, is := off[name]; is { // the Owner has it, and it is looked at again afterwards
			delete(w.state.Recovery, name)
			delete(w.state.Away, name)
			w.solved(outOfReach.of(name))
			continue
		}
		needed, taken := false, false
		for _, r := range q.Requests {
			if slices.Contains(r.Devices(), name) {
				needed = needed || r.Open()
				taken = taken || r.State == request.Running
			}
		}
		if taken {
			continue // a look would spoil the run
		}
		if needed {
			if w.retryLater(name) {
				continue
			}
			if w.gone && !w.freeForProbe(name) {
				continue
			}
			if l := w.look(name, q.Released(name)); l.err != nil {
				w.failed(name, l.err)
				continue
			}
			w.log.printf("%s can be reached again.", name)
		}
		delete(w.state.Recovery, name)
		delete(w.state.Away, name)
		w.solved(outOfReach.of(name))
	}
}

// keeper wakes the keeper of one device if it is time.
func (w *watcher) keeper(o *opened, q *store.Queue, name string) {
	k := w.state.Keepers[name]
	stuck := stuckKeeper.of(name)
	for _, r := range q.Requests {
		if r.State == request.Running && slices.Contains(r.Devices(), name) {
			// That another machine works does not show that a stuck one does.
			if k != nil && (w.state.Problems[stuck] == nil || strings.EqualFold(r.Run.Machine, w.here)) {
				k.Claimed, k.Broke = true, false
			}
			return
		}
	}
	if k != nil && (k.Claimed && !k.Broke || w.over(q, k.For, stuck)) {
		delete(w.state.Keepers, name)
		w.solved(stuck)
		k = nil
	}
	// Avoid waking several keepers for the same pending pool request.
	candidates := slices.DeleteFunc(slices.Clone(q.Requests), func(r *request.Request) bool {
		if r.Pool() == nil {
			return false
		}
		for other, pending := range w.state.Keepers {
			if other != name && pending.For == r.ID && !pending.Broke && w.state.Watched-pending.At < answerIn {
				return true
			}
		}
		return false
	})
	inv, err := preflight.Load()
	if err != nil {
		w.log.printf("cannot check prerequisites on %s: %v", name, err)
		return
	}
	batch, blocked, err := nextBatch(inv, candidates, name, (&queue{q, o.now}).away(w.state.Away), o.now)
	for _, reason := range blocked {
		w.log.printf("Skipping a claim on %s: %v", name, reason)
	}

	if err != nil { // nothing to do now, so a keeper that did nothing was right
		if errors.Is(err, order.ErrHeld) {
			// Probe only the idle half. Losing it releases the other device.
			if local, findErr := session.Current(name); findErr != nil {
				w.log.printf("cannot check session on %s: %v", name, findErr)
			} else if local == nil && (!w.gone || w.freeForProbe(name)) {
				if l := w.look(name, q.Released(name)); l.err != nil && !errors.As(l.err, new(*session.Busy)) {
					w.failed(name, l.err)
				}
			}
		}
		if k != nil && k.Times < 2 {
			delete(w.state.Keepers, name)
		}
		return
	}
	chosen := batch.Requests[0]
	if k != nil {
		since := w.state.Watched - k.At
		if !k.Broke && since < answerIn {
			return
		}
		if k.Times >= 2 {
			how := "did not start it"
			if k.Broke {
				how = "went silent in the middle of it"
			}
			w.trouble(stuck, 0, "The keeper of %s was woken twice for request %d and %s. Open its T3 thread and see what it waits for or why it stopped. If the request is the cause, run devq cancel %d. The keeper is woken again every hour.",
				name, chosen.ID, how, chosen.ID)
			if since < wakeAgain {
				return
			}
		}
	}
	if s, err := session.Current(name); err != nil {
		w.log.printf("the keeper of %s is not woken: %v", name, err)
		w.trouble(blindLook.of(name), awayLimit, "The keeper of %s is not woken. It said: %v", name, err)
		return
	} else if s != nil {
		return // its keeper is closing it, or it ends with its lease
	}
	for _, d := range batch.Devices() {
		if w.gone { // its keeper may go on without the queue
			if l := w.lock(d); l.err != nil {
				w.log.printf("cannot check the lease of %s: %v", d, l.err)
				return
			} else if l.inUse != "" {
				w.log.printf("Request %d waits, because %s is silent but still holds %s: %s", chosen.ID, w.settings.StandbyFor, d, l.inUse)
				return
			}
		}
		l := w.look(d, q.Released(d))
		switch {
		case l.err != nil: // another devq uses it, or adb does not work here
			w.log.printf("cannot look at %s: %v", d, l.err)
			if !errors.As(l.err, new(*session.Busy)) {
				w.failed(d, l.err)
			}
			return
		case l.inUse != "":
			w.solved(blindLook.of(d))
			w.log.printf("Request %d waits, because a person uses %s: %s", chosen.ID, d, l.inUse)
			if k != nil && k.Times < 2 {
				delete(w.state.Keepers, name) // it was right not to start
			}
			return
		}
		w.solved(blindLook.of(d))
	}
	w.wake(o, name, chosen.ID, k)
}

// over says that the request a keeper was woken for is out of its way. For a
// stuck keeper only one that
// it closed itself or that was cancelled is: another machine may have run it.
func (w *watcher) over(q *store.Queue, id int, stuck problem) bool {
	r, err := q.Get(id)
	if err != nil || w.state.Problems[stuck] == nil {
		return err != nil || !r.Open()
	}
	return r.State == request.Cancelled || r.State.Closed() && strings.EqualFold(r.Run.Machine, w.here)
}

func (w *watcher) freeForProbe(name string) bool {
	l := w.lock(name)
	return l.err == nil && l.inUse == ""
}

// held asks the devices of a request that the silent primary runs whether its
// session still has them.
func (w *watcher) held(r *request.Request) (bool, error) {
	for _, d := range r.Devices() {
		l := w.lock(d)
		if l.err != nil {
			w.log.printf("cannot ask %s who has it: %v", d, l.err)
			return false, l.err
		}
		if l.inUse != "" {
			w.log.printf("%s is silent but still holds %s, so request %d stays with it: %s", w.settings.StandbyFor, d, r.ID, l.inUse)
			return true, nil
		}
	}
	return false, nil
}

// lock asks a device who holds it.
func (w *watcher) lock(name string) looked {
	now := w.now()
	if w.retryLater(name) {
		return looked{err: errors.New(w.state.Away[name])}
	}
	if l, ok := w.locks[name]; ok && l.err == nil {
		delay := passEvery
		if l.inUse != "" {
			delay = callAgain
		}
		if now.Sub(l.at).Abs() < delay {
			return l
		}
	}
	l := looked{at: now}
	l.inUse, l.err = session.Held(name, "a look from "+w.here)
	if l.err != nil {
		w.failed(name, l.err)
	}
	w.locks[name] = l
	return l
}

// look says whether a device can be reached and is free. A free one is looked at
// in every pass, the others less often.
func (w *watcher) look(name string, released time.Time) looked {
	now := w.now()
	if l, is := w.looks[name]; is && l.released.Equal(released) {
		again := passEvery
		if l.err == nil && l.inUse != "" {
			again = lookAgain
		}
		if now.Sub(l.at).Abs() < again {
			return l
		}
	}
	l := looked{at: now}
	l.released = released
	var v session.Verdict
	if v, l.err = session.Look(name, released); v.InUse {
		l.humanUntil = v.HumanUntil
		l.inUse = strings.Join(v.Why, "; ")
	}
	if l.err == nil {
		l.err = v.Verify()
	}
	w.looks[name] = l
	return l
}

// wake sends the message. It notes the wake before, since T3 does not notice a
// repeated message: a watcher killed in between does not wake twice.
func (w *watcher) wake(o *opened, name string, id int, before *woken) {
	if err := w.say(o); err != nil {
		w.log.printf("%v", err) // the keeper asks this sign whether it may work
		return
	}
	k := &woken{For: id, Times: 1, At: w.state.Watched}
	if before != nil {
		k.Times += before.Times
	}
	w.state.Keepers[name] = k
	if err := w.save(); err != nil {
		w.log.printf("the keeper of %s is not woken, because that cannot be noted: %v", name, err)
		w.restore(name, before)
		return
	}
	refused := refusedWake.of(name)
	message := fmt.Sprintf(wakeMessage, name, w.devq)
	if name == "firestick" {
		message += "\nNever power on the TV. Never send TV power commands. Avoid any wake, input or playback that could trigger HDMI-CEC One Touch Play. Stop if you cannot rule out turning on the TV."
	}
	err := w.message(w.settings.Keepers[name], message)
	if err != nil && !errors.As(err, new(t3.Unsure)) {
		w.log.printf("the keeper of %s was not woken: %v", name, err)
		w.trouble(refused, refusedLimit, "T3 does not take the message that wakes the keeper of %s. Open that thread: it may wait for an answer or be gone. It said: %v", name, err)
		w.restore(name, before)
		return
	}
	w.solved(refused)
	if err != nil {
		w.log.printf("the keeper of %s: %v", name, err)
	}
	w.log.printf("Woke the keeper of %s for request %d.", name, id)
}

func (w *watcher) restore(name string, before *woken) {
	if before == nil {
		delete(w.state.Keepers, name)
	} else {
		w.state.Keepers[name] = before
	}
}
