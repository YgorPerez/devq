package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/proc"
	"github.com/YgorPerez/devq/internal/request"
)

// All device locks are held. Use only the keeper's local read-only probe,
// never a program supplied by a request or a cached planning observation.
func (h *holder) recheck() error {
	r := h.state.Requirements
	if h.state.Mixed != nil {
		if why := preflight.EmulationBlocked(r); why != "" {
			return fmt.Errorf("mixed session: %s", why)
		}
	}
	if r == nil {
		return nil
	}
	inv, err := preflight.Load()
	if err != nil {
		return err
	}
	if !inv.Enabled {
		return fmt.Errorf("requirements need upgraded keepers")
	}
	if err := h.observe(&inv, r.Package, h.links...); err != nil {
		return err
	}
	s := request.Spec{Device: h.state.Devices[0], Requirements: r, Build: h.state.Build}
	if m := h.state.Mixed; m != nil {
		s.SecondDevice = m.Simulated
		plan := inv.Evaluate(s, h.now())
		delete(plan, m.Simulated)
		if err := plan.Require(false, true); err != nil {
			return err
		}
		if err := h.startLane(inv, s); err != nil {
			return err
		}
	}
	if len(h.state.Devices) > 1 {
		s.SecondDevice = h.state.Devices[1]
	}
	return inv.Evaluate(s, h.now()).Require(false, true)
}

// Local adapters receive the locked ADB target, never inherited queue
// controls or peer overrides. Only setup gets a second target on stdin.
func adapterEnv(x *hold) []string {
	return slices.DeleteFunc(x.environment(), func(entry string) bool {
		prefix, _, _ := strings.Cut(entry, "_")
		return strings.EqualFold(prefix, "DEVQ")
	})
}

func (h *holder) observe(inv *preflight.Inventory, pkg string, links ...*hold) error {
	lockedAt := h.now()
	inv.Devices = map[string]preflight.Facts{}
	for _, x := range links {
		name := x.device.Name
		if err := h.humanInput(); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), min(15*time.Second, h.state.LeaseUntil.Sub(h.now())))
		for _, held := range h.links {
			go func() {
				select {
				case <-ctx.Done():
				case <-held.lock.human:
					cancel()
				case <-held.lock.failed:
					cancel()
				}
			}()
		}
		cmd := exec.CommandContext(ctx, inv.Probe, name, pkg)
		cmd.Env = adapterEnv(x)
		cmd.WaitDelay = time.Second
		proc.Hide(cmd)
		data, err := cmd.Output()
		cancel()
		if input := h.humanInput(); input != nil {
			return input
		}
		if err != nil {
			return fmt.Errorf("%s: keeper prerequisite probe failed: %w", name, err)
		}
		var facts preflight.Facts
		if err := json.Unmarshal(data, &facts); err != nil {
			return fmt.Errorf("%s: keeper probe returned invalid facts", name)
		}
		if facts.At.IsZero() {
			facts.At = h.now()
		} else if facts.At.Before(lockedAt) {
			return fmt.Errorf("%s: probe evidence predates the session lock: collect a fresh observation", name)
		}
		inv.Devices[name] = facts
	}
	if !h.now().Before(h.state.LeaseUntil) {
		return fmt.Errorf("lease expired during prerequisite checks")
	}
	return h.humanInput()
}

// Pairing lives on the endpoints. Only fresh reciprocal observations can
// establish reuse, including after an interrupted setup or a keeper restart.
func (h *holder) pair(name, peer string) error {
	if h.state.current() != nil {
		return fmt.Errorf("end the active test before pairing")
	}
	a, err := h.on(name)
	if err != nil {
		return err
	}
	b, err := h.on(peer)
	if err != nil {
		return err
	}
	if a == b {
		return fmt.Errorf("pairing needs two different devices")
	}
	inv, err := preflight.Load()
	if err != nil {
		return err
	}
	if !inv.Enabled || inv.Probe == "" {
		return fmt.Errorf("enable a keeper probe before pairing")
	}
	if err := h.observe(&inv, "", a, b); err != nil {
		return err
	}
	spec := request.Spec{Device: name, SecondDevice: peer, Requirements: &request.Requirements{Pairing: true}}
	verify := func() error { return inv.Evaluate(spec, h.now()).Require(false, true) }
	if verify() == nil {
		return nil
	}
	if !filepath.IsAbs(inv.PairSetup) {
		return fmt.Errorf("only a keeper can authorize setup: configure an absolute pair_setup path")
	}
	for _, n := range []string{name, peer} {
		f := inv.Devices[n]
		if f.Pairing == nil || *f.Pairing || f.Peer != "" || f.Dedicated == nil || !*f.Dedicated || f.PreservesData == nil || !*f.PreservesData || !preflight.Fresh(f.At, h.now()) {
			return fmt.Errorf("%s: verify a free dedicated endpoint without logout, data loss or replacing an existing pair", n)
		}
	}
	ready := request.Spec{Device: name, SecondDevice: peer, Requirements: &request.Requirements{Profile: true, Credentials: true, Endpoint: true}}
	if err := inv.Evaluate(ready, h.now()).Require(false, true); err != nil {
		return err
	}
	if err := h.setupPair(inv.PairSetup, a, b); err != nil {
		return err
	}
	if err := h.observe(&inv, "", a, b); err != nil {
		return err
	}
	if err := verify(); err != nil {
		return fmt.Errorf("setup unverified: %w", err)
	}
	return h.keep(Change{Device: name, What: "dedicated pairing with " + peer})
}

func (h *holder) setupPair(path string, a, b *hold) error {
	limit := min(30*time.Second, h.state.LeaseUntil.Sub(h.now()))
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	go func() {
		select {
		case <-ctx.Done():
		case <-a.lock.failed:
			cancel()
		case <-b.lock.failed:
			cancel()
		case <-a.lock.human:
			cancel()
		case <-b.lock.human:
			cancel()
		}
	}()
	if err := h.humanInput(); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, a.device.Name, b.device.Name)
	cmd.Env = adapterEnv(a)
	peer, err := json.Marshal(map[string]any{"serial": b.Serial, "port": b.Port})
	if err != nil {
		return fmt.Errorf("encode peer connection: %w", err)
	}
	cmd.Stdin = bytes.NewReader(peer)
	proc.Hide(cmd)
	err = cmd.Run()
	if input := h.humanInput(); input != nil {
		return input
	}
	if err != nil {
		return fmt.Errorf("keeper pairing setup failed: %w; verify both endpoints before retry", err)
	}
	return nil
}

func (h *holder) checkCleanup(name, app string) error {
	inv, err := preflight.Load()
	if err != nil {
		return err
	}
	if !inv.Enabled && inv.PairSetup == "" && (h.state.Requirements == nil || !h.state.Requirements.Pairing) && len(h.links) == 1 {
		return nil
	}
	x, err := h.on(name)
	if err != nil {
		return err
	}
	if inv.Enabled && inv.Probe != "" {
		if err := h.observe(&inv, app, x); err != nil {
			return err
		}
		facts := inv.Devices[name]
		if preflight.Fresh(facts.At, h.now()) && facts.Apps[app].Disposable {
			return nil
		}
	}
	return fmt.Errorf("%s: preserve permanent sessions, downloads and pairing; ask the keeper to verify a disposable package", name)
}
