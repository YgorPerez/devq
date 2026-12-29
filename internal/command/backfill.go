package command

import (
	"errors"
	"fmt"
	"strings"

	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/session"
	"github.com/YgorPerez/devq/internal/store"
)

// A fresh lease on the other device is not evidence of remaining work.
// Recheck on claims, renewals, session commands and watcher passes, even before our deadline.
func (q *queue) backfillDue(r *request.Request) bool {
	if r.State != request.Running || r.Run.BackfillFor == 0 {
		return false
	}
	if !q.now.Before(r.Run.LeaseUntil) {
		return true
	}
	pair, err := q.Get(r.Run.BackfillFor)
	if err != nil || !pair.Open() {
		return true
	}
	return order.BackfillDeadline(q.Requests, pair, r.Device, r.Run.StartedAt).Before(r.Run.LeaseUntil)
}

// Only the machine holding the session can acknowledge restoration. Keep
// the reservation until the holder has stopped the run and released the lock.
func stopBackfillSession(r *request.Request) error {
	if r.Run.BackfillFor == 0 {
		return nil
	}
	here, err := thisMachine()
	if err != nil {
		return err
	}
	if !strings.EqualFold(here, r.Run.Machine) {
		return fmt.Errorf("backfill %d must stop on %s", r.ID, r.Run.Machine)
	}
	s, err := session.Find(r.Device)
	if errors.As(err, new(*session.None)) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.BackfillFor != r.Run.BackfillFor || s.Request != r.ID || s.Holder != r.Run.String() || !s.LeaseUntil.Equal(r.Run.LeaseUntil) {
		if s.Report != nil {
			return nil
		}
		return fmt.Errorf("request %d cannot close a different session on %s", r.ID, r.Device)
	}
	_, report, err := s.Tell(session.Order{Do: "close"})
	var ended *session.Ended
	if errors.As(err, &ended) {
		report, err = ended.Report, nil
	}
	if err != nil {
		return err
	}
	if len(report.NotPutBack) > 0 || len(report.Left) > 0 || report.EndedEarly == "its process is gone" {
		return fmt.Errorf("backfill %d restoration unverified: inspect the session report before release", r.ID)
	}
	return nil
}

func (q *queue) stopBackfills() (bool, error) {
	stopped := false
	for _, r := range q.Requests {
		if !q.backfillDue(r) {
			continue
		}
		here, err := thisMachine()
		if err != nil {
			return false, err
		}
		if !strings.EqualFold(here, r.Run.Machine) {
			continue
		}
		if err := stopBackfillSession(r); err != nil {
			return false, err
		}
		// Time alone proves no progress. Keep the previous checkpoint.
		stopped = true
		r.Pause(r.Progress, r.Remaining(), q.now)
	}
	return stopped, nil
}

// A competing keeper may already have acknowledged the stop.
var errNoBackfill = errors.New("no local backfill needs stopping")

func (o *opened) recheckBackfills() (*store.Queue, error) {
	var after *store.Queue
	err := o.change("Recheck protected pair backfill", func(q *queue) error {
		after = q.Queue
		stopped, err := q.stopBackfills()
		if err == nil && !stopped {
			return errNoBackfill
		}
		return err
	})
	if errors.Is(err, errNoBackfill) {
		err = nil
	}
	return after, err
}
