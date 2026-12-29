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
	LeaseUntil time.Time          `json:"lease_until"`
	PauseAt    *time.Time         `json:"pause_at,omitempty"` // set while others wait, or the Owner uses a device
	PauseWhy   string             `json:"pause_why,omitempty"`
	Requests   []*request.Request `json:"requests,omitempty"` // in the order to run them
}

// blockOf describes the block of a running request.
func (q *queue) blockOf(r *request.Request, away map[string]string) block {
	b := block{LeaseUntil: r.Run.LeaseUntil}
	if why, is := q.ownersDevice(r); is {
		b.PauseAt, b.PauseWhy = &q.now, why
	} else if at, limited := order.PauseAt(order.Within(q.Requests, away), r); limited {
		b.PauseAt, b.PauseWhy = &at, "others wait"
	}
	return b
}

func next(e env, args []string) error {
	flags := newFlags()
	name := flags.String("device", "", "")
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
	err = o.change("Claim a request for "+*name, func(q *queue) error {
		away, err := o.place(*name)
		if err != nil {
			return err
		}
		away = q.away(away)
		batch, err := order.Next(q.Requests, *name, away)
		if err != nil {
			for _, r := range q.Requests {
				if why := order.Missing(r, away); why != "" && r.Open() && slices.Contains(r.Devices(), *name) {
					err = fmt.Errorf("%w; request %d %s", err, r.ID, why)
				}
			}
			return exitError{exitNothing, err.Error()}
		}
		if err := batch.Claim(by, q.now); err != nil {
			return err
		}
		claimed = q.blockOf(batch.Requests[0], away)
		claimed.Requests = batch.Requests
		return nil
	})
	if err != nil {
		return err
	}
	return e.printJSON(claimed)
}

func finish(e env, args []string) error {
	flags := newFlags()
	reason := flags.String("reason", "", "")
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
		if err := r.Finish(by, outcome, *reason, result, q.now); err != nil {
			return err
		}
		if *release {
			if err := r.AskRelease(q.now); err != nil {
				return err
			}
		}
		r.ResultFiles = append(r.ResultFiles, sending...)
		r.Deliver(q.now)
		return nil
	})
	if err != nil {
		return refusedResult(id, undo(err), paths, result)
	}
	if _, err := fmt.Fprintf(e.stdout, "Request %d is %s.\n", id, outcome); err != nil {
		return err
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
