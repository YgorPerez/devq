package preflight

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/request"
)

type Lane struct {
	Facts
	Device    string `json:"device"`
	Available bool   `json:"available"`
}

type Offer struct {
	Reason      string `json:"reason"`
	Lane        string `json:"lane,omitempty"`
	Device      string `json:"device,omitempty"`
	Unavailable string `json:"unavailable,omitempty"`
}

func EmulationBlocked(r *request.Requirements) string {
	if r == nil || !r.AcceptEmulation || !r.HardwareIndependent {
		return "requires explicit emulation acceptance and hardware independence"
	}
	if r.Hardware == "physical" || r.HDMI || r.Sound || r.Performance {
		return "requires physical hardware"
	}
	return ""
}

func Suggest(s request.Spec, targets []string, now time.Time, reason string, reserved map[string]int) *Offer {
	o := &Offer{Reason: reason, Unavailable: EmulationBlocked(s.Requirements)}
	if o.Unavailable != "" {
		return o
	}
	inv, err := Load()
	if err != nil {
		o.Unavailable = err.Error()
		return o
	}
	if !inv.Enabled {
		o.Unavailable = "preflight is disabled"
		return o
	}
	var reasons []string
	for _, name := range slices.Sorted(maps.Keys(inv.Emulators)) {
		lane := inv.Emulators[name]
		if !slices.Contains(targets, lane.Device) {
			continue
		}
		if !laneName.MatchString(name) {
			reasons = append(reasons, "invalid lane name")
			continue
		}
		if id := reserved[name]; id != 0 {
			reasons = append(reasons, fmt.Sprintf("lane %s reserved by request %d", name, id))
			continue
		}
		if why := lane.unavailable(s, now); why != "" {
			reasons = append(reasons, name+": "+why)
			continue
		}
		o.Lane, o.Device = name, lane.Device
		return o
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "no emulator configured for "+strings.Join(targets, ", "))
	}
	o.Unavailable = strings.Join(reasons, "; ")
	return o
}

var laneName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$")

func (l Lane) unavailable(s request.Spec, now time.Time) string {
	switch {
	case l.At.IsZero() || l.At.After(now):
		return "availability unknown"
	case now.Sub(l.At) >= 5*time.Minute:
		return "stale availability"
	case !l.Available:
		return "unavailable"
	}
	// Apply the same app pins and peer checks as for a physical candidate.
	if s.Pool() != nil {
		s.Device = l.Device
	}
	inv := Inventory{Devices: map[string]Facts{l.Device: l.Facts}}
	candidate := inv.Evaluate(s, now)[l.Device]
	if err := (Plan{l.Device: candidate}).Require(false, true); err != nil {
		return err.Error()
	}
	return ""
}
