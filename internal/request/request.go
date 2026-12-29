package request

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// State is where a request is in its life.
type State string

const (
	Waiting   State = "waiting"
	Running   State = "running"
	Paused    State = "paused" // between two blocks
	Done      State = "done"
	Failed    State = "failed"
	Returned  State = "returned"
	Cancelled State = "cancelled"
)

// Closed says that nothing more happens to a request in this state.
func (s State) Closed() bool {
	return s == Done || s == Failed || s == Returned || s == Cancelled
}

// Mixed describes a single reservation in the shared lane ledger.
type Mixed struct {
	Started   bool   `json:"started,omitempty"`
	Physical  string `json:"physical"`
	Simulated string `json:"simulated"`
	Lane      string `json:"lane"`
	Attempt   string `json:"attempt"`
}

// Only the physical endpoint participates in device scheduling and locking.
func (r *Request) Devices() []string {
	if r.Mixed != nil {
		return []string{r.Mixed.Physical}
	}
	return r.Spec.Devices()
}

func (r *Request) KeeperDevice() string {
	if r.Mixed != nil {
		return r.Mixed.Physical
	}
	return r.Spec.KeeperDevice()
}

// Request is one request as the queue keeps it.
type Request struct {
	Mixed    *Mixed `json:"-"` // stored separately for strict legacy readers
	ID       int    `json:"id"`
	PoolName string `json:"pool,omitempty"`
	Spec
	State        State           `json:"state"`
	WaitingSince time.Time       `json:"waiting_since,omitzero"` // pair requeued after a block
	SubmittedAt  time.Time       `json:"submitted_at"`
	From         string          `json:"from,omitempty"`         // the machine it was submitted on
	Files        []File          `json:"files,omitempty"`        // what the keeper needs, kept on GitHub
	Run          *Run            `json:"run,omitempty"`          // the current or last run
	Passed       int             `json:"passed,omitempty"`       // blocks that went ahead of it since it last ran; see package order
	Interrupted  bool            `json:"interrupted,omitempty"`  // a keeper went silent in the middle, so it goes first
	LeftMinutes  int             `json:"left_minutes,omitempty"` // the estimate of what a pause left to do
	Progress     json.RawMessage `json:"progress,omitempty"`     // a JSON object with what the blocks so far found
	ClosedAt     *time.Time      `json:"closed_at,omitempty"`
	Reason       string          `json:"reason,omitempty"`       // why it closed as it did
	Result       json.RawMessage `json:"result,omitempty"`       // a JSON object from the keeper
	ResultFiles  []File          `json:"result_files,omitempty"` // recordings and logs, never on GitHub
	Delivery     *Delivery       `json:"delivery,omitempty"`     // of ResultFiles
	Releasing    *Release        `json:"release,omitempty"`      // once the tests passed, when it asks for one
}

// Run is who holds a request.
type Run struct {
	Holder
	BackfillFor int       `json:"backfill_for,omitempty"` // protected pair, lease cannot extend
	StartedAt   time.Time `json:"started_at"`
	LeaseUntil  time.Time `json:"lease_until"`       // when the keeper is late
	Resumes     bool      `json:"resumes,omitempty"` // an interrupted block goes on
}

// Holder is one keeper on one machine.
type Holder struct {
	Machine string `json:"machine"`
	Keeper  string `json:"keeper"`
}

func (h Holder) String() string { return h.Keeper + " on " + h.Machine }

// New is a request that starts to wait now. Requests get rising ids as they
// arrive, so the lower id came first.
func New(id int, spec Spec, now time.Time) *Request {
	return &Request{ID: id, Spec: spec, State: Waiting, SubmittedAt: now}
}

