package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/proc"
	"github.com/YgorPerez/devq/internal/request"
)

// The keeper adapter owns its emulator exclusively until stdin closes.
// EOF also covers a killed holder. Never accept a command from the queue.
type laneProcess struct {
	cmd   *exec.Cmd
	input io.WriteCloser
	done  chan struct{}
	err   error
}

func (h *holder) startLane(inv preflight.Inventory, s request.Spec) error {
	m := h.state.Mixed
	lane, ok := inv.Emulators[m.Lane]
	if !ok || lane.At.After(h.now()) || h.now().Sub(lane.At) >= 5*time.Minute || lane.Device != m.Simulated || !lane.Available || !filepath.IsAbs(inv.MixedRunner) {
		return errors.New("reserved emulator lane unavailable")
	}
	start := h.now()
	cmd := exec.Command(inv.MixedRunner, "lane", m.Lane, m.Simulated, m.Attempt, s.Requirements.Package)
	cmd.Env = adapterEnv(h.links[0])
	proc.Hide(cmd)
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start emulator lane: %w", err)
	}
	l := &laneProcess{cmd: cmd, input: input, done: make(chan struct{})}
	h.lane = l
	ready := make(chan preflight.Lane, 1)
	go func() {
		var fresh preflight.Lane
		if json.NewDecoder(io.LimitReader(out, 1<<20)).Decode(&fresh) == nil {
			ready <- fresh
		}
		l.err = cmd.Wait()
		close(l.done)
	}()
	select {
	case <-l.done:
		return errors.New("emulator lane disconnected during startup")
	case <-h.links[0].lock.human:
		return h.humanInput()
	case <-h.links[0].lock.ended:
		return errors.New("physical connection lost during emulator startup")
	case <-time.After(min(30*time.Second, h.state.LeaseUntil.Sub(start))):
		return errors.New("emulator startup timed out")
	case fresh := <-ready:
		if fresh.At.IsZero() {
			fresh.At = h.now()
		}
		if !fresh.Available || fresh.Device != m.Simulated || fresh.At.Before(start) || fresh.At.After(h.now()) || !h.now().Before(h.state.LeaseUntil) {
			return errors.New("emulator lane identity or readiness unverified")
		}
		inv.Devices[m.Simulated] = fresh.Facts
		return nil
	}
}

func (h *holder) stopLane() error {
	l := h.lane
	if l == nil {
		return nil
	}
	select {
	case <-l.done:
		return fmt.Errorf("lane %s disconnected before cleanup", h.state.Mixed.Lane)
	default:
	}
	err := l.input.Close()
	select {
	case <-l.done:
		if err != nil || l.err != nil {
			return fmt.Errorf("lane cleanup unverified: %w", errors.Join(err, l.err))
		}
		return nil
	case <-time.After(10 * time.Second):
		killErr := l.cmd.Process.Kill()
		return errors.Join(errors.New("lane cleanup timed out"), killErr)
	}
}
