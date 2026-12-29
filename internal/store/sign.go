package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// signRefs holds one ref for each machine that watches the queue, outside the
// branches. It points to a single commit without a parent, which the next sign
// replaces, so signs leave no history.
const signRefs = "refs/devq/watch/"

const signFile = "sign.json"

// Sign is what a machine that watches the queue says about itself. That a new
// one arrives is its sign of life.
type Sign struct {
	HumanUntil map[string]time.Time `json:"human_until,omitempty"`
	Recovery   map[string]Incident  `json:"recovery,omitempty"`
	Machine    string               `json:"machine"`
	At         time.Time            `json:"at"` // by the machine's own clock
	Standby    bool                 `json:"standby,omitempty"`
	Serves     bool                 `json:"serves"`          // it wakes its keepers
	Only       []string             `json:"only,omitempty"`  // those of these devices, on a standby whose primary lives
	Away       map[string]string    `json:"away,omitempty"`  // the devices it cannot reach, and why
	Stuck      []string             `json:"stuck,omitempty"` // the primary's devices whose keepers do not wake
	Mute       bool                 `json:"mute,omitempty"`  // it cannot tell the Owner anything either
}

// ServesDevice says whether the machine wakes the keeper of that device.
func (s *Sign) ServesDevice(name string) bool {
	return s.Serves && !slices.Contains(s.Stuck, name) && (len(s.Only) == 0 || slices.Contains(s.Only, name))
}

// Incident contains only fixed categories, an opaque ID and watcher times.
type Incident struct {
	Prolonged bool      `json:"prolonged,omitempty"`
	ID        string    `json:"incident,omitempty"`
	Failure   string    `json:"failure"`
	Checked   time.Time `json:"last_check,omitzero"`
	Retry     time.Time `json:"next_retry,omitzero"`
}

var refName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?$`)

// SignName is the machine's name in Signs.
func SignName(machine string) (string, error) {
	name := strings.ToLower(machine)
	if !refName.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".lock") {
		return "", fmt.Errorf("the machine name %q cannot name a sign of life: give another with devq install --machine", machine)
	}
	return name, nil
}

// Signs returns the commit of each machine's sign as the last call that read the
// queue saw it, by SignName.
func (s *Store) Signs() map[string]string { return s.signs }

// Sign returns what the machine's sign says, or nil when it gave none.
func (s *Store) Sign(name string) (*Sign, error) {
	commit := s.signs[name]
	if commit == "" {
		return nil, nil
	}
	read := func() ([]byte, error) { return s.git(nil, "cat-file", "blob", commit+":"+signFile) }
	data, err := read()
	if err != nil {
		if _, err := s.gitRemote("fetch", "--quiet", "--no-tags", "--no-write-fetch-head", s.remote, signRefs+name); err != nil {
			return nil, s.unreachable(err, false)
		}
		if data, err = read(); err != nil { // replaced in the meantime, or damaged
			return nil, fmt.Errorf("the sign of life of %s cannot be read: %w", name, err)
		}
	}
	sign := new(Sign)
	if err := json.Unmarshal(data, sign); err != nil {
		return nil, fmt.Errorf("the sign of life of %s: %w", name, err)
	}
	return sign, nil
}

// Say replaces the machine's sign.
func (s *Store) Say(sign Sign) error {
	name, err := SignName(sign.Machine)
	if err != nil {
		return err
	}
	data, err := json.Marshal(sign)
	if err != nil {
		return err
	}
	commit, err := s.commit("", "Sign of life", sign.At, Files{signFile: data})
	if err != nil {
		return err
	}
	if _, err := s.gitRemote("push", "--quiet", "--force", s.remote, commit+":"+signRefs+name); err != nil {
		return fmt.Errorf("the sign of life was not left: %w", s.unreachable(err, false))
	}
	return nil
}
