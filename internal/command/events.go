package command

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"time"

	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

func eventID(r *request.Request) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d/%d", r.ID, r.SubmittedAt.UnixNano())))
	return fmt.Sprintf("%x", sum[:12])
}

func metricTarget(r *request.Request) string {
	if _, ok := device.Find(r.Device); !ok && r.Pool() == nil {
		return "unknown"
	}
	if r.SecondDevice == "" {
		return r.Device
	}
	if _, ok := device.Find(r.SecondDevice); !ok {
		return "unknown"
	}
	return r.Device + "+" + r.SecondDevice
}

func (q *queue) latest(r *request.Request) store.Event {
	id := eventID(r)
	for i := len(q.Events) - 1; i >= 0; i-- {
		if q.Events[i].ID == id {
			return q.Events[i]
		}
	}
	return store.Event{}
}

func (q *queue) record(r *request.Request, stage, reason, role, outcome string) {
	last := q.latest(r)
	attempt := last.Attempt
	if reason == "claimed" {
		attempt++
	}
	if r.Run != nil {
		attempt = max(attempt, 1)
	}
	q.Events = append(q.Events, store.Event{
		ID: eventID(r), At: q.now, Target: metricTarget(r), Version: version(),
		Stage: stage, Reason: reason, Role: role, Attempt: attempt, Restoration: outcome,
		Elapsed: max(0, int64(q.now.Sub(r.SubmittedAt)/time.Second)),
	})
}

type transition struct {
	release                 request.ReleaseState
	state                   request.State
	interrupted             bool
	off, held               bool
	asked, delivered, lease time.Time
}

func (q *queue) transitions() map[int]transition {
	out := map[int]transition{}
	away := q.away(nil)
	holds := order.Holds(q.Requests, away, q.now)
	for _, r := range q.Requests {
		t := transition{state: r.State, interrupted: r.Interrupted}
		if r.Releasing != nil {
			t.release = r.Releasing.State
		}
		if r.State == request.Running {
			t.lease = r.Run.LeaseUntil
		}
		if r.Open() {
			t.off = order.Missing(r, away) != ""
			t.held = holds[r.ID] != ""
		}
		if d := r.Delivery; d != nil {
			t.asked = d.AskedAt
			if d.DeliveredAt != nil {
				t.delivered = *d.DeliveredAt
			}
		}
		out[r.ID] = t
	}
	return out
}

// Compare within the store's retry callback so rejected pushes leave no events.
func (q *queue) recordChanges(before map[int]transition) {
	after := q.transitions()
	for _, r := range q.Requests {
		a, b := before[r.ID], after[r.ID]
		if a.state == request.Running && b.state == request.Running && a.lease != b.lease {
			last := q.latest(r)
			if last.At.Before(r.Run.StartedAt) {
				last.Stage = "claim"
				last.Restoration = ""
			}
			q.record(r, last.Stage, "renewed", "keeper", last.Restoration)
		}
		if a == b && !(b.held && q.latest(r).Stage != "hold") {
			continue
		}
		if a.state != b.state || a.interrupted != b.interrupted || a.off != b.off || b.held || a.held {
			switch {
			case r.State == request.Cancelled:
				q.record(r, "closed", "cancelled", "requester", "")
			case r.State == request.Done || r.State == request.Failed || r.State == request.Returned:
				q.record(r, "closed", string(r.State), "keeper", "")
			case r.State == request.Running:
				q.record(r, "claim", "claimed", "keeper", "")
			case b.held:
				q.record(r, "hold", "pair", "keeper", "")
			case b.interrupted:
				q.record(r, "recovery", "interrupted", "standby", "")
			case b.off:
				q.record(r, "hold", "owner_use", "keeper", "")
			case r.State == request.Paused:
				q.record(r, "pause", "paused", "keeper", "")
			case a.state == "":
				q.record(r, "eligibility", "submitted", "requester", "")
			default:
				q.record(r, "eligibility", "requeued", "keeper", "")
			}
		}
		if a.release != b.release {
			q.record(r, "release", string(b.release), "publisher", "")
		}
		if a.asked != b.asked {
			q.record(r, "delivery", "pending", "keeper", "")
		}
		if a.delivered != b.delivered && !b.delivered.IsZero() {
			q.record(r, "delivered", "sent", "keeper", "")
		}
	}
}

func stage(e env, args []string) error {
	flags := newFlags()
	holder := holderFlags(flags)
	outcome := flags.String("outcome", "", "")
	pos, err := parse(flags, args, "request id", "stage")
	if err != nil {
		return err
	}
	id, err := toID(pos[0])
	if err != nil {
		return err
	}
	name := pos[1]
	if !slices.Contains([]string{"readiness", "measurement", "recovery", "restoration", "installation"}, name) {
		return usageError("unknown stage")
	}
	reason := "reported"
	if name == "installation" {
		if *outcome != "matched" && *outcome != "mismatched" {
			return usageError("installation requires --outcome matched or mismatched")
		}
		reason = *outcome
		*outcome = ""
	}
	if *outcome != "" && (name != "restoration" || (*outcome != "verified" && *outcome != "unverified")) {
		return usageError("only restoration accepts --outcome verified or unverified")
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	return o.change("Record keeper stage", func(q *queue) error {
		r, err := q.held(id, holder)
		if err != nil {
			return err
		}

		if !q.now.Before(r.Run.LeaseUntil) {
			return fmt.Errorf("lease expired for request %d", id)
		}
		if _, err := q.unstartedMates(r); err != nil {
			return err
		}
		last := q.latest(r)
		if last.Stage != name || (name == "installation" && last.Reason != reason) || last.Restoration != *outcome || last.At.Before(r.Run.StartedAt) {
			q.record(r, name, reason, "keeper", *outcome)
		}
		return nil
	})
}

// One observation per probe, independent of how many requests need the device.
func (w *watcher) recordConnections(o *opened, before map[string]store.Incident) error {
	after := w.state.Recovery
	role := "primary"
	if !w.primary() {
		role = "standby"
	}

	for _, name := range device.Names() {
		prev, current := before[name], after[name]
		if prev == current {
			continue
		}
		reason := current.Failure
		id := current.ID
		at := current.Checked
		if id == "" {
			id = prev.ID
			at = o.now
			reason = "no_longer_needed"
			if l, ok := w.looks[name]; ok && l.err == nil && l.at.After(prev.Checked) {
				reason = "reconnected"
			}
		}
		if id == "" {
			continue
		}
		hash := sha256.Sum256([]byte(id))
		event := store.Event{ID: fmt.Sprintf("%x", hash[:12]), At: at, Target: name, Stage: "connection", Reason: reason, Role: role, Version: version()}
		w.state.PendingConnections = append(w.state.PendingConnections, event)
	}
	if len(w.state.PendingConnections) == 0 {
		return nil
	}
	return w.flushConnections(o)
}

// Keep the original observation time across failures. A crash after push
// can replay the batch, so merge it idempotently on every Git retry.
func (w *watcher) flushConnections(o *opened) error {
	if err := w.save(); err != nil {
		return err
	}
	if err := o.store.Change("Record connection checks", o.now, func(q *store.Queue) error {
		for _, event := range w.state.PendingConnections {
			if !slices.Contains(q.Events, event) {
				q.Events = append(q.Events, event)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	w.state.PendingConnections = nil
	return nil
}
