// Package order chooses what a device runs next. It is a pure function of the
// queue.
//
// All open requests stand in one ranking, the same for every device: those whose
// block was interrupted, those passed over twice or pairs waiting ten minutes,
// then owner, urgent and normal. Inside an urgency, a
// request that already had a block and an unbroken run longer than a block let
// the others go first. Then the lower id, which arrived first.
//
// A request is passed over when a block starts on one of its devices without
// it, and the block holds a request that arrived later or ranks behind it. It
// counts once per block. After two passes only the ids count, so nobody is
// passed over a third time. An interrupted batch goes on as it was: nobody joins
// it, and it passes nobody over, since its first start has counted.
package order

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/YgorPerez/devq/internal/request"
)

const (
	blockMinutes = 30 // the longest block while others wait
	maxPasses    = 2
)

// Batch is what a keeper runs in one block.
type Batch struct {
	Requests    []*request.Request // in the order to run them
	chosen      *request.Request
	passed      []*request.Request
	target      string
	backfillFor int
	minutes     int // the estimate for the block
}

// ErrHeld means the device is idle but reserved for a protected pair.
// Its watcher still needs to check that this half is reachable.
var ErrHeld = errors.New("held for request")

// Next returns the batch the keeper of that device should claim, or why there
// is none.
func Next(requests []*request.Request, device string, away map[string]string, now time.Time, allowBackfill bool) (*Batch, error) {
	if why, unavailable := away[device]; unavailable {
		return nil, fmt.Errorf("%s is %s", device, why)
	}
	// Rank and batch on a private view. Only the winning atomic claim binds a
	// request to hardware. Pauses and interrupted runs keep that assignment.
	view := make([]*request.Request, 0, len(requests))
	original := map[*request.Request]*request.Request{}
	for _, r := range Within(requests, away) {
		if pool := r.Pool(); pool != nil {
			if !r.Open() || !slices.Contains(pool, device) {
				continue
			}
			copy := *r
			copy.Device = device
			original[&copy] = r
			r = &copy
		}
		view = append(view, r)
	}
	b, err := ranking(now).next(view, device, allowBackfill)
	if err != nil {
		return nil, err
	}
	restore := func(r *request.Request) *request.Request {
		if source := original[r]; source != nil {
			return source
		}
		return r
	}
	for _, rs := range [][]*request.Request{b.Requests, b.passed} {
		for i, r := range rs {
			rs[i] = restore(r)
		}
	}
	b.chosen = restore(b.chosen)
	b.target = device
	return b, nil
}

// Devices returns the physical devices a keeper must check before claiming.
func (b *Batch) Devices() []string {
	if b.chosen.Pool() != nil {
		return []string{b.target}
	}
	return b.chosen.Devices()
}

func (b *Batch) bind() {
	for _, r := range b.Requests {
		if r.Pool() != nil {
			r.PoolName, r.Device = r.Device, b.target
		}
	}
}

func (at ranking) next(requests []*request.Request, device string, allowBackfill bool) (*Batch, error) {
	places := at.assign(requests)
	p, taken := places[device]
	switch {
	case !taken:
		return nil, at.whyIdle(requests, places, device)
	case p.use == runs:
		return nil, busy(p.by, device)
	case p.use == held:
		if allowBackfill {
			if b := at.backfill(requests, device, p.by); b != nil {
				return b, nil
			}
		}
		return nil, fmt.Errorf("%s is %w %d, which goes first: %v", device, ErrHeld, p.by.ID, whyBlocked(p.by, places))
	case p.by.KeeperDevice() != device:
		return nil, fmt.Errorf("request %d goes next on %s, and the keeper of %s runs it", p.by.ID, device, p.by.KeeperDevice())
	}
	return at.batchOf(requests, p.by), nil
}

