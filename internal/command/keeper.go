package command

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

// holderFlags adds the flags that say which keeper calls, and returns how to
// read them. A keeper that names itself nothing is the device's usual one.
func holderFlags(flags *flag.FlagSet) func(device string) (request.Holder, error) {
	keeper := flags.String("keeper", "", "")
	machine := flags.String("machine", "", "")
	return func(device string) (request.Holder, error) {
		h := request.Holder{Machine: *machine, Keeper: *keeper}
		if strings.Contains(h.Keeper, " / mixed ") {
			return h, errors.New("reserved mixed keeper suffix")
		}
		if h.Keeper == "" {
			h.Keeper = device + " keeper"
		}
		if h.Machine == "" {
			name, err := thisMachine()
			if err != nil {
				return h, err
			}
			h.Machine = name
		}
		return h, nil
	}
}

// block is what a keeper has to know about the batch it runs.
type block struct {
	Mixed        *request.Mixed `json:"mixed,omitempty"`
	releaseMates bool
	LeaseUntil   time.Time          `json:"lease_until"`
	PauseAt      *time.Time         `json:"pause_at,omitempty"` // set while others wait, or the Owner uses a device
	PauseWhy     string             `json:"pause_why,omitempty"`
	PauseDue     bool               `json:"pause_due,omitempty"`
	Released     []int              `json:"released,omitempty"`
	Requests     []*request.Request `json:"requests,omitempty"` // in the order to run them
}

// blockOf describes the block of a running request.
func (q *queue) blockOf(r *request.Request, away map[string]string) block {
	b := block{Mixed: r.Mixed, LeaseUntil: r.Run.LeaseUntil}
	if why, is := q.ownersDevice(r); is {
		b.PauseAt, b.PauseWhy = &q.now, why
		b.releaseMates = true
	} else if r.Run.BackfillFor != 0 {
		b.PauseAt, b.PauseWhy = &r.Run.LeaseUntil, fmt.Sprintf("backfill for pair %d", r.Run.BackfillFor)
	} else if at, limited := order.ReassessAt(order.Within(q.Requests, away), r); limited {
		b.releaseMates = !q.now.Before(at)
		if !r.Unbroken {
			b.PauseAt, b.PauseWhy = &at, "others wait"
		}
	}
	b.PauseDue = b.PauseAt != nil && !q.now.Before(*b.PauseAt)
	return b
}

func next(e env, args []string) error {
	flags := newFlags()
	name := flags.String("device", "", "")
	mixed := flags.String("mixed", "", "")
	var checkpoint string
	flags.Func("retry", "", func(value string) error {
		if value == "" {
			return errors.New("missing checkpoint cursor")
		}
		checkpoint = value
		return nil
	})
	holder := holderFlags(flags)
	if _, err := parse(flags, args); err != nil {
		return err
	}
	if *name == "" {
		return usageError("missing --device")
	}
	if err := knownDevice(*name); err != nil {
		return err
	}
	by, err := holder(*name)
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	var claimed block
	var idle error
	err = o.change("Claim a request for "+*name, func(q *queue) error {
		idle = nil
		stopped, err := q.stopBackfills()
		if err != nil {
			return err
		}
		away, err := o.place(*name)
		if err != nil {
			return err
		}
		away = q.away(away)
		var reservation *request.Mixed
		if *mixed != "" {
			here, err := thisMachine()
			if err != nil {
				return err
			}
			if by.Machine != here {
				return errors.New("mixed claims must run on the local keeper machine")
			}
			id, err := toID(*mixed)
			if err != nil {
				return err
			}
			for device, why := range q.away(o.awayNow(make(map[string]store.Incident))) {
				away[device] = why
			}
			reservation, err = q.reserveMixed(id, *name, away)
			if err != nil {
				return err
			}
		}
		inv, err := preflight.Load()
		if err != nil {
			return err
		}
		batch, blocked, err := nextBatch(inv, q.Requests, *name, away, q.now)
		if err != nil {
			for _, r := range q.Requests {
				if why := order.Missing(r, away); why != "" && r.Open() && slices.Contains(r.Devices(), *name) {
					err = fmt.Errorf("%w; request %d %s", err, r.ID, why)
				}
			}
			idle = exitError{exitNothing, errors.Join(append(blocked, err)...).Error()}
			if stopped {
				return nil
			} // Commit the pause even when the pair still waits.
			return idle
		}
		keeper := by
		if reservation != nil {
			if batch.Requests[0].Mixed != reservation {
				return fmt.Errorf("request %d goes first", batch.Requests[0].ID)
			}
			keeper.Keeper += " / mixed " + reservation.Attempt
		}
		if checkpoint != "" {
			if err := q.checkRetry(batch.Requests[0], checkpoint); err != nil {
				return err
			}
		}
		if err := batch.Claim(keeper, q.now); err != nil {
			return err
		}
		claimed = q.blockOf(batch.Requests[0], away)
		claimed.Requests = batch.Requests
		return nil
	})
	if err != nil {
		return err
	}
	if idle != nil {
		return idle
	}
	return e.printJSON(claimed)
}

