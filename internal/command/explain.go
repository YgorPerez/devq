package command

import (
	"fmt"
	"time"

	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

type explanation struct {
	Mixed    *request.Mixed   `json:"mixed,omitempty"`
	Emulator *preflight.Offer `json:"emulator,omitempty"`
	*store.Incident
	Stage       string    `json:"stage"`
	Reason      string    `json:"reason"`
	Age         int64     `json:"age_seconds"`
	Evidence    time.Time `json:"last_evidence"`
	Role        string    `json:"role"`
	Next        string    `json:"next_step"`
	Uncertainty string    `json:"uncertainty"`
}

type described struct {
	order.Entry
	Wait explanation `json:"wait"`
}

func (q *queue) describe(r order.Entry, hold string, away map[string]string, incidents map[string]store.Incident) explanation {
	x := explanation{
		Mixed: r.Mixed, Emulator: q.offer(r.Request, away),
		Stage: "eligibility", Reason: r.Why, Evidence: r.SubmittedAt, Role: "keeper",
		Next: "check availability and claim", Uncertainty: "order is an estimate; availability unconfirmed",
	}
	end := q.now
	if r.Run != nil {
		x.Evidence = r.Run.StartedAt
	}
	last := q.latest(r.Request)
	if last.At.After(x.Evidence) {
		x.Evidence = last.At
	}
	switch {
	case r.State.Closed():
		x.Stage, x.Reason, x.Role, x.Next, x.Uncertainty = "closed", string(r.State), "requester", "review result", "outcome reported by queue"
		if r.ClosedAt != nil {
			end = *r.ClosedAt
			x.Evidence = end
		}
		if d := r.Delivery; d != nil {
			if d.DeliveredAt == nil {
				x.Stage, x.Reason, x.Role, x.Next, x.Uncertainty, x.Evidence = "delivery", "files pending", "keeper", "send result files", "receipt unconfirmed", d.AskedAt
				end = q.now
			} else {
				x.Evidence = *d.DeliveredAt
				end = x.Evidence
			}
		}
	case hold != "":
		x.Stage, x.Reason, x.Next = "hold", hold, "claim both devices when free"
	case r.Interrupted:
		x.Stage, x.Next = "recovery", "reclaim interrupted block"
	case r.State == request.Running:
		x.Stage, x.Next, x.Uncertainty = "claim", "check readiness and renew lease", "claim does not establish measurement"
		if !last.At.Before(r.Run.StartedAt) && (last.Reason == "reported" || last.Reason == "renewed" && last.Stage != "claim") {
			x.Stage, x.Reason, x.Uncertainty = last.Stage, "keeper reported "+last.Stage, "last keeper report; progress unconfirmed"
			x.Next = map[string]string{"readiness": "verify prerequisites", "measurement": "record result", "recovery": "verify readiness before retry", "restoration": "verify restoration and finish"}[last.Stage]
			if last.Restoration != "" {
				x.Reason += " " + last.Restoration
			}
		}
		if !q.now.Before(r.Run.LeaseUntil) {
			x.Stage, x.Reason, x.Role, x.Next, x.Uncertainty = "recovery", "lease expired", "standby", "verify keeper and recover lease", "keeper activity unknown, restoration unverified"
			x.Incident = &store.Incident{Failure: "lease"}
		}
	case r.Place == 0:
		x.Stage, x.Next = "hold", "recheck unavailable devices"
	case r.State == request.Paused:
		x.Stage, x.Next = "pause", "resume when eligible"
	}
	if r.State == request.Running || r.Open() && r.Place == 0 {
		for _, d := range r.Devices() {
			if incident, ok := incidents[d]; ok {
				x.Incident = &incident
				x.Stage, x.Role, x.Next, x.Uncertainty, x.Evidence = "recovery", "watcher", "retry "+d+" at "+incident.Retry.Format(time.RFC3339), "restoration unverified", incident.Checked
				if r.State == request.Running {
					x.Reason, x.Next, x.Role = "lease ownership unconfirmed", "verify lease on "+d, "standby"
				}
				break
			}
		}
	}
	x.Age = max(0, int64(end.Sub(r.SubmittedAt)/time.Second))
	return x
}

func (x explanation) summary(why string) string {
	label := x.Stage
	if x.Reason != why {
		label += ": " + oneLine(x.Reason)
	}
	if o := x.Emulator; o != nil {
		if o.Lane != "" {
			label += " | emulator offer " + o.Lane + " for " + o.Device
		} else {
			label += " | emulator unavailable: " + oneLine(o.Unavailable)
		}
	}
	return fmt.Sprintf("%s | age %s | evidence %s | %s: %s (%s)", label, time.Duration(x.Age)*time.Second, x.Evidence.Format(time.RFC3339), x.Role, x.Next, x.Uncertainty)
}

func explain(e env, args []string) error { return inspect(e, args, true) }
