package command

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
	"github.com/YgorPerez/devq/internal/t3"
)

const settingsFile = "watch.json" // in dirs.Settings

// watchSettings are this machine's settings for the watcher. The threads are
// secrets.
type watchSettings struct {
	StandbyFor string            `json:"standby_for,omitempty"` // the machine whose silence it waits for; empty on the primary
	T3         string            `json:"t3"`                    // the full path of the t3 program
	T3Base     string            `json:"t3_base"`               // the data folder of its server
	Keepers    map[string]string `json:"keepers"`               // the thread of each device's keeper
	Owner      string            `json:"owner_thread"`
	Release    *releaseSettings  `json:"release,omitempty"` // only on the machine that releases
}

// readWatchSettings returns nil on a machine without them.
func readWatchSettings() (*watchSettings, error) {
	home, err := dirs.Settings()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, settingsFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s, err := decodeSettings(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func decodeSettings(data []byte) (*watchSettings, error) {
	s := new(watchSettings)
	return s, decodeStrictly(data, s)
}

// decodeStrictly reads JSON that a person may have written.
func decodeStrictly(data []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\ufeff"))))
	d.DisallowUnknownFields()
	return d.Decode(into)
}

// check says everything that keeps the watcher from working.
func (s *watchSettings) check() error {
	var problems []error
	if err := s.server().Check(); err != nil {
		problems = append(problems, err)
	}
	if len(s.Keepers) == 0 {
		problems = append(problems, errors.New("keepers is empty: name the T3 thread of each device's keeper"))
	}
	for _, name := range slices.Sorted(maps.Keys(s.Keepers)) {
		if err := knownDevice(name); err != nil {
			problems = append(problems, fmt.Errorf("keepers: %v", err))
		} else if err := t3.CheckThread(s.Keepers[name]); err != nil {
			problems = append(problems, fmt.Errorf("keepers: the thread of %s %w", name, err))
		}
	}
	if err := t3.CheckThread(s.Owner); err != nil {
		problems = append(problems, fmt.Errorf("owner_thread %w", err))
	}
	if s.StandbyFor != "" {
		if _, err := store.SignName(s.StandbyFor); err != nil {
			problems = append(problems, fmt.Errorf("standby_for: %w", err))
		}
	}
	if s.Release != nil {
		if err := s.Release.check(); err != nil {
			problems = append(problems, fmt.Errorf("release: %w", err))
		}
	}
	return errors.Join(problems...)
}

func (s *watchSettings) server() t3.Server { return t3.Server{Program: s.T3, Base: s.T3Base} }

// signFresh is how long a sign says something about now.
const signFresh = takeoverAfter

func (o *opened) fresh(sign *store.Sign) bool {
	return sign != nil && sign.Serves && o.now.Sub(sign.At).Abs() < signFresh
}

// place says which devices this machine cannot reach, as its watcher last saw
// it, and refuses on a standby that does not serve the keeper's device now. The
// queue must have been read.
func (o *opened) place(keeper string) (away map[string]string, err error) {
	settings, err := readWatchSettings()
	if err != nil {
		return nil, err
	}
	here, err := thisMachine()
	if err != nil {
		return nil, err
	}
	var sign *store.Sign
	if name, err := store.SignName(here); err == nil {
		if sign, err = o.store.Sign(name); err != nil {
			return nil, err
		}
	}
	standby := settings != nil && settings.StandbyFor != ""
	if o.fresh(sign) && (!standby || sign.ServesDevice(keeper)) {
		return sign.Away, nil
	}
	if standby {
		return nil, exitError{exitNothing, fmt.Sprintf("%s serves %s; the keeper on %s only works when %s has been silent for %d minutes or cannot wake its own",
			settings.StandbyFor, keeper, here, settings.StandbyFor, takeoverAfter/time.Minute)}
	}
	return nil, nil
}

const recentInput = "recent human input"

// away adds the devices that the Owner uses by hand to those out of reach, with
// the reason as order.Missing words it.
func (q *queue) away(outOfReach map[string]string) map[string]string {
	away := map[string]string{}
	for d, why := range outOfReach {
		if why == recentInput {
			away[d] = why
		} else {
			away[d] = "out of reach: " + why
		}
	}
	for d, off := range q.OffAt(q.now) {
		away[d] = byHand(off)
	}
	return away
}

const minuteStamp = "2006-01-02 15:04 MST"

func byHand(off store.Off) string {
	return fmt.Sprintf("used by the Owner by hand until %s, as devq guard off on %s says", off.Until.Format(minuteStamp), off.Machine)
}

// ownersDevice says which device of the request the Owner uses by hand, if any.
func (q *queue) ownersDevice(r *request.Request) (why string, is bool) {
	off := q.OffAt(q.now)
	for _, d := range r.Devices() {
		if o, is := off[d]; is {
			return d + " is " + byHand(o), true
		}
	}
	return "", false
}

// awayNow says which devices the machine that serves each of them cannot reach.
func (o *opened) awayNow(incidents map[string]store.Incident) map[string]string {
	var serving []*store.Sign // the primary first
	for _, name := range slices.Sorted(maps.Keys(o.store.Signs())) {
		sign, err := o.store.Sign(name)
		if err != nil {
			fmt.Fprintln(o.stderr, "warning:", err)
		} else if o.fresh(sign) && sign.Standby {
			serving = append(serving, sign)
		} else if o.fresh(sign) {
			serving = slices.Insert(serving, 0, sign)
		}
	}
	away := map[string]string{}
	for _, d := range device.Names() {
		if configured, _ := device.Find(d); configured.Address == "" {
			away[d] = "no configured address"
			continue
		}
		i := slices.IndexFunc(serving, func(s *store.Sign) bool { return s.ServesDevice(d) })
		if i < 0 {
			continue
		}
		if until := serving[i].HumanUntil[d]; !o.now.Before(serving[i].At) && o.now.Before(until) {
			away[d] = recentInput
		}
		if why, is := serving[i].Away[d]; is {
			if incident, ok := serving[i].Recovery[d]; ok {
				incidents[d] = incident
			}
			away[d] = fmt.Sprintf("%s says: %s", serving[i].Machine, strings.Join(strings.Fields(why), " "))
		}
	}
	return away
}
