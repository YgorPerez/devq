// Package session gives a keeper its device for a while: locked on the device
// itself, reached through an adb server and an agent-device daemon of its own,
// and watched for interference.
//
// A hidden process holds the session from open to close. It is the parent of the
// adb server and of the lock's connection, so nothing of them outlives it. The
// commands talk to it over a local port, whose number and token are in the state
// file.
package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/guard"
	"github.com/YgorPerez/devq/internal/request"
)

// Plan is what a session is opened for.
type Plan struct {
	Mixed        *request.Mixed        `json:"mixed,omitempty"`
	BackfillFor  int                   `json:"backfill_for,omitempty"`
	Released     map[string]time.Time  `json:"released,omitempty"`
	Requirements *request.Requirements `json:"requirements,omitempty"`
	Build        request.Build         `json:"build,omitzero"`
	Devices      []string              `json:"devices"` // the keeper's own first
	Holder       string                `json:"holder"`
	Request      int                   `json:"request"`
	LeaseUntil   time.Time             `json:"lease_until"`
	Apps         []string              `json:"apps"` // the packages the tests open
}

// State is a session as its file on this machine keeps it.
type State struct {
	Persistent []Change `json:"persistent,omitempty"`
	Plan
	OpenedAt time.Time        `json:"opened_at"`
	PID      int              `json:"pid"` // of the process that holds it
	Control  string           `json:"control"`
	Token    string           `json:"token"`
	Reach    map[string]Reach `json:"reach"`
	Agent    []string         `json:"agent,omitempty"` // how to start agent-device
	Runs     []*Run           `json:"runs"`
	Changes  []Change         `json:"changes"`
	Leftover []string         `json:"leftover,omitempty"` // devices that this session found changed by the last one, and put back
	Report   *Report          `json:"report,omitempty"`   // once it ended
}

// Run is one test between begin and end.
type Run struct {
	Request int        `json:"request"`
	Quiet   bool       `json:"quiet,omitempty"`
	BeganAt time.Time  `json:"began_at"`
	EndedAt *time.Time `json:"ended_at,omitempty"`
	Spoiled bool       `json:"spoiled"`
	Saw     []Sighting `json:"saw,omitempty"`   // what spoiled it
	Notes   []string   `json:"notes,omitempty"` // what could not be watched
}

// Sighting is one interference.
type Sighting struct {
	At     time.Time `json:"at"`
	Device string    `json:"device"`
	What   string    `json:"what"`
	Detail string    `json:"detail"`
}

// Change is something a session changed on a device.
type Change struct {
	Device string `json:"device"`
	What   string `json:"what"`
	Undo   string `json:"undo,omitempty"` // a command for the device's shell
	Check  string `json:"check,omitempty"`
	Want   string `json:"want,omitempty"` // what Check prints once it is undone
}

// Loss is a change that could not be put back.
type Loss struct {
	Device string `json:"device"`
	What   string `json:"what"`
	Why    string `json:"why"`
}

// Report is how a session ended.
type Report struct {
	Mixed      *request.Mixed `json:"mixed,omitempty"`
	Persistent []Change       `json:"persistent,omitempty"`
	Devices    []string       `json:"devices"`
	OpenedAt   time.Time      `json:"opened_at"`
	ClosedAt   time.Time      `json:"closed_at"`
	EndedEarly string         `json:"ended_early,omitempty"` // why, when nobody closed it
	Runs       []*Run         `json:"runs"`
	PutBack    []string       `json:"put_back"`
	NotPutBack []Loss         `json:"not_put_back"`
	Left       []string       `json:"left_running"` // processes of ours that would not end
}

// Ended is a session that ended by itself.
type Ended struct{ Report *Report }

func (e *Ended) Error() string {
	return fmt.Sprintf("the session ended at %s: %s", e.Report.ClosedAt.Format(time.RFC3339), e.Report.EndedEarly)
}

// None says that this machine has no session of the device.
type None struct{ device string }

func (e *None) Error() string {
	return fmt.Sprintf("no session of %s is open on this machine: devq session open <request>", e.device)
}

func dirOf(device string) (string, error) {
	home, err := dirs.Settings()
	return filepath.Join(home, "session", device), err
}

// Find returns the last session of the device on this machine, open or ended.
func Find(device string) (*State, error) {
	dir, err := dirOf(device)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "state.json")
	data, err := guard.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &None{device}
	}
	if err != nil {
		return nil, err
	}
	s := new(State)
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("cannot tell whether a session of %s is open here; if no devq session process runs, delete %s: %w", device, path, err)
	}
	return s, nil
}

// Current returns the open session of the device on this machine, or nil. A
// state that cannot be read is an error, not no session.
func Current(device string) (*State, error) {
	s, err := Find(device)
	switch {
	case errors.As(err, new(*None)):
		return nil, nil
	case err != nil:
		return nil, err
	case !s.Live():
		return nil, nil
	}
	return s, nil
}

// save writes the state for each device of the session.
func (s *State) save() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	for _, name := range s.Devices {
		dir, err := dirOf(name)
		if err != nil {
			return err
		}
		if err := guard.WriteFile(filepath.Join(dir, "state.json"), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// forget removes the state of a session whose report was given.
func (s *State) forget() error {
	var errs []error
	for _, name := range s.Devices {
		dir, err := dirOf(name)
		if err == nil {
			err = os.Remove(filepath.Join(dir, "state.json"))
		}
		if !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// report starts the report of a session that ends now.
func (s *State) report(now time.Time, early string) *Report {
	r := &Report{Mixed: s.Mixed, Persistent: s.Persistent, Devices: s.Devices, OpenedAt: s.OpenedAt, ClosedAt: now, EndedEarly: early, Runs: s.Runs,
		PutBack: []string{}, NotPutBack: []Loss{}, Left: []string{}}
	if r.Runs == nil {
		r.Runs = []*Run{}
	}
	if run := s.current(); run != nil {
		if early == "" {
			early = "the session was closed before the run ended"
		}
		run.saw(Sighting{now, s.Devices[0], "the session ended", early})
		run.EndedAt = &now
	}
	return r
}

// lost says of every change that nobody confirmed it was put back.
func (r *Report) lost(changes []Change, device string) {
	for _, c := range slices.Backward(changes) {
		if c.Device != device {
			continue
		}
		why := "there is no way back"
		if c.Undo != "" {
			why = "not confirmed: the device was told to put it back by itself"
		}
		r.NotPutBack = append(r.NotPutBack, Loss{c.Device, c.What, why})
	}
}

// current is the run that has not ended.
func (s *State) current() *Run {
	if n := len(s.Runs); n > 0 && s.Runs[n-1].EndedAt == nil {
		return s.Runs[n-1]
	}
	return nil
}

// saw adds a sighting, once.
func (r *Run) saw(s Sighting) {
	r.Spoiled = true
	if !slices.ContainsFunc(r.Saw, func(o Sighting) bool { return o.Device == s.Device && o.What == s.What && o.Detail == s.Detail }) {
		r.Saw = append(r.Saw, s)
	}
}
