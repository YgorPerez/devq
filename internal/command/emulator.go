package command

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/request"
)

func (q *queue) offer(r *request.Request, away map[string]string) *preflight.Offer {
	if !r.Open() {
		return nil
	}
	reason := order.Missing(r, away)
	targets := r.Devices()
	if reason != "" {
		targets = slices.DeleteFunc(targets, func(d string) bool { return away[d] == "" })
		if r.SecondDevice != "" && len(targets) > 1 {
			return &preflight.Offer{Reason: reason, Unavailable: "both physical endpoints unavailable"}
		}
	} else if q.now.Sub(r.SubmittedAt) >= 10*time.Minute {
		reason = "waiting 10 minutes"
	} else {
		return nil
	}
	return preflight.Suggest(r.Spec, targets, q.now, reason)
}

// A local receipt prevents duplicate prompts across concurrent and resumed waits.
// The queue remains untouched. Inspection always shows the current alternative.
func (o *opened) notifyOffer(q *queue, r *request.Request, away map[string]string) error {
	offer := q.offer(r, away)
	if offer == nil || offer.Lane == "" {
		return nil
	}
	dir, err := dirs.Cache()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "offer-"+eventID(r))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(o.stderr, "request %d: emulator offer %s for %s (%s); ignore to keep your place\n", r.ID, offer.Lane, offer.Device, oneLine(offer.Reason))
	return err
}
