package command

import (
	"slices"
	"strings"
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
	Classified   int              `json:"classified_returns"`
	Avoidable    int              `json:"avoidable_returns"`
	Checks       int              `json:"installation_checks"`
	Mismatches   int              `json:"mismatched_installations"`
	Notices      int              `json:"notices"`
	OwnerNotices int              `json:"owner_notices"`
	Incidents    int              `json:"incidents"`
	Repeats      int              `json:"incident_repeats"`
	Recoveries   int              `json:"recoveries"`
	Offline      map[string]int64 `json:"connection_seconds,omitempty"`
	Open         int              `json:"open"`
	Closed       int              `json:"closed"`
	Failed       int              `json:"failed"`
	Returned     int              `json:"returned"`
	Cancelled    int              `json:"cancelled"`
	Missing      int              `json:"missing_measurement"`
	Claim        distribution     `json:"first_claim"`
	Measurement  distribution     `json:"first_measurement"`
	Reserved     int64            `json:"reserved_request_seconds"`
	Seconds      map[string]int64 `json:"stage_seconds"`
	Reasons      map[string]int64 `json:"reason_seconds"`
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
		case "avoidable", "unavoidable":
			m.Classified++
			if event.Reason == "avoidable" {
				m.Avoidable++
			}
		case "matched", "mismatched":
			m.Checks++
			if event.Reason == "mismatched" {
				m.Mismatches++
			}
			fallthrough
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
	days := flags.Int("compare-days", 0, "")
	include := flags.Bool("events", false, "")
	if _, err := parse(flags, args); err != nil {
		return err
	}
	if *days < 0 || *days > 15 {
		return usageError("--compare-days must be between 0 and 15")
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	q, err := o.load()
	if err != nil {
		return err
	}
	rows, err := updates(q.Queue, q.Requests, "")
	if err != nil {
		return err
	}
	// Outage notices have no request transition row. Count only durable
	// acknowledgements, keyed by opaque submission and incident IDs.
	outages := map[string]int{}
	for receipt := range q.Sent {
		if rest, ok := strings.CutPrefix(receipt, "outage-"); ok && strings.HasSuffix(rest, "-requester") {
			id, _, _ := strings.Cut(rest, "-")
			outages[id]++
		}
	}
	notices := map[int]int{}
	owners := map[int]int{}
	for _, row := range rows {
		if q.Sent[row.Cursor+"-requester"] {
			notices[row.RequestID]++
		}
		if q.Sent[row.Cursor+"-owner"] {
			owners[row.RequestID]++
		}
	}
	grouped := map[string][]store.Event{}
	for _, event := range q.Events {
		grouped[event.ID] = append(grouped[event.ID], event)
	}
	// Follow each submission or incident cohort to the current observation time.
	summarize := func(start, end time.Time) map[string]*targetMetrics {
		targets := map[string]*targetMetrics{}
		for _, r := range q.Requests {
			if !start.IsZero() && (!r.SubmittedAt.After(start) || r.SubmittedAt.After(end)) {
				continue
			}
			events := grouped[eventID(r)]
			if r.State.Closed() && len(events) == 0 && (r.ClosedAt == nil || !r.ClosedAt.After(q.now.Add(-30*24*time.Hour))) {
				continue
			}
			name := metricTarget(r)
			if targets[name] == nil {
				targets[name] = &targetMetrics{Seconds: map[string]int64{}, Reasons: map[string]int64{}}
			}
			targets[name].add(r, events, q.now)
			targets[name].Notices += notices[r.ID] + owners[r.ID] + outages[eventID(r)]
			targets[name].OwnerNotices += owners[r.ID]
		}
		for _, events := range grouped {
			if events[0].Stage != "connection" {
				continue
			}
			if !start.IsZero() && (!events[0].At.After(start) || events[0].At.After(end)) {
				continue
			}
			name := events[0].Target
			if targets[name] == nil {
				targets[name] = &targetMetrics{Seconds: map[string]int64{}, Reasons: map[string]int64{}}
			}
			m := targets[name]
			if m.Offline == nil {
				m.Offline = map[string]int64{}
			}
			for i, event := range events {
				if event.Reason == "reconnected" {
					m.Recoveries++
					continue
				}
				if event.Reason == "no_longer_needed" {
					continue
				}
				if i == 0 {
					m.Incidents++
				} else {
					m.Repeats++
				}
				until := q.now
				if i+1 < len(events) {
					until = events[i+1].At
				}
				m.Offline[event.Reason] += max(0, int64(until.Sub(event.At)/time.Second))
			}
		}
		for _, m := range targets {
			m.Claim.summarize()
			m.Measurement.summarize()
		}
		return targets
	}
	targets := summarize(time.Time{}, q.now)
	result := map[string]any{"window_days": 30, "targets": targets}
	if *days > 0 {
		span := time.Duration(*days) * 24 * time.Hour
		mid := q.now.Add(-span)
		result["comparison"] = map[string]any{"days": *days, "as_of": q.now, "version": version(), "previous": summarize(mid.Add(-span), mid), "current": summarize(mid, q.now)}
	}
	if *include {
		result["events"] = append([]store.Event{}, q.Events...)
	}
	return e.printJSON(result)
}
