package command

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
	"time"

	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/request"
)

// pause ends a block. The other requests of the batch have not started, since a
// device runs one at a time, and go back with it.
func pause(e env, args []string) error {
	flags := newFlags()
	progressFile := flags.String("progress", "", "")
	human := flags.Bool("human", false, "")
	unstarted := flags.Bool("unstarted", false, "")
	left := flags.Int("left", 0, "")
	var paths []string
	flags.Func("send", "", func(path string) error { paths = append(paths, path); return nil })
	holder := holderFlags(flags)
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if (*progressFile != "") == *unstarted {
		return usageError("needs either --progress, a file with a JSON object or - for stdin, or --unstarted")
	}
	if given["left"] && (*unstarted || *left < 1 || *left > request.MaxMinutes) {
		return usageError("--left is the estimate of what remains after the progress, from 1 to %d minutes", request.MaxMinutes)
	}
	if *unstarted && len(paths) > 0 {
		return usageError("--send is for the files of a block that ran, not with --unstarted")
	}
	var progress json.RawMessage
	if !*unstarted {
		if progress, err = e.readObject("progress", *progressFile); err != nil {
			return err
		}
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	sending, undo, err := o.keepResults(id, holder, paths, string(progress))
	if err != nil {
		return refusedResult(id, err, paths, progress)
	}
	var state request.State
	err = o.change(fmt.Sprintf("Pause request %d", id), func(q *queue) error {
		r, err := q.held(id, holder)
		if err != nil {
			return err
		}
		if r.Mixed != nil {
			if _, err := q.mixedResult(r, request.Paused, nil); err != nil {
				return err
			}
			if *unstarted && r.Mixed.Started {
				return errors.New("provide progress after starting a mixed session")
			}
		}
		mates, err := q.unstartedMates(r)
		if err != nil {
			return err
		}
		if err := stopBackfillSession(r); err != nil {
			return err
		}
		if !*unstarted {
			if _, off := q.ownersDevice(r); r.Unbroken && !off && !*human {
				return fmt.Errorf("request %d asked for an unbroken run and cannot be paused: finish it, or return it with the reason", id)
			}
			minutes := *left
			if minutes == 0 {
				minutes = max(1, r.Remaining()-int(q.now.Sub(r.Run.StartedAt)/time.Minute))
			}
			var waitingSince time.Time
			if r.SecondDevice != "" {
				inv, err := preflight.Load()
				if err != nil {
					return err
				}
				if inv.Enabled {
					waitingSince = q.now
				}
			}
			r.Pause(progress, minutes, waitingSince)
			r.ResultFiles = append(r.ResultFiles, sending...)
		} else {
			mates = append(mates, r)
		}
		order.PutBack(q.Requests, mates)
		state = r.State
		return nil
	})
	if err != nil {
		return refusedResult(id, undo(err), paths, progress)
	}
	for i, f := range sending {
		fmt.Fprintf(e.stderr, "%s is %s\n", f.Name, paths[i])
	}
	_, err = fmt.Fprintf(e.stdout, "Request %d is %s.\n", id, state)
	return err
}

// The keeper names the current request. A stale ID must never put back
// another request whose keeper has already reported work in this block.
func (q *queue) unstartedMates(r *request.Request) ([]*request.Request, error) {
	mates := slices.DeleteFunc(order.Mates(q.Requests, r), func(m *request.Request) bool { return m == r })
	for _, m := range mates {
		last := q.latest(m)
		if !last.At.Before(m.Run.StartedAt) && last.Stage != "claim" {
			return nil, fmt.Errorf("request %d is in %s: finish or pause it first", m.ID, last.Stage)
		}
	}
	return mates, nil
}

// renew says that the keeper is alive. The lease covers the retained batch.
func renew(e env, args []string) error {
	flags := newFlags()
	minutes := flags.Int("minutes", 15, "")
	holder := holderFlags(flags)
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	if *minutes < 1 || *minutes > request.MaxMinutes {
		return usageError("--minutes must be from 1 to %d", request.MaxMinutes)
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	var current block
	var stopped error
	var renewed *request.Request
	var unknown error // why this machine does not know which devices are away
	err = o.change(fmt.Sprintf("Renew the lease of request %d", id), func(q *queue) error {
		stopped = nil
		r, err := q.held(id, holder)
		if err != nil {
			return err
		}
		if q.backfillDue(r) {
			if err := stopBackfillSession(r); err != nil {
				return err
			}
			r.Pause(r.Progress, r.Remaining(), q.now)
			stopped = fmt.Errorf("backfill %d paused for pair %d after its deadline or a forecast change", id, r.Run.BackfillFor)
			return nil
		}
		// The lease counts more than when to pause.
		away, err := o.place(r.KeeperDevice())
		if unknown = err; errors.As(err, new(exitError)) {
			unknown = nil // a standby that no longer serves ends its run
		}
		current, renewed = q.blockOf(r, q.away(away)), r
		until := q.now.Add(time.Duration(*minutes) * time.Minute)
		mates, err := q.unstartedMates(r)
		if err != nil {
			return err
		}
		if current.releaseMates {
			for _, m := range mates {
				current.Released = append(current.Released, m.ID)
			}
			order.PutBack(q.Requests, mates)
			mates = nil
		}
		for _, m := range append(mates, r) {
			if m.Run.BackfillFor == 0 && m.Run.LeaseUntil.Before(until) {
				m.Run.LeaseUntil = until
			}
		}
		current.LeaseUntil = r.Run.LeaseUntil
		return nil
	})
	if err != nil {
		return err
	}
	if stopped != nil {
		return stopped
	}
	if unknown != nil {
		fmt.Fprintln(e.stderr, "warning: pause_at may be too early, because it is not known which devices are out of reach:", unknown)
	}
	extendSession(e, renewed)
	return e.printJSON(current)
}

// held returns a running request, or why the calling keeper does not hold it.
func (q *queue) held(id int, holder func(device string) (request.Holder, error)) (*request.Request, error) {
	r, err := q.Get(id)
	if err != nil {
		return nil, err
	}
	by, err := holder(r.KeeperDevice())
	if err != nil {
		return nil, err
	}
	return r, r.HeldBy(by)
}
