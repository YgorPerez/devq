// Package taildrop moves files between the owner's machines with Tailscale's
// Taildrop. It works towards a machine that refuses incoming connections.
//
// A machine has one inbox for everything it receives, also the owner's own
// files. devq's files carry a name of their own there, and nothing else is
// touched.
package taildrop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/proc"
)

// Offline says that the other machine cannot be reached now.
type Offline struct{ reason string }

func (o Offline) Error() string { return o.reason }

const sendLimit = 2 * time.Hour // for one file, over a slow line

// Name is what a file is called while it travels. It tells nothing about it.
func Name(request int, sha256 string) string { return fmt.Sprintf("devq-%d-%s", request, sha256) }

// Machine is another machine of the owner.
type Machine struct {
	name    string
	address string
}

type node struct {
	HostName, DNSName string
	TailscaleIPs      []string
	UserID            int64
	Tags              []string
	Online            bool
}

// called says whether the other machines find this one under the name.
func (n node) called(name string) bool {
	return strings.EqualFold(n.HostName, name) || strings.EqualFold(n.first(), name)
}

func (n node) first() string {
	first, _, _ := strings.Cut(n.DNSName, ".")
	return first
}

type tailnet struct {
	BackendState string
	Self         node
	Peer         map[string]node
}

func status() (s tailnet, err error) {
	out, err := tailscale(30*time.Second, "status", "--json")
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(out, &s); err != nil {
		return s, fmt.Errorf("cannot read tailscale status: %w", err)
	}
	if s.BackendState != "Running" {
		return s, fmt.Errorf("Tailscale is not connected on this machine, its state is %q", s.BackendState)
	}
	return s, nil
}

// Self says whether the other machines find this one under the name, and which
// name they surely find it under.
func Self(name string) (found bool, sure string, err error) {
	s, err := status()
	if err != nil {
		return false, "", err
	}
	if sure = s.Self.first(); sure == "" {
		sure = s.Self.HostName
	}
	return s.Self.called(name), sure, nil
}

// Find returns the owner's machine with that name, if it is online.
func Find(name string) (Machine, error) {
	status, err := status()
	if err != nil {
		return Machine{}, err
	}
	known, missingAddress := false, false
	var online []node
	for _, n := range status.Peer {
		// Taildrop only works between the devices of one user. A name alone
		// proves nothing, as another user may choose the same.
		if n.UserID != status.Self.UserID || len(n.Tags) > 0 || !n.called(name) {
			continue
		}
		known = true
		if !n.Online {
			continue
		}
		if len(n.TailscaleIPs) == 0 {
			missingAddress = true
		} else {
			online = append(online, n)
		}
	}
	switch {
	case !known:
		return Machine{}, errors.New("no matching untagged machine of the owner on the tailnet")
	case len(online) == 0 && missingAddress:
		return Machine{}, Offline{"tailscale status reports no address for the online destination, check its Tailscale connection"}
	case len(online) == 0:
		return Machine{}, Offline{"tailscale status --json reports the destination offline (Online=false). A ping can still succeed. Check Tailscale on both machines and retry when Online=true"}
	case len(online) > 1:
		return Machine{}, fmt.Errorf("%d online machines match the destination on the tailnet", len(online))
	}
	address := online[0].TailscaleIPs[0]
	if strings.Contains(address, ":") {
		address = "[" + address + "]"
	}
	return Machine{name, address}, nil
}

// Send returns when the other machine has the whole file in its inbox.
func (m Machine) Send(path, name string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	_, err = tailscale(sendLimit, "file", "cp", "--name", name, path, m.address+":")
	return err
}

func tailscale(limit time.Duration, args ...string) ([]byte, error) {
	program, err := exec.LookPath("tailscale")
	if err != nil {
		usual := `C:\Program Files\Tailscale\tailscale.exe`
		if runtime.GOOS != "windows" {
			return nil, err
		}
		if program, err = exec.LookPath(usual); err != nil {
			return nil, fmt.Errorf("tailscale is not in PATH, and %w", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	proc.Hide(cmd)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("no answer after %v", limit)
		}
		if said := strings.TrimSpace(stderr.String()); said != "" {
			err = errors.Join(err, errors.New(said))
		}
		return nil, fmt.Errorf("tailscale %s: %w", strings.Join(args[:min(2, len(args))], " "), err)
	}
	return stdout.Bytes(), nil
}