// Backfill runs alone. Only trust an intact single claim whose original
// estimate still matches its lease. A renewal cannot create a larger gap.
func (at ranking) backfill(requests []*request.Request, device string, pair *request.Request) *Batch {
	if pair.Interrupted {
		return nil
	}
	now := time.Time(at)
	deadline := BackfillDeadline(requests, pair, device, now)
	for _, single := range at.ranked(requests) {
		if single.Device != device || single.SecondDevice != "" || single.Unbroken || single.Interrupted || single.Remaining() < 1 || single.Remaining() > blockMinutes {
			continue
		}
		if !now.Add(time.Duration(single.Remaining()) * time.Minute).After(deadline) {
			return &Batch{Requests: []*request.Request{single}, chosen: single, minutes: single.Remaining(), backfillFor: pair.ID}
		}
	}
	return nil
}

// BackfillDeadline leaves a minute for stopping and restoration. Return
// zero if the peer has no reliable end. On recheck, a replacement claim
// starting after this backfill cannot justify continuing it.
func BackfillDeadline(requests []*request.Request, pair *request.Request, device string, start time.Time) time.Time {
	other := pair.Device
	if other == device {
		other = pair.SecondDevice
	}
	for _, r := range requests {
		if r.State != request.Running || r.Device != other {
			continue
		}
		if r.SecondDevice != "" || r.Run.BackfillFor != 0 || r.Run.Resumes || len(Mates(requests, r)) != 1 ||
			r.Run.StartedAt.After(start) || r.Remaining() < 1 || r.Remaining() > request.MaxMinutes {
			return time.Time{}
		}
		end := r.Run.StartedAt.Add(time.Duration(r.Remaining()) * time.Minute)
		if !end.Equal(r.Run.LeaseUntil) {
			return time.Time{}
		}
		if limit, ok := ReassessAt(requests, r); ok && limit.Before(end) {
			end = limit
		}
		return end.Add(-time.Minute)
	}
	return time.Time{}
}

// place is what a device is given to.
type place struct {
	by  *request.Request
	use use
}

type use int

const (
	runs use = iota // it runs there now
	goes            // it can start there now
	held            // it waits for its other device, and nobody may pass it
)

// Holds describes protected pairs that keep one free device while waiting
// for the other. An unbound pool cannot reserve a particular device.
func Holds(requests []*request.Request, away map[string]string, now time.Time) map[int]string {
	fixed := slices.DeleteFunc(Within(requests, away), func(r *request.Request) bool { return r.Pool() != nil })
	places := ranking(now).assign(fixed)
	out := map[int]string{}
	for name, p := range places {
		if p.use == held {
			out[p.by.ID] = fmt.Sprintf("%s held: %v", name, whyBlocked(p.by, places))
		}
	}
	return out
}

// assign gives each device to a request, going down the ranking. A request
// takes all its devices or none. An interrupted or protected pair also
// keeps the free one while the other is in use. Every keeper goes down the same ranking,
// so two requests can never each hold what the other needs.
func (at ranking) assign(requests []*request.Request) map[string]place {
	places := map[string]place{}
	for _, r := range requests {
		if r.State == request.Running {
			for _, d := range r.Devices() {
				if _, taken := places[d]; !taken {
					places[d] = place{r, runs}
				}
			}
		}
	}
	for _, r := range at.ranked(requests) {
		var free []string
		for _, d := range r.Devices() {
			if _, taken := places[d]; !taken {
				free = append(free, d)
			}
		}
		use := goes
		if len(free) < len(r.Devices()) {
			if !at.protected(r) && !r.Interrupted {
				continue
			}
			use = held
		}
		for _, d := range free {
			places[d] = place{r, use}
		}
	}
	return places
}

func (at ranking) ranked(requests []*request.Request) []*request.Request {
	var open []*request.Request
	for _, r := range requests {
		if r.Open() {
			open = append(open, r)
		}
	}
	slices.SortFunc(open, at.compare)
	return open
}

