package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"time"
)

const offFile = "off.json"

// Off is a device that the Owner uses by hand. No keeper uses it before Until.
type Off struct {
	Until   time.Time `json:"until"`
	Machine string    `json:"machine"` // where devq guard off was called
}

func parseOff(files Files) (map[string]Off, error) {
	off := map[string]Off{}
	data, is := files[offFile]
	if !is {
		return off, nil
	}
	if err := json.Unmarshal(data, &off); err != nil {
		return nil, fmt.Errorf("the queue's %s, which says what the Owner uses by hand, cannot be read: %w", offFile, err)
	}
	return off, nil
}

// OffAt returns the devices that the Owner uses by hand at that time.
func (q *Queue) OffAt(now time.Time) map[string]Off {
	off := maps.Clone(q.off)
	maps.DeleteFunc(off, func(_ string, o Off) bool { return !now.Before(o.Until) })
	return off
}

// TakeOff gives the device to the Owner. A longer time from another machine stays.
func (q *Queue) TakeOff(device string, off Off) {
	if was, is := q.off[device]; !is || was.Machine == off.Machine || was.Until.Before(off.Until) {
		q.off[device] = off
	}
}

// PutOn gives the device back to its keepers, and returns what kept them off.
func (q *Queue) PutOn(device string) (was Off, is bool) {
	was, is = q.off[device]
	delete(q.off, device)
	return was, is
}
