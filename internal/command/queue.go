package command

import (
	"flag"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/order"
	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

// opened is the store as one command uses it, at one time.
type opened struct {
	env
	store *store.Store
	now   time.Time
}

// queue is the queue's content, with the time of the command that reads it.
type queue struct {
	*store.Queue
	now time.Time
}

func openQueue(e env) (*opened, error) {
	now, err := clock.Now()
	if err != nil {
		return nil, err
	}
	s, err := store.Open()
	if err != nil {
		return nil, err
	}
	return &opened{e, s, now}, nil
}

// load reads the queue and warns about each request it cannot read.
func (o *opened) load() (*queue, error) {
	q, err := o.store.Load()
	if err != nil {
		return nil, err
	}
	for _, broken := range q.Broken() {
		fmt.Fprintln(o.stderr, "warning:", broken)
	}
	q.Expire(o.now)
	return &queue{q, o.now}, nil
}

func (o *opened) change(message string, change func(*queue) error) error {
	return o.store.Change(message, o.now, func(q *store.Queue) error {
		q.Expire(o.now)
		current := &queue{q, o.now}
		before := current.transitions()
		if err := change(current); err != nil {
			return err
		}
		current.recordChanges(before)
		return nil
	})
}

func list(e env, args []string) error {
	flags := newFlags()
	name := flags.String("device", "", "")
	all := flags.Bool("all", false, "")
	asJSON := flags.Bool("json", false, "")
	if _, err := parse(flags, args); err != nil {
		return err
	}
	if *name != "" && (request.Spec{Device: *name}).Pool() == nil {
		if err := knownDevice(*name); err != nil {
			return err
		}
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	q, err := o.load()
	if err != nil {
		return err
	}
	incidents := map[string]store.Incident{}
	away := q.away(o.awayNow(incidents))
	holds := order.Holds(q.Requests, away, q.now)
	inv, err := preflight.Load()
	if err != nil {
		return err
	}
	shown := order.Forecast(q.Requests, away, q.now, inv.Enabled)
	if *all {
		for _, r := range q.Requests {
			if r.State.Closed() {
				shown = append(shown, order.Entry{Request: r})
			}
		}
	}
	shown = slices.DeleteFunc(shown, func(r order.Entry) bool {
		return *name != "" && r.Device != *name && r.PoolName != *name && !slices.Contains(r.Devices(), *name)
	})
	if *asJSON {
		rows := make([]described, len(shown))
		for i, r := range shown {
			rows[i] = described{r, q.describe(r, holds[r.ID], away, incidents)}
		}
		return e.printJSON(rows)
	}
	off := q.OffAt(q.now)
	for _, d := range slices.Sorted(maps.Keys(off)) {
		if *name == "" || *name == d {
			fmt.Fprintf(e.stderr, "%s is %s.\n", d, byHand(off[d]))
		}
	}
	if len(shown) == 0 {
		_, err := fmt.Fprintln(e.stdout, "The queue is empty.")
		return err
	}
	w := tabwriter.NewWriter(e.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tDEVICE\tSTATE\tPLACE\tURGENCY\tMINUTES\tWHY\tREQUESTER\tPURPOSE\tWAIT")
	for _, r := range shown {
		devices := r.Device
		if r.SecondDevice != "" {
			devices += "+" + r.SecondDevice
		}
		place := "-"
		if r.Place > 0 {
			place = strconv.Itoa(r.Place)
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n",
			r.ID, devices, r.State, place, r.Urgency, r.Remaining(), oneLine(r.Why), oneLine(r.Requester), oneLine(r.Purpose), q.describe(r, holds[r.ID], away, incidents).summary(r.Why))
	}
	return w.Flush()
}

func show(e env, args []string) error { return inspect(e, args, false) }

func inspect(e env, args []string, onlyWait bool) error {
	flags := newFlags()
	var raw bool
	if !onlyWait {
		flags.BoolVar(&raw, "raw", false, "")
	}
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	q, err := o.load()
	if err != nil {
		return err
	}
	r, err := q.Get(id)
	if err != nil {
		return err
	}
	if raw {
		return e.printJSON(r)
	}
	entry := order.Entry{Request: r}
	incidents := map[string]store.Incident{}
	var hold string
	var away map[string]string
	if !r.State.Closed() {
		away = q.away(o.awayNow(incidents))
		hold = order.Holds(q.Requests, away, q.now)[id]
		inv, err := preflight.Load()
		if err != nil {
			return err
		}
		for _, row := range order.Forecast(q.Requests, away, q.now, inv.Enabled) {
			if row.ID == id {
				entry = row
				break
			}
		}
	}
	x := q.describe(entry, hold, away, incidents)
	if onlyWait {
		return e.printJSON(x)
	}
	return e.printJSON(described{entry, x})
}

func cancel(e env, args []string) error {
	flags := newFlags()
	reason := flags.String("reason", "", "")
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	var r *request.Request
	err = o.change(fmt.Sprintf("Cancel request %d", id), func(q *queue) (err error) {
		if r, err = q.Get(id); err != nil {
			return err
		}
		return r.Cancel(*reason, q.now)
	})
	if err != nil {
		return err
	}
	o.cleanAfter(r)
	_, err = fmt.Fprintf(e.stdout, "Request %d is cancelled.\n", id)
	return err
}

// parseID reads a command line whose one positional argument is a request id.
func parseID(flags *flag.FlagSet, args []string) (int, error) {
	pos, err := parse(flags, args, "the id of the request")
	if err != nil {
		return 0, err
	}
	return toID(pos[0])
}

func toID(arg string) (int, error) {
	id, err := strconv.Atoi(arg)
	if err != nil || id < 1 {
		return 0, usageError("%q is not the id of a request", arg)
	}
	return id, nil
}

func knownDevice(name string) error {
	if _, ok := device.Find(name); !ok {
		return usageError("%q is not a kept device: use one of %s", name, strings.Join(device.Names(), ", "))
	}
	return nil
}

func (e env) printJSON(v any) error {
	data, err := request.Encode(v)
	if err != nil {
		return err
	}
	_, err = e.stdout.Write(data)
	return err
}

// oneLine keeps a caller's text from breaking the table or the terminal.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
}
