package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/filelock"
	"github.com/YgorPerez/devq/internal/proc"
)

// Order is what a command asks of the process that holds the session.
type Order struct {
	Token   string    `json:"token"`
	Do      string    `json:"do"`
	Device  string    `json:"device,omitempty"`
	Request int       `json:"request,omitempty"`
	Quiet   bool      `json:"quiet,omitempty"`
	Apps    []string  `json:"apps,omitempty"`
	Until   time.Time `json:"until,omitzero"`
	Args    []string  `json:"args,omitempty"`
}

// answer is what it says. Kind tells which error it is.
type answer struct {
	Kind    string   `json:"kind,omitempty"`
	Error   string   `json:"error,omitempty"`
	Verdict *Verdict `json:"verdict,omitempty"`
	State   *State   `json:"state,omitempty"`
	Run     *Run     `json:"run,omitempty"`
	Report  *Report  `json:"report,omitempty"`
}

// InUse says that a person uses the device.
type InUse struct{ Verdict Verdict }

func (e *InUse) Error() string {
	return fmt.Sprintf("%s is in use: %s", e.Verdict.Device, join(e.Verdict.Why))
}

func failure(err error) answer {
	a := answer{Error: err.Error()}
	var busy *Busy
	var offline *Offline
	var used *InUse
	var ended *Ended
	switch {
	case errors.As(err, &busy):
		a.Kind = "busy"
	case errors.As(err, &offline):
		a.Kind = "offline"
	case errors.As(err, &used):
		a.Kind, a.Verdict = "in use", &used.Verdict
	case errors.As(err, &ended):
		a.Kind, a.Report = "ended", ended.Report
	}
	return a
}

func (a answer) err() error {
	switch {
	case a.Error == "":
		return nil
	case a.Kind == "busy":
		return &Busy{a.Error}
	case a.Kind == "offline":
		return &Offline{msg: a.Error}
	case a.Kind == "in use":
		return &InUse{*a.Verdict}
	case a.Kind == "ended" && a.Report != nil:
		return &Ended{a.Report}
	}
	return errors.New(a.Error)
}

// Tell sends an order to the open session and returns what it did.
func (s *State) Tell(o Order) (*Run, *Report, error) {
	if s.Report != nil {
		return nil, nil, &Ended{s.Report}
	}
	c, err := net.DialTimeout("tcp", s.Control, 5*time.Second)
	if err != nil {
		if err := s.endedMeanwhile(); err != nil {
			return nil, nil, err
		}
		// Its end was not written down: it was killed, or the machine stopped.
		now, clockErr := clock.Now()
		if clockErr != nil {
			return nil, nil, clockErr
		}
		s.Report = s.report(now, "its process is gone")
		for _, name := range s.Devices {
			s.Report.lost(s.Changes, name)
		}
		return nil, nil, errors.Join(&Ended{s.Report}, s.save())
	}
	defer c.Close()
	o.Token = s.Token
	var a answer
	err = json.NewEncoder(c).Encode(o)
	if err == nil {
		err = json.NewDecoder(c).Decode(&a)
	}
	if err != nil {
		if err := s.endedMeanwhile(); err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("the session ended before it answered: %w", err)
	}
	err = a.err()
	if ended, ok := err.(*Ended); ok {
		s.Report = ended.Report
	}
	return a.Run, a.Report, err
}

// endedMeanwhile reads the state again and returns how the session ended since it
// was first read, or nothing. The session writes that before it stops answering.
func (s *State) endedMeanwhile() error {
	last, err := Find(s.Devices[0])
	if err != nil {
		return err // closed by another command, which has the report
	}
	if last.Token != s.Token || last.Report == nil {
		return nil
	}
	*s = *last
	return &Ended{s.Report}
}

// Live says that the session is open.
func (s *State) Live() bool {
	_, _, err := s.Tell(Order{Do: "status"})
	return err == nil
}

