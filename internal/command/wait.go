package command

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"time"

	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
	"github.com/YgorPerez/devq/internal/t3"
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
	events := flags.Bool("events", false, "")
	thread := flags.String("notify", "", "")
	after := flags.String("after", "", "")
	ids, err := requestIDs(flags, args)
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

	settings, err := noticeSettings(*thread)
	if err != nil {
		return err
	}
	stream := *events || *after != "" || *thread != ""
	s := eventStream{enabled: stream, settings: settings, thread: *thread, after: *after}
	start := time.Now()
	var lost time.Time // when the remote went away, or zero
	for first := true; ; first = false {
		results, err := s.poll(o, ids)
		var unreachable *store.Unreachable
		switch {
		case errors.As(err, &unreachable) && (!first || len(ids) > 1 || stream):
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
			var pending *request.Request
			for _, r := range results {
				if !r.Settled() && pending == nil {
					pending = r
				}
			}
			if pending == nil {
				if !stream {
					var output any = results
					if len(results) == 1 {
						output = results[0]
					}
					if err := e.printJSON(output); err != nil {
						return err
					}
				}
				var outcomes []error
				for _, r := range results {
					outcomes = append(outcomes, e.outcome(r))
				}
				return errors.Join(outcomes...)
			}
			if *limit > 0 && time.Since(start) >= *limit {
				return exitError{exitLimit, fmt.Sprintf("request %d is still %s after %v", pending.ID, stateOf(pending), *limit)}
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

type eventStream struct {
	enabled       bool
	settings      *watchSettings
	subscribed    bool
	thread, after string
}

func noticeSettings(thread string) (*watchSettings, error) {
	var settings *watchSettings
	var err error
	if thread != "" {
		if err := t3.CheckThread(thread); err != nil {
			return nil, usageError("requester thread %v", err)
		}
		settings, err = readWatchSettings()
		if err != nil {
			return nil, err
		}
		if settings == nil {
			return nil, usageError("--notify requires local T3 settings")
		}
		if err := settings.server().Check(); err != nil {
			return nil, err
		}
		if thread == settings.Owner {
			return nil, usageError("the requester must differ from the owner")
		}
		if err := t3.CheckThread(settings.Owner); err != nil {
			return nil, fmt.Errorf("owner thread %w", err)
		}
	}

	return settings, nil
}

func (s *eventStream) poll(o *opened, ids []int) ([]*request.Request, error) {
	q, err := o.store.Load()
	if err != nil {
		return nil, err
	}
	results, err := selected(q, ids)
	if err != nil {
		return nil, err
	}
	o.now, err = clock.Now()
	if err != nil {
		return nil, err
	}
	if s.enabled {
		if err := s.emit(o, q, results); err != nil {
			return nil, err
		}
	}
	current := &queue{q, o.now}
	var away map[string]string
	incidents := map[string]store.Incident{}
	for _, r := range results {
		if !r.Open() {
			continue
		}
		if away == nil {
			away = current.away(o.awayNow(incidents))
		}
		if s.thread != "" {
			if err := s.notifyOutages(o, r, incidents); err != nil {
				return nil, err
			}
		}
		if err := o.notifyOffer(current, r, away); err != nil {
			fmt.Fprintln(o.stderr, "warning:", err)
		}
	}
	return results, nil
}

func (s *eventStream) emit(o *opened, q *store.Queue, results []*request.Request) error {
	q.Expire(o.now)
	rows, err := updates(q, results, s.after)
	if err != nil {
		return err
	}
	if s.settings != nil && !s.subscribed {
		if err := o.subscribe(results); err != nil {
			return err
		}
		s.subscribed = true
	}
	restoration := map[int]string{}
	for _, row := range rows {
		if row.Stage == "restoration" && row.Reason == "reported" && row.Restoration != "" {
			restoration[row.RequestID] = row.Cursor
		}
	}
	for _, row := range rows {
		if s.thread != "" {
			r, err := q.Get(row.RequestID)
			if err != nil {
				return err
			}
			if err := o.notify(s.settings, s.thread, row, r, restoration[row.RequestID]); err != nil {
				return err
			}
		}
		if err := json.NewEncoder(o.stdout).Encode(row); err != nil {
			return err
		}
		s.after = row.Cursor
	}

	return nil
}

func requestIDs(flags *flag.FlagSet, args []string) ([]int, error) {
	pos, err := arguments(flags, args)
	if err != nil {
		return nil, err
	}
	if len(pos) == 0 {
		return nil, usageError("missing request id")
	}
	var ids []int
	seen := map[int]bool{}
	for _, s := range pos {
		id, err := toID(s)
		if err != nil {
			return nil, err
		}
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	return ids, nil
}

func (e env) outcome(r *request.Request) error {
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
