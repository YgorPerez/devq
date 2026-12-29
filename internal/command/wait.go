package command

import (
	"errors"
	"fmt"
	"time"

	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

// Exit codes of wait, beside 0 for done.
var outcomeExit = map[request.State]int{
	request.Failed:    10,
	request.Returned:  11,
	request.Cancelled: 12,
}

const (
	exitLimit       = 13 // --limit passed first
	exitUnpublished = 14 // the tests passed and the release did not reach both channels
)

// outageLimit is how long wait lives through a remote it cannot reach.
const outageLimit = 30 * time.Minute

// wait measures its own patience with the real clock, not the queue's.
func wait(e env, args []string) error {
	flags := newFlags()
	every := flags.Duration("every", 20*time.Second, "")
	limit := flags.Duration("limit", 0, "")
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	if *every <= 0 {
		return usageError("--every must be more than zero")
	}
	if *limit < 0 {
		return usageError("--limit must not be negative")
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}

	start := time.Now()
	var lost time.Time // when the remote went away, or zero
	for first := true; ; first = false {
		q, err := o.store.Load()
		var unreachable *store.Unreachable
		switch {
		case errors.As(err, &unreachable) && !first:
			if lost.IsZero() {
				lost = time.Now()
				fmt.Fprintf(e.stderr, "devq wait: %v\nStill trying.\n", err)
			} else if time.Since(lost) > outageLimit {
				return err
			}
		case err != nil:
			return err
		default:
			if !lost.IsZero() {
				lost = time.Time{}
				fmt.Fprintln(e.stderr, "devq wait: the queue answers again")
			}
			r, err := q.Get(id)
			if err != nil {
				return err
			}
			if r.Settled() {
				return e.printOutcome(r)
			}
			if *limit > 0 && time.Since(start) >= *limit {
				return exitError{exitLimit, fmt.Sprintf("request %d is still %s after %v", id, stateOf(r), *limit)}
			}
		}
		if *limit > 0 && !lost.IsZero() && time.Since(start) >= *limit {
			return exitError{exitLimit, fmt.Sprintf("the queue could not be reached when the limit of %v passed", *limit)}
		}
		pause := *every
		if *limit > 0 {
			pause = min(pause, max(0, *limit-time.Since(start)))
		}
		time.Sleep(pause)
	}
}

// printOutcome prints a closed request and ends with the code of its state.
func (e env) printOutcome(r *request.Request) error {
	if err := e.printJSON(r); err != nil {
		return err
	}
	if n := len(r.ResultFiles); n > 0 {
		fmt.Fprintf(e.stderr, "Get its %d files with: devq fetch %d\n", n, r.ID)
	}
	if r.State == request.Done {
		if r.Releasing != nil && r.Releasing.State != request.ReleasePublished {
			return exitError{exitUnpublished, fmt.Sprintf("the tests of request %d passed, but its release %s: %s",
				r.ID, map[bool]string{true: "was refused", false: "failed"}[r.Releasing.State == request.ReleaseRefused], oneLine(r.Releasing.Reason))}
		}
		return nil
	}
	msg := fmt.Sprintf("request %d is %s", r.ID, r.State)
	if r.Reason != "" {
		msg += ": " + oneLine(r.Reason)
	}
	return exitError{outcomeExit[r.State], msg}
}

// stateOf is the state of a request for people, with that of its release.
func stateOf(r *request.Request) string {
	if r.Releasing == nil {
		return string(r.State)
	}
	return fmt.Sprintf("%s, with its release %s", r.State, r.Releasing.State)
}
