package command

import (
	"crypto/rand"
	"encoding/json"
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
	"github.com/YgorPerez/devq/internal/session"
)

const offerDelay = 10 * time.Minute

// Project this candidate onto its physical keeper before ordinary ranking.
// A failed ranking or competing push discards the entire projection.
func (q *queue) reserveMixed(id int, physical string, away map[string]string) (*request.Mixed, error) {
	r, err := q.Get(id)
	if err != nil {
		return nil, err
	}
	if !r.Open() || r.SecondDevice == "" || !slices.Contains(r.Devices(), physical) || away[physical] != "" {
		return nil, fmt.Errorf("request %d needs an open pair with %s available", id, physical)
	}
	inv, err := preflight.Load()
	if err != nil {
		return nil, err
	}
	if !inv.Enabled || inv.Probe == "" || !filepath.IsAbs(inv.MixedRunner) {
		return nil, errors.New("enable preflight with a probe and absolute mixed_runner after upgrading all executors")
	}
	peer := r.Device
	if peer == physical {
		peer = r.SecondDevice
	}
	if away[peer] == "" && q.now.Sub(r.SubmittedAt) < offerDelay {
		return nil, fmt.Errorf("no emulator offer for %s yet", peer)
	}
	offer := preflight.Suggest(r.Spec, []string{peer}, q.now, "mixed", q.reservedLanes())
	if offer.Lane == "" {
		return nil, errors.New(offer.Unavailable)
	}
	plan := inv.Evaluate(r.Spec, q.now)
	delete(plan, peer)
	if err := plan.Require(false, true); err != nil {
		return nil, err
	}
	r.Mixed = &request.Mixed{Physical: physical, Simulated: peer, Lane: offer.Lane, Attempt: rand.Text()}
	return r.Mixed, nil
}

func (q *queue) reservedLanes() map[string]int {
	reserved := map[string]int{}
	for _, r := range q.Requests {
		if r.Mixed != nil {
			reserved[r.Mixed.Lane] = r.ID
		}
	}
	return reserved
}

func (q *queue) mixedResult(r *request.Request, outcome request.State, result json.RawMessage) (json.RawMessage, error) {
	m := r.Mixed
	s, err := session.Find(m.Physical)
	if err != nil && !errors.As(err, new(*session.None)) {
		return nil, err
	}
	if m.Started && (s == nil || s.Mixed == nil || *s.Mixed != *m || s.Report == nil) {
		return nil, errors.New("close the mixed session before releasing its reservation")
	}
	if outcome != request.Done {
		return result, nil
	}
	if why := preflight.EmulationBlocked(r.Requirements); why != "" {
		return nil, errors.New(why)
	}
	if !m.Started || s.Request != r.ID || s.Report.EndedEarly != "" || len(s.Report.Left) > 0 || len(s.Report.NotPutBack) > 0 || len(s.Report.Runs) != 1 || !q.now.Before(r.Run.LeaseUntil) {
		return nil, errors.New("need a completed, restored mixed session for this attempt")
	}
	run := s.Report.Runs[0]
	if run.Request != r.ID || run.EndedAt == nil || run.Spoiled {
		return nil, errors.New("mixed session run incomplete or spoiled")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(result, &obj); err != nil {
		return nil, err
	}
	for _, name := range []string{"physical", "simulated"} {
		var evidence map[string]json.RawMessage
		if json.Unmarshal(obj[name], &evidence) != nil || len(evidence) == 0 {
			return nil, errors.New("provide separate nonempty physical and simulated evidence objects")
		}
	}
	obj["endpoints"], err = json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(obj)
}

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
	} else if q.now.Sub(r.SubmittedAt) >= offerDelay {
		reason = fmt.Sprintf("waiting %d minutes", offerDelay/time.Minute)
	} else {
		return nil
	}
	return preflight.Suggest(r.Spec, targets, q.now, reason, q.reservedLanes())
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
