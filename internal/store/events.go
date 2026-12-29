package store

import (
	"slices"
	"time"
)

const eventFile = "metrics.json"

// Event contains only operational codes. Request payloads stay in requests/.
type Event struct {
	ID          string    `json:"id"`
	At          time.Time `json:"at"`
	Role        string    `json:"role"`
	Version     string    `json:"version"`
	Target      string    `json:"target"`
	Attempt     int       `json:"attempt"`
	Stage       string    `json:"stage"`
	Reason      string    `json:"reason"`
	Restoration string    `json:"restoration,omitempty"`
	Elapsed     int64     `json:"elapsed_seconds"`
}

func (q *Queue) Expire(now time.Time) {
	cutoff := now.Add(-30 * 24 * time.Hour)
	q.Events = slices.DeleteFunc(q.Events, func(e Event) bool { return !e.At.After(cutoff) })
}