func (at ranking) compare(a, b *request.Request) int {
	first := func(is func(*request.Request) bool) int {
		switch {
		case is(a) == is(b):
			return 0
		case is(a):
			return -1
		}
		return 1
	}
	interrupted := func(r *request.Request) bool { return r.Interrupted }
	if at.protected(a) && at.protected(b) && a.Interrupted == b.Interrupted {
		return a.ID - b.ID
	}
	return cmp.Or(
		first(interrupted),
		first(at.protected),
		first(func(r *request.Request) bool { return r.Urgency == request.Owner }),
		first(func(r *request.Request) bool { return r.Urgency == request.Urgent }),
		first(func(r *request.Request) bool { return !yields(r) }),
		a.ID-b.ID,
	)
}

type ranking time.Time

func (at ranking) protected(r *request.Request) bool {
	return exhausted(r) || r.SecondDevice != "" && time.Time(at).Sub(cmp.Or(r.WaitingSince, r.SubmittedAt)) >= 10*time.Minute
}

func exhausted(r *request.Request) bool { return r.Passed >= maxPasses }

func long(r *request.Request) bool { return r.Remaining() > blockMinutes }

func yields(r *request.Request) bool {
	return r.State == request.Paused || r.Unbroken && long(r)
}

// batchOf adds to the chosen request those that share its build and setup.
// While others wait, all of them together must fit in one block.
func (at ranking) batchOf(requests []*request.Request, chosen *request.Request) *Batch {
	b := &Batch{Requests: []*request.Request{chosen}, chosen: chosen, minutes: chosen.Remaining()}
	var joining, waiting []*request.Request
	barrier := 0 // the first request that nobody may pass any more, by id
	wait := func(r *request.Request) {
		waiting = append(waiting, r)
		if at.protected(r) && (barrier == 0 || r.ID < barrier) {
			barrier = r.ID
		}
	}
	for _, r := range at.ranked(requests) {
		if r == chosen || !shareDevice(r, chosen) {
			continue
		}
		if joins(r, chosen) {
			joining = append(joining, r)
		} else {
			wait(r)
		}
	}
	limited := len(waiting) > 0
	for _, r := range joining {
		if limited && b.minutes+r.Remaining() > blockMinutes || barrier != 0 && r.ID > barrier && !r.Interrupted {
			wait(r)
			continue
		}
		b.Requests = append(b.Requests, r)
		b.minutes += r.Remaining()
	}
	if len(waiting) > 0 && !chosen.Unbroken {
		b.minutes = min(b.minutes, blockMinutes)
	}
	latest := slices.MaxFunc(b.Requests, func(a, b *request.Request) int { return a.ID - b.ID })
	for _, r := range waiting {
		if chosen.Interrupted {
			break
		}
		if r.ID < latest.ID || at.compare(r, chosen) < 0 {
			b.passed = append(b.passed, r)
		}
	}
	// The short ones need not wait for the long ones, except for a request that
	// was passed over enough.
	slices.SortStableFunc(b.Requests, func(a, b *request.Request) int {
		return cmp.Compare(at.last(a), at.last(b))
	})
	return b
}

func (at ranking) last(r *request.Request) int {
	if long(r) && !at.protected(r) {
		return 1
	}
	return 0
}

func joins(r, chosen *request.Request) bool {
	return r.Requirements == nil && chosen.Requirements == nil && r.Interrupted == chosen.Interrupted && r.Build == chosen.Build && r.Setup == chosen.Setup && sameDevices(r, chosen)
}

func sameDevices(a, b *request.Request) bool {
	return len(a.Devices()) == len(b.Devices()) &&
		!slices.ContainsFunc(a.Devices(), func(d string) bool { return !slices.Contains(b.Devices(), d) })
}

func shareDevice(a, b *request.Request) bool {
	return slices.ContainsFunc(a.Devices(), func(d string) bool { return slices.Contains(b.Devices(), d) })
}

