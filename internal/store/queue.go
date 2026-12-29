package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/request"
)

const mixedFile = "mixed.json"

const requestDir = "requests/"

// Queue is every request at one moment.
type Queue struct {
	Subscribed map[string]bool // requester subscriptions by receipt path
	Sent       map[string]bool // acknowledged notice receipts by cursor and role
	Grants     map[string]Grant
	Events     []Event
	Requests   []*request.Request // by id, which is the order of arrival
	broken     map[int]error      // requests this devq cannot read
	off        map[string]Off     // by device; OffAt leaves out what is over
	last       int                // the highest id in use
}

// Load reads the queue.
func (s *Store) Load() (*Queue, error) {
	files, err := s.Read()
	if err != nil {
		return nil, err
	}
	return parse(files)
}

// Change changes the queue and writes back the requests that differ. Like
// Update, it may call change more than once and writes nothing when it fails.
func (s *Store) Change(message string, now time.Time, change func(*Queue) error) error {
	return s.Update(message, now, func(files Files) (Files, error) {
		q, err := parse(files)
		if err != nil {
			return nil, err
		}
		before := maps.Clone(q.off)
		grants := maps.Clone(q.Grants)
		if err := change(q); err != nil {
			return nil, err
		}
		changed := Files{}
		if !maps.Equal(grants, q.Grants) {
			if changed["grants.json"], err = request.Encode(q.Grants); err != nil {
				return nil, err
			}
		}
		q.Expire(now)
		if len(q.Events) > 0 || files[eventFile] != nil {
			data, err := json.Marshal(q.Events)
			if err != nil {
				return nil, err
			}
			if !bytes.Equal(data, files[eventFile]) {
				changed[eventFile] = data
			}
		}
		if off := q.OffAt(now); !maps.Equal(off, before) {
			if changed[offFile], err = request.Encode(off); err != nil {
				return nil, err
			}
		}
		active := map[int]*request.Mixed{}
		for _, r := range q.Requests {
			if r.State == request.Running && r.Mixed != nil {
				active[r.ID] = r.Mixed
			}
			data, err := request.Encode(r)
			if err != nil {
				return nil, err
			}
			if name := fileOf(r.ID); string(files[name]) != string(data) {
				changed[name] = data
			}
		}
		if len(active) > 0 || files[mixedFile] != nil {
			data, err := json.Marshal(active)
			if err != nil {
				return nil, err
			}
			if !bytes.Equal(data, files[mixedFile]) {
				changed[mixedFile] = data
			}
		}
		return changed, nil
	})
}

func fileOf(id int) string { return requestDir + strconv.Itoa(id) + ".json" }

func parse(files Files) (*Queue, error) {
	off, err := parseOff(files)
	if err != nil {
		return nil, err
	}
	q := &Queue{broken: map[int]error{}, off: off}
	q.Subscribed = map[string]bool{}
	q.Grants = map[string]Grant{}
	if data, ok := files["grants.json"]; ok {
		if err := json.Unmarshal(data, &q.Grants); err != nil {
			return nil, fmt.Errorf("grants.json: %w", err)
		}
		if q.Grants == nil {
			return nil, fmt.Errorf("grants.json must be an object")
		}
	}
	if data := files[eventFile]; data != nil {
		if err := json.Unmarshal(data, &q.Events); err != nil {
			return nil, fmt.Errorf("read %s: %w", eventFile, err)
		}
	}
	q.Sent = map[string]bool{}
	for name, data := range files {
		if cursor, ok := strings.CutPrefix(name, "receipts/"); ok {
			switch string(data) {
			case "sent":
				q.Sent[cursor] = true
			case "requester":
				q.Subscribed[name] = true
			}
		}
		if !strings.HasPrefix(name, requestDir) {
			continue
		}
		id, err := strconv.Atoi(strings.TrimSuffix(path.Base(name), ".json"))
		if err != nil || fileOf(id) != name {
			return nil, fmt.Errorf("the queue holds %s, which is not a request", name)
		}
		q.last = max(q.last, id)
		r, err := request.Decode(data)
		if err == nil && r.ID != id {
			err = fmt.Errorf("it says it is request %d", r.ID)
		}
		if err != nil {
			q.broken[id] = fmt.Errorf("cannot read %s: %w", name, err)
			continue
		}
		q.Requests = append(q.Requests, r)
	}
	// An older watcher may already have interrupted a lease. Never attach
	// its reservation to a subsequent claim, even at the same clock tick.
	var active map[int]request.Mixed
	if data := files[mixedFile]; data != nil {
		if err := json.Unmarshal(data, &active); err != nil {
			return nil, fmt.Errorf("read mixed reservations: %w", err)
		}
	}
	for _, r := range q.Requests {
		if r.State != request.Running {
			continue
		}
		if r.Run == nil {
			return nil, fmt.Errorf("running request %d has no lease", r.ID)
		}
		m, ok := active[r.ID]
		if ok && strings.HasSuffix(r.Run.Keeper, " / mixed "+m.Attempt) {
			if m.Attempt == "" || m.Lane == "" || m.Physical == m.Simulated || !slices.Contains(r.Spec.Devices(), m.Physical) || !slices.Contains(r.Spec.Devices(), m.Simulated) {
				return nil, fmt.Errorf("invalid mixed reservation for request %d", r.ID)
			}
			r.Mixed = &m
		} else if strings.Contains(r.Run.Keeper, " / mixed ") {
			return nil, fmt.Errorf("missing mixed reservation for request %d", r.ID)
		}
	}
	slices.SortFunc(q.Requests, func(a, b *request.Request) int { return a.ID - b.ID })
	return q, nil
}

// Broken returns why each unreadable request cannot be read, by id.
func (q *Queue) Broken() []error {
	var out []error
	for _, id := range slices.Sorted(maps.Keys(q.broken)) {
		out = append(out, q.broken[id])
	}
	return out
}

// Get returns the request with that id, or why there is none.
func (q *Queue) Get(id int) (*request.Request, error) {
	for _, r := range q.Requests {
		if r.ID == id {
			return r, nil
		}
	}
	if err := q.broken[id]; err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("there is no request %d", id)
}

// Add puts a new request at the end.
func (q *Queue) Add(spec request.Spec, now time.Time) *request.Request {
	q.last++
	r := request.New(q.last, spec, now)
	q.Requests = append(q.Requests, r)
	return r
}

// LegacyProblems checks a single snapshot, including closed requests.
func (s *Store) LegacyProblems() ([]error, error) {
	files, err := s.Read()
	if err != nil {
		return nil, err
	}
	q, err := parse(files)
	if err != nil {
		return nil, err
	}
	problems := q.Broken()
	for _, r := range q.Requests {
		var raw struct {
			Requirements json.RawMessage
			Waiting      json.RawMessage `json:"waiting_since"`
			Run          struct {
				Backfill json.RawMessage `json:"backfill_for"`
			}
		}
		if err := json.Unmarshal(files[fileOf(r.ID)], &raw); err != nil {
			return nil, fmt.Errorf("request %d: %w", r.ID, err)
		}
		for _, field := range []struct {
			name  string
			value json.RawMessage
		}{{"requirements", raw.Requirements}, {"waiting_since", raw.Waiting}, {"run.backfill_for", raw.Run.Backfill}} {
			if field.value != nil {
				problems = append(problems, fmt.Errorf("request %d (%s) contains %s", r.ID, r.State, field.name))
			}
		}
		if r.Mixed != nil {
			problems = append(problems, fmt.Errorf("request %d has an active mixed reservation", r.ID))
		}
	}
	return problems, nil
}
