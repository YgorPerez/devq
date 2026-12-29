package command

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/order"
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
	at    time.Time
	inUse string // why a person uses it, or who holds its lock
	err   error
}

// wakeKeepers wakes the keeper of each device that has work and nobody at work.
func (w *watcher) wakeKeepers(o *opened, q *store.Queue) {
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
	for _, name := range slices.Sorted(maps.Keys(w.state.Away)) {
		if w.primary() { // the standby is often away from home
			w.trouble(outOfReach.of(name), awayLimit, "%s is out of reach and requests wait for it. Turn it on, check its network and that it allows debugging. It said: %s", name, w.state.Away[name])
		}
	}
}

// lookForAway looks again at the devices out of reach that a request needs.
func (w *watcher) lookForAway(q *store.Queue, off map[string]store.Off) {
	for name := range w.state.Away {
		if _, is := off[name]; is { // the Owner has it, and it is looked at again afterwards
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
			if l := w.look(name); l.err != nil {
				continue
			}
			w.log.printf("%s can be reached again.", name)
		}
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
	batch, err := order.Next(candidates, name, (&queue{q, o.now}).away(w.state.Away))
	if err != nil { // nothing to do now, so a keeper that did nothing was right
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
			if l := w.lock(d); l.inUse != "" {
				w.log.printf("Request %d waits, because %s is silent but still holds %s: %s", chosen.ID, w.settings.StandbyFor, d, l.inUse)
				return
			}
		}
		l := w.look(d)
		switch {
		case errors.As(l.err, new(*session.Offline)):
			w.state.Away[d] = l.err.Error()
			w.log.printf("%v", l.err)
			return
		case l.err != nil: // another devq uses it, or adb does not work here
			w.log.printf("cannot look at %s: %v", d, l.err)
			if !errors.As(l.err, new(*session.Busy)) {
				w.trouble(blindLook.of(d), awayLimit, "The watcher cannot look at %s, so its keeper is not woken. It said: %v", d, l.err)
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
	if l, is := w.locks[name]; is && (l.err != nil || l.inUse != "") && now.Sub(l.at).Abs() < callAgain {
		return l
	}
	l := looked{at: now}
	l.inUse, l.err = session.Held(name, "a look from "+w.here)
	w.locks[name] = l
	return l
}

// look says whether a device can be reached and is free. A free one is looked at
// in every pass, the others less often.
func (w *watcher) look(name string) looked {
	now := w.now()
	if l, is := w.looks[name]; is {
		again := passEvery
		if l.err != nil {
			again = callAgain
		} else if l.inUse != "" {
			again = lookAgain
		}
		if now.Sub(l.at).Abs() < again {
			return l
		}
	}
	l := looked{at: now}
	var v session.Verdict
	if v, l.err = session.Look(name); v.InUse {
		l.inUse = strings.Join(v.Why, "; ")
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
	err := w.message(w.settings.Keepers[name], fmt.Sprintf(wakeMessage, name, w.devq))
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