// Claim gives the whole batch to a keeper, with a lease for its estimate, and
// counts the pass of each request it leaves behind.
func (b *Batch) Claim(by request.Holder, now time.Time) error {
	b.bind()
	for _, r := range b.Requests {
		if err := r.Claim(by, now, now.Add(time.Duration(b.minutes)*time.Minute)); err != nil {
			return err
		}
		r.Run.BackfillFor = b.backfillFor
	}
	for _, r := range b.passed {
		r.Passed++
	}
	return nil
}

// ReassessAt applies to the whole reservation, even during an unbroken run.
func ReassessAt(requests []*request.Request, r *request.Request) (time.Time, bool) {
	if !slices.ContainsFunc(requests, func(o *request.Request) bool { return o.Open() && shareDevice(o, r) }) {
		return time.Time{}, false
	}
	return r.Run.StartedAt.Add(blockMinutes * time.Minute), true
}

// Mates are the running requests of the same batch, r included.
func Mates(requests []*request.Request, r *request.Request) []*request.Request {
	var mates []*request.Request
	for _, o := range requests {
		if o.State == request.Running && shareDevice(o, r) {
			mates = append(mates, o)
		}
	}
	return mates
}

func busy(r *request.Request, device string) error {
	return fmt.Errorf("request %d is already running on %s, with %s", r.ID, device, r.Run)
}

// whyIdle says why no request can take a free device.
func (at ranking) whyIdle(requests []*request.Request, places map[string]place, device string) error {
	for _, r := range at.ranked(requests) {
		if slices.Contains(r.Devices(), device) {
			return whyBlocked(r, places)
		}
	}
	return fmt.Errorf("no request waits for %s", device)
}

// whyBlocked says which other device keeps a request from starting.
func whyBlocked(r *request.Request, places map[string]place) error {
	for _, d := range r.Devices() {
		p, taken := places[d]
		if !taken || p.by == r {
			continue
		}
		if p.use == runs {
			return fmt.Errorf("request %d needs %s too: %w", r.ID, d, busy(p.by, d))
		}
		return fmt.Errorf("request %d needs %s too, where request %d goes first", r.ID, d, p.by.ID)
	}
	return errors.New("nothing keeps it from starting") // not reached
}

// PutBack puts back the requests of a batch that did not start when its block
// ended. Each one was passed over if a later one of the batch did run.
func PutBack(requests, unstarted []*request.Request) {
	for _, r := range unstarted {
		if slices.ContainsFunc(requests, func(o *request.Request) bool {
			return o.ID > r.ID && !slices.Contains(unstarted, o) && sameBlock(o, r)
		}) {
			r.Passed++
		}
	}
	for _, r := range unstarted {
		r.PutBack()
	}
}

// Interrupt puts back the batch of a keeper that went silent, to go on first.
func Interrupt(requests []*request.Request, r *request.Request) {
	for _, m := range Mates(requests, r) {
		m.PutBack()
		m.Interrupted = true
	}
}

// Within leaves out the open requests that need a device that is away, which
// away says by device: "out of reach", or who uses it. They are neither passed over nor waited for.
func Within(requests []*request.Request, away map[string]string) []*request.Request {
	return slices.DeleteFunc(slices.Clone(requests), func(r *request.Request) bool { return r.Open() && Missing(r, away) != "" })
}

// Missing says which device of the request is away and why, or nothing.
func Missing(r *request.Request, away map[string]string) string {
	if pool := r.Pool(); pool != nil {
		for _, name := range pool {
			if _, busy := away[name]; !busy {
				return ""
			}
		}
		return "all devices in " + r.Device + " are unavailable"
	}
	for _, d := range r.Devices() {
		if why, is := away[d]; is {
			return fmt.Sprintf("needs %s, which is %s", d, why)
		}
	}
	return ""
}

func sameBlock(a, b *request.Request) bool {
	return a.Run != nil && b.Run != nil && a.Run.Holder == b.Run.Holder &&
		a.Run.StartedAt.Equal(b.Run.StartedAt) && shareDevice(a, b)
}
