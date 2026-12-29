package command

import (
	"slices"
	"time"

	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

type distribution struct {
	Samples int    `json:"samples"`
	P50     *int64 `json:"p50_seconds"`
	P90     *int64 `json:"p90_seconds"`
	values  []int64
}

// Nearest rank, with null percentiles for an empty sample.
func (d *distribution) summarize() {
	slices.Sort(d.values)
	d.Samples = len(d.values)
	if d.Samples > 0 {
		d.P50 = &d.values[(d.Samples*50-1)/100]
		d.P90 = &d.values[(d.Samples*90-1)/100]
	}
}

type targetMetrics struct {
	Open        int              `json:"open"`
	Closed      int              `json:"closed"`
	Failed      int              `json:"failed"`
	Returned    int              `json:"returned"`
	Cancelled   int              `json:"cancelled"`
	Missing     int              `json:"missing_measurement"`
	Claim       distribution     `json:"first_claim"`
	Measurement distribution     `json:"first_measurement"`
	Reserved    int64            `json:"reserved_request_seconds"`
	Seconds     map[string]int64 `json:"stage_seconds"`
	Reasons     map[string]int64 `json:"reason_seconds"`
}

func (m *targetMetrics) add(r *request.Request, events []store.Event, now time.Time) {
	if r.State.Closed() {
		m.Closed++
		switch r.State {
		case request.Failed:
			m.Failed++
		case request.Returned:
			m.Returned++
		case request.Cancelled:
			m.Cancelled++
		}
	} else {
		m.Open++
	}
	seen := map[string]bool{}
	for i, event := range events {
		if !seen[event.Stage] && event.Reason != "renewed" {
			switch event.Stage {
			case "claim":
				m.Claim.values = append(m.Claim.values, event.Elapsed)
			case "measurement":
				m.Measurement.values = append(m.Measurement.values, event.Elapsed)
			}
			seen[event.Stage] = true
		}
		if event.Stage == "closed" || event.Stage == "delivered" {
			continue
		}
		end := now
		if i+1 < len(events) {
			end = events[i+1].At
		} else if r.ClosedAt != nil && event.Stage != "delivery" {
			end = *r.ClosedAt
		}
		seconds := max(0, int64(end.Sub(event.At)/time.Second))
		// Count each reserved member, including those that never measured.
		// A standby's interrupted recovery event is already back in the queue.
		switch event.Reason {
		case "claimed", "reported", "renewed":
			m.Reserved += seconds
		}
		m.Seconds[event.Stage] += seconds
		m.Reasons[event.Reason] += seconds
	}
	if r.State.Closed() && !seen["measurement"] {
		m.Missing++
	}
}

func metrics(e env, args []string) error {
	flags := newFlags()
	include := flags.Bool("events", false, "")
	if _, err := parse(flags, args); err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	q, err := o.load()
	if err != nil {
		return err
	}
	grouped := map[string][]store.Event{}
	for _, event := range q.Events {
		grouped[event.ID] = append(grouped[event.ID], event)
	}
	targets := map[string]*targetMetrics{}
	for _, r := range q.Requests {
		events := grouped[eventID(r)]
		if r.State.Closed() && len(events) == 0 && (r.ClosedAt == nil || !r.ClosedAt.After(q.now.Add(-30*24*time.Hour))) {
			continue
		}
		name := metricTarget(r)
		if targets[name] == nil {
			targets[name] = &targetMetrics{Seconds: map[string]int64{}, Reasons: map[string]int64{}}
		}
		targets[name].add(r, events, q.now)
	}
	for _, m := range targets {
		m.Claim.summarize()
		m.Measurement.summarize()
	}
	result := map[string]any{"window_days": 30, "targets": targets}
	if *include {
		result["events"] = append([]store.Event{}, q.Events...)
	}
	return e.printJSON(result)
}