// Check inside the claim transaction so a competing claim invalidates the cursor.
func (q *queue) checkRetry(r *request.Request, cursor string) error {
	rows, err := updates(q.Queue, []*request.Request{r}, "")
	if err != nil {
		return err
	}
	if r.State != request.Paused || r.Interrupted || r.Run == nil || len(rows) == 0 ||
		rows[len(rows)-1].Stage != "pause" || rows[len(rows)-1].Cursor != cursor {
		return fmt.Errorf("request %d has no matching safe pause checkpoint", r.ID)
	}
	var progress struct {
		Next      string   `json:"next"`
		Completed []string `json:"completed"`
	}
	if err := json.Unmarshal(r.Progress, &progress); err != nil || strings.TrimSpace(progress.Next) == "" || progress.Completed == nil {
		return fmt.Errorf("checkpoint for request %d must identify completed steps and the next safe step", r.ID)
	}
	for _, step := range progress.Completed {
		if strings.EqualFold(strings.TrimSpace(step), strings.TrimSpace(progress.Next)) {
			return fmt.Errorf("request %d already completed its next step", r.ID)
		}
	}
	return nil
}

func finish(e env, args []string) error {
	flags := newFlags()
	reason := flags.String("reason", "", "")
	classification := flags.String("return-class", "", "")
	resultFile := flags.String("result", "", "")
	release := flags.Bool("release", false, "")
	var paths []string
	flags.Func("send", "", func(path string) error { paths = append(paths, path); return nil })
	holder := holderFlags(flags)
	pos, err := parse(flags, args, "the id of the request", "the outcome: done, failed or returned")
	if err != nil {
		return err
	}
	id, err := toID(pos[0])
	if err != nil {
		return err
	}
	outcome := request.State(pos[1])
	if *classification != "" && (outcome != request.Returned || (*classification != "avoidable" && *classification != "unavoidable")) {
		return usageError("--return-class needs returned and avoidable or unavoidable")
	}
	switch outcome {
	case request.Done:
		if *resultFile == "" {
			return usageError("done needs --result, a file with a JSON object or - for stdin")
		}
	case request.Failed, request.Returned:
		if strings.TrimSpace(*reason) == "" {
			return usageError("%s needs --reason", outcome)
		}
	default:
		return usageError("%q is not an outcome: use one of done, failed, returned", pos[1])
	}
	if *release && outcome != request.Done {
		return usageError("--release says that every device test passed, so it goes with done, not with %s", outcome)
	}
	var result json.RawMessage
	if *resultFile != "" {
		if result, err = e.readObject("result", *resultFile); err != nil {
			return err
		}
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	sending, undo, err := o.keepResults(id, holder, paths, string(result), *reason)
	if err != nil {
		return refusedResult(id, err, paths, result)
	}
	var r *request.Request
	var released []int
	err = o.change("Finish request "+strconv.Itoa(id), func(q *queue) (err error) {
		if r, err = q.Get(id); err != nil {
			return err
		}
		by, err := holder(r.KeeperDevice())
		if err != nil {
			return err
		}
		if outcome == request.Done && r.ReleaseCommit != "" && !*release {
			return fmt.Errorf("request %d asks for a release: finish it with done --release if every device test in it passed, otherwise with failed", id)
		}
		if err := r.HeldBy(by); err != nil {
			return err
		}
		if err := stopBackfillSession(r); err != nil {
			return err
		}
		evidence := result
		mixed := r.Mixed != nil
		if mixed {
			evidence, err = q.mixedResult(r, outcome, result)
			if err != nil {
				return err
			}
		}
		if err := r.Finish(by, outcome, *reason, evidence, q.now); err != nil {
			return err
		}
		if *classification != "" {
			q.record(r, "return", *classification, "keeper", "")
		}
		if *release {
			if err := r.AskRelease(q.now); err != nil {
				return err
			}
		}
		r.ResultFiles = append(r.ResultFiles, sending...)
		r.Deliver(q.now)
		released = nil
		if mixed {
			return nil
		} // checked requests always run alone
		mates, err := q.unstartedMates(r)
		if err != nil {
			return err
		}
		if len(mates) > 0 && q.blockOf(r, q.away(o.awayNow(make(map[string]store.Incident)))).releaseMates {
			for _, mate := range mates {
				released = append(released, mate.ID)
			}
			order.PutBack(q.Requests, mates)
		}
		return nil
	})
	if err != nil {
		return refusedResult(id, undo(err), paths, result)
	}
	if _, err := fmt.Fprintf(e.stdout, "Request %d is %s.\n", id, outcome); err != nil {
		return err
	}
	if len(released) > 0 {
		fmt.Fprintf(e.stdout, "Batch ended. Released unstarted requests %v.\n", released)
	}
	if r.Releasing != nil {
		fmt.Fprintln(e.stdout, "Its release follows on the machine that makes them, and the Owner hears of it.")
	}
	o.cleanAfter(r)
	if len(r.ResultFiles) == 0 {
		return nil
	}
	for i, f := range sending {
		fmt.Fprintf(e.stderr, "%s is %s\n", f.Name, paths[i])
	}
	// The request is finished whatever happens to its files.
	if err := o.sendResult(r); err != nil {
		fmt.Fprintf(e.stderr, "warning: %v\n", err)
	}
	return nil
}

// keepResults keeps the files of a block of a request that this keeper holds,
// and describes them for the queue. undo takes back what it kept when the queue
// did not take the change, and returns why.
func (o *opened) keepResults(id int, holder func(string) (request.Holder, error), paths []string, texts ...string) (list []request.File, undo func(error) error, err error) {
	if len(paths) == 0 {
		return nil, func(why error) error { return why }, nil
	}
	// What a file is called depends on the blocks before, and only this keeper
	// can add one now.
	q, err := o.load()
	if err != nil {
		return nil, nil, err
	}
	r, err := q.held(id, holder)
	if err != nil {
		return nil, nil, err
	}
	here, err := thisMachine() // --machine may name another
	if err != nil {
		return nil, nil, err
	}
	if list, err = describeResults(r.ResultFiles, here, paths, texts...); err != nil {
		return nil, nil, err
	}
	remove, err := keep(id, paths, list)
	if err != nil {
		return nil, nil, err
	}
	return list, func(why error) error {
		var unreachable *store.Unreachable
		if errors.As(why, &unreachable) && unreachable.Pushed {
			return why // it may have arrived, so the files must stay
		}
		return errors.Join(why, remove())
	}, nil
}

// readObject reads a JSON object a keeper hands in, from a file or stdin.
func (e env) readObject(what, name string) (json.RawMessage, error) {
	data, err := e.input(name)
	if err != nil {
		return nil, err
	}
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, usageError("the %s is not a JSON object: %v", what, err)
	}
	if object == nil {
		return nil, usageError("the %s is not a JSON object but null", what)
	}
	return data, nil
}

// nextBatch uses the same snapshot policy for a wake and for each atomic
// claim attempt. A pool is evaluated on this keeper's physical target.
func nextBatch(inv preflight.Inventory, requests []*request.Request, name string, away map[string]string, now time.Time) (*order.Batch, []error, error) {
	eligible := make([]*request.Request, 0, len(requests))
	var blocked []error
	for _, r := range requests {
		if r.Mixed == nil && r.Open() && r.Requirements != nil && slices.Contains(r.Devices(), name) {
			spec := r.Spec
			if spec.Pool() != nil {
				spec.Device = name
			}
			if !inv.Enabled || inv.Probe == "" {
				blocked = append(blocked, fmt.Errorf("request %d needs an enabled keeper probe", r.ID))
				continue
			}
			if err := inv.Evaluate(spec, now).Require(false, true); err != nil {
				blocked = append(blocked, fmt.Errorf("request %d: %w", r.ID, err))
				continue
			}
		}
		eligible = append(eligible, r)
	}

	batch, err := order.Next(eligible, name, away, now, inv.Enabled)
	return batch, blocked, err
}
