package command

import (
	"errors"
	"fmt"

	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
	"github.com/YgorPerez/devq/internal/t3"
)

func subscription(r *request.Request) string { return "receipts/" + eventID(r) + "-subscription" }

func (o *opened) subscribe(results []*request.Request) error {
	paths := store.Files{}
	for _, r := range results {
		if r.ReleaseCommit != "" && !r.Settled() {
			paths[subscription(r)] = []byte("requester")
		}
	}
	if len(paths) == 0 {
		return nil
	}
	already := errors.New("already subscribed")
	err := o.store.Update("Route release updates to requester", o.now, func(files store.Files) (store.Files, error) {
		for path := range paths {
			if files[path] == nil {
				return paths, nil
			}
		}
		return nil, already
	})
	if errors.Is(err, already) {
		return nil
	}
	return err
}

func (o *opened) notify(s *watchSettings, thread string, row update, r *request.Request, latestRestoration string) error {
	action := ""
	escalate := false
	switch {
	case row.Reason == "renewed":
		return nil
	case row.Restoration == "unverified" && row.Cursor == latestRestoration:
		action = "Restoration is unverified. Check the device before further use."
		escalate = true
	case row.Stage == "release" && (row.Reason == "failed" || row.Reason == "published" || row.Reason == "refused"):
		action = "The release " + row.Reason + ". Check both channels before taking further action."
		escalate = row.Reason == "failed"
	case row.Stage == "closed" && r.Releasing != nil:
		return nil
	case row.Stage == "closed" && row.Reason == string(r.State):
		action = "Review the " + row.Reason + " result."
	case row.Stage == "pause" && r.State == request.Paused:
		action = "Check saved progress before resuming."
	case row.Stage == "recovery" && row.Reason == "interrupted" && r.Interrupted:
		action = "Verify the last checkpoint with the keeper."
	case row.Stage == "delivered":
		action = "Check the delivered files."
	default:
		return nil
	}
	text := fmt.Sprintf("Request %d. %s Run devq show %d.", row.RequestID, action, row.RequestID)
	if err := o.sendOnce(s.server(), thread, row.Cursor, "requester", text); err != nil {
		return err
	}
	if escalate {
		return o.sendOnce(s.server(), s.Owner, row.Cursor, "owner", text)
	}
	return nil
}

// T3 has no idempotency key. Reserve before sending, outside any retried
// callback. Only a definite refusal allows a second attempt.
func (o *opened) sendOnce(server t3.Server, thread, cursor, role, text string) error {
	path := "receipts/" + cursor + "-" + role
	delivered := errors.New("already delivered")
	write := func(state string) error {
		return o.store.Update("Record "+role+" notification "+state, o.now, func(files store.Files) (store.Files, error) {
			if state == "sending" {
				switch string(files[path]) {
				case "sent":
					return nil, delivered
				case "", "refused":
				default:
					return nil, fmt.Errorf("%s notification %s pending or uncertain; inspect T3 before proceeding", role, cursor)
				}
			}
			return store.Files{path: []byte(state)}, nil
		})
	}
	if err := write("sending"); err != nil {
		if errors.Is(err, delivered) {
			return nil
		}
		return err
	}
	if err := server.Send(thread, text); err != nil {
		if errors.As(err, new(t3.Unsure)) {
			return err
		}
		return errors.Join(err, write("refused"))
	}
	return write("sent")
}