// Decode reads a request from the queue. It refuses a field it does not know,
// because writing the request back would lose it.
func Decode(data []byte) (*Request, error) {
	var version struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(data, &version); err != nil {
		return nil, err
	}
	if version.Format != Format {
		return nil, fmt.Errorf("format %d is not supported, this devq uses %d", version.Format, Format)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	r := new(Request)
	if err := d.Decode(r); err != nil {
		return nil, fmt.Errorf("%w (a newer devq may have written it)", err)
	}
	for _, files := range [][]File{r.Files, r.ResultFiles} {
		if err := CheckFiles(files); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Encode is the opposite of Decode, for people to read too.
func Encode(v any) ([]byte, error) {
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	err := e.Encode(v)
	return out.Bytes(), err
}

// Open says that the request waits for a keeper, before its first block or
// between two.
func (r *Request) Open() bool { return r.State == Waiting || r.State == Paused }

// Remaining is the estimate, in minutes, of what is still to do.
func (r *Request) Remaining() int {
	if r.LeftMinutes > 0 {
		return r.LeftMinutes
	}
	return r.Minutes
}

// Claim gives an open request to a keeper, with a lease until then.
func (r *Request) Claim(by Holder, now, until time.Time) error {
	if !r.Open() {
		return fmt.Errorf("request %d is %s, not waiting", r.ID, r.State)
	}
	r.Run = &Run{Holder: by, StartedAt: now, LeaseUntil: until, Resumes: r.Interrupted}
	r.State, r.Interrupted = Running, false
	return nil
}

// HeldBy says why that keeper does not hold the request, or nothing if it does.
func (r *Request) HeldBy(by Holder) error {
	if r.Mixed != nil {
		by.Keeper += " / mixed " + r.Mixed.Attempt
	}
	refuse := func(format string, args ...any) error {
		return NotHeld{fmt.Sprintf("request %d ", r.ID) + fmt.Sprintf(format, args...)}
	}
	switch {
	case r.State.Closed() && r.Run != nil && r.Run.Holder != by:
		return refuse("is already %s, with %s", r.State, r.Run)
	case r.State.Closed():
		return refuse("is already %s", r.State)
	case r.Interrupted:
		return refuse("is %s, not running: a keeper went silent in the middle of it, so it was put back and goes first", r.State)
	case r.State != Running:
		return refuse("is %s, not running", r.State)
	case r.Run.Holder != by:
		return refuse("is running with %s, which took it over; it is not with %s", r.Run, by)
	}
	return nil
}

// NotHeld says why a keeper does not hold a request.
type NotHeld struct{ msg string }

func (e NotHeld) Error() string { return e.msg }

// Pause ends a block of a running request, which continues later with this
// progress. Its passes count from zero again.
func (r *Request) Pause(progress json.RawMessage, left int, now time.Time) {
	r.Mixed = nil
	if r.SecondDevice != "" {
		r.WaitingSince = now
	}
	r.State, r.Progress, r.LeftMinutes, r.Passed, r.Interrupted = Paused, progress, left, 0, false
}

// PutBack puts back a claimed request that did not start. One that was
// interrupted before still goes first.
func (r *Request) PutBack() {
	r.Mixed = nil
	r.Interrupted = r.Run != nil && r.Run.Resumes
	r.State, r.Run = Waiting, nil
	if r.Progress != nil {
		r.State = Paused
	}
}

// Finish closes a request with the outcome of its run. Only the keeper that
// holds it may do so.
func (r *Request) Finish(by Holder, outcome State, reason string, result json.RawMessage, now time.Time) error {
	if err := r.HeldBy(by); err != nil {
		return err
	}
	r.close(outcome, reason, now)
	r.Result = result
	return nil
}

// Deliver asks for the files of a closed request to be sent to its requester.
func (r *Request) Deliver(now time.Time) {
	if len(r.ResultFiles) > 0 {
		r.Delivery = &Delivery{Machine: r.From, AskedAt: now}
	}
}

// Cancel closes a request that no keeper holds.
func (r *Request) Cancel(reason string, now time.Time) error {
	switch {
	case r.State == Running:
		return fmt.Errorf("request %d is running with %s and cannot be cancelled", r.ID, r.Run)
	case r.State.Closed():
		return fmt.Errorf("request %d is already %s", r.ID, r.State)
	}
	r.close(Cancelled, reason, now)
	r.Deliver(now) // of the blocks that ran
	return nil
}

func (r *Request) close(state State, reason string, now time.Time) {
	r.Mixed = nil
	r.State, r.Reason, r.ClosedAt = state, reason, &now
}
