package command

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"time"

	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

const requesterGrace = 5 * time.Minute

// The requester thread stays local to wait. Only an opaque subscription
// and a receipt for this request and incident cross machine boundaries.
func outageCursor(r *request.Request, incident string) string {
	sum := sha256.Sum256([]byte(eventID(r) + "/outage/" + incident))
	return fmt.Sprintf("outage-%s-%x", eventID(r), sum[:12])
}

func (w *watcher) outage(q *store.Queue, name string) {
	key := outOfReach.of(name)
	w.trouble(key, awayLimit, "%s is out of reach and requests wait for it. Turn it on, check its network and that it allows debugging. It said: %s", name, w.state.Away[name])
	t := w.state.Problems[key]
	i, ok := w.state.Recovery[name]
	if !ok || w.state.Watched-t.Since < t.After {
		return
	}
	i.Prolonged = true
	w.state.Recovery[name] = i
	t.deferOwner = false
	for _, r := range q.Requests {
		if !r.Open() || !slices.Contains(r.Devices(), name) || !q.Subscribed[subscription(r)] {
			continue
		}
		// A local client or service failure can be resolved by the keeper.
		// Keep the existing fallback when there is no subscribed waiter.
		waiting := !q.Sent[outageCursor(r, i.ID)+"-requester"] && w.state.Watched-t.Since < t.After+requesterGrace
		if i.Failure == "service" || i.Failure == "stale_client" || waiting {
			t.deferOwner = true
			return
		}
	}
}

func (s *eventStream) notifyOutages(o *opened, r *request.Request, incidents map[string]store.Incident) error {
	for _, name := range r.Devices() {
		i := incidents[name]
		if !i.Prolonged || i.ID == "" {
			continue
		}
		switch i.Failure {
		case "route", "identity", "authorization", "service", "stale_client":
		default:
			return fmt.Errorf("unknown connection failure category for %s", name)
		}
		text := fmt.Sprintf("Request %d. %s has a prolonged %s failure. Run devq explain %d and check alternatives with the keeper.", r.ID, name, i.Failure, r.ID)
		if err := o.sendOnce(s.settings.server(), s.thread, outageCursor(r, i.ID), "requester", text); err != nil {
			return err
		}
	}
	return nil
}
