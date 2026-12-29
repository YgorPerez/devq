package command

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

type update struct {
	store.Event
	RequestID int    `json:"request_id"`
	Cursor    string `json:"cursor"`
}

func selected(q *store.Queue, ids []int) ([]*request.Request, error) {
	var results []*request.Request
	for _, id := range ids {
		r, err := q.Get(id)
		if err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, nil
}

// Equal timestamps are common. Count only identical records, so expiry of
// older events cannot change the cursor of a retained transition.
func updates(q *store.Queue, results []*request.Request, after string) ([]update, error) {
	wanted := map[string]int{}
	for _, r := range results {
		wanted[eventID(r)] = r.ID
	}
	occurrences := map[store.Event]int{}
	out := []update{}
	for _, ev := range q.Events {
		id, ok := wanted[ev.ID]
		if !ok {
			continue
		}
		occurrences[ev]++
		data, err := json.Marshal(ev)
		if err != nil {
			return nil, err
		}
		hash := sha256.Sum256(fmt.Appendf(data, "/%d", occurrences[ev]))
		cursor := fmt.Sprintf("%x", hash[:16])
		if after != "" {
			if cursor == after {
				after = ""
			}
			continue
		}
		out = append(out, update{ev, id, cursor})
	}
	if after != "" {
		return nil, fmt.Errorf("unknown or expired cursor for these requests; read history again")
	}
	return out, nil
}

func history(e env, args []string) error {
	flags := newFlags()
	after := flags.String("after", "", "")
	ids, err := requestIDs(flags, args)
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
	results, err := selected(q.Queue, ids)
	if err != nil {
		return err
	}
	rows, err := updates(q.Queue, results, *after)
	if err != nil {
		return err
	}
	return e.printJSON(rows)
}