// Close ends the session and forgets it. A session that ended by itself gives
// the report it left.
func (s *State) Close() (*Report, error) {
	_, report, err := s.Tell(Order{Do: "close"})
	var ended *Ended
	if errors.As(err, &ended) {
		report, err = ended.Report, nil
	}
	if err != nil {
		return nil, err
	}
	if s.Mixed != nil {
		return report, nil
	} // finish checks this attempt's report
	return report, s.forget()
}

// Open starts the process that holds the session and waits until the devices are
// ready. The process is this program with the arguments in hold.
func Open(plan Plan, hold ...string) (*State, error) {
	for _, name := range plan.Devices {
		s, err := Current(name)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return nil, &Busy{fmt.Sprintf("a session of %s is already open on this machine, by %s", name, s.Holder)}
		}
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, err := dirOf(plan.Devices[0])
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	log, err := os.Create(filepath.Join(dir, "holder.log"))
	if err != nil {
		return nil, err
	}
	defer log.Close()
	data, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	in, giveIn, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	takeOut, out, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer takeOut.Close()
	_, err = proc.StartDetached(func() *exec.Cmd {
		cmd := exec.Command(self, hold...)
		cmd.Dir = dir // not a folder that somebody wants to delete
		cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, log
		return cmd
	})
	in.Close()
	out.Close()
	if err != nil {
		return nil, err
	}
	if _, err := giveIn.Write(data); err != nil {
		return nil, err
	}
	giveIn.Close()
	said, err := io.ReadAll(takeOut)
	if err != nil {
		return nil, err
	}
	var a answer
	if err := json.Unmarshal(said, &a); err != nil {
		text, _ := os.ReadFile(log.Name())
		return nil, fmt.Errorf("the session's process ended: %s", bytes.TrimSpace(text))
	}
	return a.State, a.err()
}

// Look says whether a person uses the device, while no session has it.
func Look(name string, released time.Time) (Verdict, error) {
	var v Verdict
	d, _ := device.Find(name)
	err := alone([]string{name}, func() error {
		l, err := connect(d, io.Discard)
		if err != nil {
			return err
		}
		defer l.stop()
		s, err := l.look()
		if err != nil {
			return err
		}
		now, err := clock.Now()
		if err != nil {
			return err
		}
		v = l.judge(s, nil, released, now)
		return nil
	})
	return v, err
}

// Verify checks a read-only diagnostic before the watcher wakes a keeper.
func (v Verdict) Verify() error {
	d, _ := device.Find(v.Device)
	return verify(d, v.Says)
}

// Held asks the device itself who has it: a session of any machine, or nobody,
// which is "". The question leaves nothing changed, and a run that a session
// watches at that moment is not spoiled by it.
func Held(name, asks string) (by string, err error) {
	d, _ := device.Find(name)
	err = alone([]string{name}, func() error {
		l, err := verifiedLink(d, io.Discard)
		if err != nil {
			return err
		}
		defer l.stop()
		if _, err := l.probeShell(visitScript); err != nil {
			return err
		}
		k, err := l.lock(asks)
		var busy *Busy
		if errors.As(err, &busy) {
			by = busy.msg
			return nil
		}
		if err != nil {
			return err
		}
		if err := k.drop(time.Time{}); err != nil {
			return err
		}
		return nil
	})
	return by, err
}

// alone runs f while no other devq on this machine uses the devices' ports. One
// that only looks is soon done.
func alone(devices []string, f func() error) error {
	if len(devices) == 0 {
		return f()
	}
	dir, err := dirOf(devices[0])
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		inside := false
		err := filelock.Try(filepath.Join(dir, "lock"), func() error {
			inside = true
			return alone(devices[1:], f)
		})
		if inside || err == nil {
			return err
		}
		if !errors.Is(err, filelock.ErrLocked) {
			return err
		}
		if time.Since(start) > 20*time.Second {
			return &Busy{"another devq on this machine uses " + devices[0]}
		}
	}
}
