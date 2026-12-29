package order

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/request"
)

// Entry is a request that is not closed, with where it stands.
type Entry struct {
	*request.Request
	Place int    `json:"place,omitempty"` // among those its keeper has still to start
	Why   string `json:"why,omitempty"`
}

// Forecast returns the requests that are not closed in the order they run in.
// It plays the queue forward with the rules of Next, as if every estimate were
// right and nothing else arrived. Those that need a device that is away come
// last, without a place.
func Forecast(requests []*request.Request, away map[string]string, now time.Time, allowBackfill bool) []Entry {
	entries := forecast(Within(requests, away), now, away, allowBackfill)
	for _, r := range ranking(now).ranked(requests) {
		if why := Missing(r, away); why != "" {
			entries = append(entries, Entry{Request: r, Why: why})
		}
	}
	return entries
}

func forecast(requests []*request.Request, now time.Time, away map[string]string, allowBackfill bool) []Entry {
	var entries []Entry
	real := map[int]*request.Request{}
	var played []*request.Request // copies, which the play changes
	blocks := map[int]playedBlock{}
	seen := map[int]bool{}
	for _, r := range requests {
		if r.State.Closed() {
			continue
		}
		real[r.ID] = r
		c := *r
		if r.Run != nil {
			run := *r.Run
			c.Run = &run
		}
		played = append(played, &c)
	}
	for _, r := range played {
		if r.State != request.Running {
			continue
		}
		seen[r.ID] = true
		entries = append(entries, Entry{Request: real[r.ID], Why: fmt.Sprintf("with %s since %s", r.Run, r.Run.StartedAt.Format("15:04 MST"))})
		if mates := Mates(played, r); mates[0] == r {
			blocks[r.ID] = playedBlock{mates, r.Run.StartedAt}
		}
	}

	places := map[string]int{}
	for {
		for _, name := range device.Names() {
			b, err := Next(played, name, away, now, allowBackfill)
			if err != nil {
				continue
			}
			b.bind()
			for _, r := range b.Requests {
				if !seen[r.ID] {
					seen[r.ID] = true
					places[name]++
					entries = append(entries, Entry{real[r.ID], places[name], ranking(now).why(real[r.ID], r, b.chosen)})
				}
			}
			for _, r := range b.passed {
				r.Passed++
			}
			for _, r := range b.Requests {
				r.State, r.Run = request.Running, &request.Run{StartedAt: now, LeaseUntil: now.Add(time.Duration(b.minutes) * time.Minute), BackfillFor: b.backfillFor}
			}
			blocks[b.Requests[0].ID] = playedBlock{b.Requests, now}
		}
		if len(blocks) == 0 {
			return entries
		}
		// The block that ends first makes room for the next one.
		var first int
		var end time.Time
		for id, b := range blocks {
			if at := b.end(played); first == 0 || cmp.Or(at.Compare(end), id-first) < 0 {
				first, end = id, at
			}
		}
		blocks[first].finish(played, end)
		delete(blocks, first)
		if end.After(now) {
			now = end
		}
	}
}

// playedBlock is a batch as Forecast runs it.
type playedBlock struct {
	requests []*request.Request
	start    time.Time
}

// minutes is how long the block lasts, and what is left of its last request.
func (b playedBlock) minutes(all []*request.Request) (lasts, left int) {
	for _, r := range b.requests {
		lasts += r.Remaining()
	}
	last := b.requests[len(b.requests)-1]
	if _, limited := ReassessAt(all, last); limited && !last.Unbroken && lasts > blockMinutes {
		left = min(lasts-blockMinutes, last.Remaining())
	}
	return lasts - left, left
}

func (b playedBlock) end(all []*request.Request) time.Time {
	lasts, _ := b.minutes(all)
	return b.start.Add(time.Duration(lasts) * time.Minute)
}

func (b playedBlock) finish(all []*request.Request, now time.Time) {
	_, left := b.minutes(all)
	for _, r := range b.requests {
		r.State = request.Done
	}
	if left > 0 {
		b.requests[len(b.requests)-1].Pause(nil, left, now)
	}
}

// why explains the place of a request: as it is now, as the forecast sees it
// when it starts, and the request its batch was chosen for.
func (at ranking) why(now, then, chosen *request.Request) string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if then != chosen {
		add("joins request %d, same build and setup", chosen.ID)
	} else if now.Interrupted {
		add("its block was interrupted, goes on first")
	} else if exhausted(now) {
		add("passed over twice")
	} else if at.protected(now) {
		add("pair protected after ten minutes waiting")
	} else {
		if now.Urgency != request.Normal {
			add("%s: %s", now.Urgency, strings.Join(strings.Fields(now.UrgencyReason), " "))
		}
		switch {
		case now.State == request.Paused:
			add("had a block, lets others go")
		case yields(now):
			add("long unbroken run, lets others go")
		case now.Urgency == request.Normal:
			add("by arrival")
		}
		if exhausted(then) {
			add("goes after %s", []string{"two others pass", "one more passes"}[now.Passed])
		}
	}
	if now.Passed == 1 {
		add("passed over once")
	}
	if now.Pool() != nil {
		add("estimated on %s", then.Device)
	} else if len(now.Devices()) == 2 {
		add("needs %s at once", strings.Join(slices.Sorted(slices.Values(now.Devices())), " and "))
	}
	return strings.Join(out, "; ")
}
