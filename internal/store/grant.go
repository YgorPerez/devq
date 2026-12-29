package store

import "time"

// Grant records the latest explicit decision per device and scope.
// Queue commits retain previous decisions independently of request text.
type Grant struct {
	Request       int       `json:"request,omitempty"`
	DebugSHA      string    `json:"debug_sha256,omitempty"`
	Version       string    `json:"version,omitempty"`
	Plays         int       `json:"plays,omitempty"`
	Seconds       int       `json:"seconds,omitempty"`
	ResumeSeconds int       `json:"resume_seconds,omitempty"`
	Used          int       `json:"used,omitempty"`
	Resumed       bool      `json:"resumed,omitempty"`
	Actor         string    `json:"actor"`
	Target        string    `json:"target"`
	Scope         string    `json:"scope"`
	Source        string    `json:"source"`
	At            time.Time `json:"at"`
}

func (q *Queue) Released(name string) time.Time {
	g := q.Grants[name+"/busy"]
	if g.Target == name && g.Scope == "busy" && g.Actor != "" && (g.Source == "command" || g.Source == "message") {
		return g.At
	}
	return time.Time{}
}
