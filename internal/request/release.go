package request

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ReleaseState is where the release that a request asked for is.
type ReleaseState string

const (
	ReleaseWaiting   ReleaseState = "waiting"   // for the machine that releases
	ReleaseRunning   ReleaseState = "running"   // the release command was started, which happens once
	ReleasePublished ReleaseState = "published" // in both channels
	ReleaseRefused   ReleaseState = "refused"   // it was not started
	ReleaseFailed    ReleaseState = "failed"    // it was started and did not reach both channels
)

// Release is the release of Finder that follows a request whose tests passed.
type Release struct {
	State     ReleaseState `json:"state"`
	AskedAt   time.Time    `json:"asked_at"`
	Machine   string       `json:"machine,omitempty"` // the one that took it
	Version   string       `json:"version,omitempty"`
	Code      int          `json:"code,omitempty"`
	StartedAt *time.Time   `json:"started_at,omitempty"`
	EndedAt   *time.Time   `json:"ended_at,omitempty"`
	Reason    string       `json:"reason,omitempty"` // why it ended as it did, and what is published
	Told      bool         `json:"told,omitempty"`   // notification sent or routed to the subscribed waiter
}

// Ended says that nothing more happens to the release.
func (r *Release) Ended() bool { return r.State != ReleaseWaiting && r.State != ReleaseRunning }

// Settled says that nothing more happens to the request, its release included.
func (r *Request) Settled() bool {
	return r.State.Closed() && (r.Releasing == nil || r.Releasing.Ended())
}

// AskRelease follows Finish when every device test of the request passed.
func (r *Request) AskRelease(now time.Time) error {
	switch {
	case r.ReleaseCommit == "":
		return fmt.Errorf("request %d does not ask for a release", r.ID)
	case r.State != Done:
		return fmt.Errorf("request %d is %s, and only one whose tests passed is released", r.ID, r.State)
	case r.Releasing != nil:
		return fmt.Errorf("the release of request %d is already %s", r.ID, r.Releasing.State)
	}
	r.Releasing = &Release{State: ReleaseWaiting, AskedAt: now}
	return nil
}

// TakeRelease gives a waiting release to a machine. No release is taken twice.
func (r *Request) TakeRelease(machine string, now time.Time) error {
	switch {
	case r.State != Done || r.Releasing == nil:
		return fmt.Errorf("request %d has no release to make", r.ID)
	case r.Releasing.State != ReleaseWaiting:
		return fmt.Errorf("the release of request %d is already %s on %s", r.ID, r.Releasing.State, r.Releasing.Machine)
	}
	r.Releasing.State, r.Releasing.Machine, r.Releasing.StartedAt = ReleaseRunning, machine, &now
	return nil
}

var (
	lockName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._#-]{0,59}$`)
	// The release command gives these names a meaning of its own: what waits in
	// teste for the Owner, and the releases of the routine that repairs failures.
	reservedLock = regexp.MustCompile(`(?i)^(owner$|failure )`)
)

func (s Spec) checkRelease(problem func(field, format string, args ...any)) {
	if s.ReleaseCommit == "" {
		if s.ReleaseLock != "" || len(s.ReleaseNotes) > 0 {
			problem("release_commit", "is missing: the full commit to release")
		}
		return
	}
	if !commitHex.MatchString(s.ReleaseCommit) {
		problem("release_commit", "must be a full commit, 40 lower-case hex digits")
	}
	switch {
	case s.ReleaseLock == "":
		problem("release_lock", "is missing: the name under which you hold the release lock")
	case !lockName.MatchString(s.ReleaseLock):
		problem("release_lock", "must be up to 60 letters, digits, spaces and . _ # -, and begin with a letter or digit")
	case reservedLock.MatchString(s.ReleaseLock):
		problem("release_lock", "%q belongs to somebody else's releases: take the lock under a name of your own", s.ReleaseLock)
	}
	if len(s.ReleaseNotes) == 0 {
		problem("release_notes", "is missing: a list of what is new, for the people who use the app")
	} else if slices.ContainsFunc(s.ReleaseNotes, func(n string) bool { return blank(n) || strings.ContainsAny(n, "\r\n") }) {
		problem("release_notes", "has a blank note or one of several lines")
	}
}
