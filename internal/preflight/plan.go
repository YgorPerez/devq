// Package preflight compares pinned requirements with keeper observations.
// Offline planning never opens the queue or contacts a device.
package preflight

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/request"
)

type App struct {
	Disposable bool   `json:"disposable,omitempty"`
	Installed  *bool  `json:"installed"`
	Version    int64  `json:"version_code,omitempty"`
	Signer     string `json:"signer_sha256,omitempty"`
}

type Facts struct {
	At            time.Time      `json:"at"`
	Apps          map[string]App `json:"apps,omitempty"`
	Profile       *bool          `json:"profile"`
	Credentials   *bool          `json:"credentials"`
	Pairing       *bool          `json:"pairing"`
	Peer          string         `json:"peer,omitempty"`
	Dedicated     *bool          `json:"dedicated,omitempty"`
	PreservesData *bool          `json:"preserves_data,omitempty"`
	Endpoint      *bool          `json:"endpoint"`
	Sound         *bool          `json:"sound"`
	Automation    *bool          `json:"automation"`
}

type Inventory struct {
	MixedRunner string           `json:"mixed_runner,omitempty"`
	PairSetup   string           `json:"pair_setup,omitempty"`
	Emulators   map[string]Lane  `json:"emulators,omitempty"`
	Probe       string           `json:"probe"`
	Enabled     bool             `json:"enabled"`
	Devices     map[string]Facts `json:"devices"`
}

func Load() (Inventory, error) {
	var inv Inventory
	dir, err := dirs.Settings()
	if err != nil {
		return inv, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "preflight.json"))
	if errors.Is(err, os.ErrNotExist) {
		return inv, nil
	}
	if err != nil {
		return inv, err
	}
	if err = json.Unmarshal(data, &inv); err != nil {
		return inv, fmt.Errorf("preflight.json: %w", err)
	}
	if inv.Probe != "" && !filepath.IsAbs(inv.Probe) {
		return inv, fmt.Errorf("preflight.json: probe needs an absolute path")
	}
	return inv, nil
}

type Result struct {
	Hardware []string          `json:"hardware"`
	Status   string            `json:"status"`
	Checks   map[string]string `json:"checks"`
}

type Plan map[string]Result

func hardware(name string) []string {
	if name == "redmi" {
		return []string{"physical", "phone"}
	}
	if name == "tcl" {
		return []string{"physical", "tv"}
	}
	return []string{"physical", "tv", "firetv"}
}

func (inv Inventory) Evaluate(s request.Spec, now time.Time) Plan {
	names := s.Devices()
	if s.Device == "" {
		names = device.Names()
	}
	plan := Plan{}
	for _, name := range names {
		r := request.Requirements{}
		if s.Requirements != nil {
			r = *s.Requirements
		}
		if s.Device == "" {
			r = request.Requirements{Profile: true, Credentials: true, Pairing: true, Endpoint: true, Sound: true, Automation: true}
		}
		f := inv.Devices[name]
		result := Result{hardware(name), "compatible", map[string]string{}}
		if r.Hardware != "" && !slices.Contains(result.Hardware, r.Hardware) {
			result.Checks["hardware"] = "incompatible"
		}
		check := func(field string, needed bool, value *bool) {
			if !needed {
				return
			}
			state := "compatible"
			switch {
			case f.At.IsZero() || f.At.After(now) || value == nil:
				state = "unknown"
			case !Fresh(f.At, now):
				state = "stale"
			case !*value:
				state = "incompatible"
			}
			result.Checks[field] = state
		}
		check("profile", r.Profile, f.Profile)
		check("credentials", r.Credentials, f.Credentials)
		check("pairing", r.Pairing, f.Pairing)
		if r.Pairing && s.SecondDevice != "" {
			check("dedicated", true, f.Dedicated)
			check("preserves_data", true, f.PreservesData)
		}
		if r.Pairing && s.SecondDevice != "" && result.Checks["pairing"] == "compatible" {
			peer := s.SecondDevice
			if name == peer {
				peer = s.Device
			}
			if f.Peer == "" {
				result.Checks["pairing"] = "unknown"
			} else if f.Peer != peer {
				result.Checks["pairing"] = "incompatible"
			}
		}
		check("endpoint", r.Endpoint, f.Endpoint)
		check("sound", r.Sound, f.Sound)
		check("automation", r.Automation, f.Automation)
		if r.Package != "" {
			a := f.Apps[r.Package]
			check("app", true, a.Installed)
			if result.Checks["app"] == "incompatible" && s.Build.APK != "" {
				result.Checks["app"] = "compatible"
			} else if result.Checks["app"] == "compatible" {
				signed := a.Signer == r.Signer
				version := a.Version == r.Version
				field := "version_code"
				if s.Build.APK != "" {
					version = a.Version <= r.Version
					field = "downgrade"
				}
				check("signer_sha256", true, &signed)
				check(field, true, &version)
				if a.Version <= 0 {
					result.Checks[field] = "unknown"
				}
				if a.Signer == "" {
					result.Checks["signer_sha256"] = "unknown"
				}
			}
		} else if s.Device == "" {
			for pkg, a := range f.Apps {
				if request.PackageName.MatchString(pkg) {
					check("app:"+pkg, true, a.Installed)
				}
			}
		}
		states := slices.Collect(maps.Values(result.Checks))
		for _, state := range []string{"unknown", "stale", "incompatible"} {
			if slices.Contains(states, state) {
				result.Status = state
			}
		}
		plan[name] = result
	}
	return plan
}

// Require checks every member of a pair but only one alternative in a pool.
func (p Plan) Require(pool, known bool) error {
	var reasons []string
	for _, name := range slices.Sorted(maps.Keys(p)) {
		result := p[name]
		if result.Status == "compatible" || (!known && result.Status != "incompatible") {
			if pool {
				return nil
			}
			continue
		}
		for _, field := range slices.Sorted(maps.Keys(result.Checks)) {
			if state := result.Checks[field]; state != "compatible" {
				reasons = append(reasons, name+" "+field+" "+state)
			}
		}
	}
	if len(reasons) > 0 {
		for _, result := range p {
			if _, paired := result.Checks["dedicated"]; paired {
				return fmt.Errorf("%s: ask the keeper to verify a dedicated test pair without logout or data loss, or choose another pair", strings.Join(reasons, ", "))
			}
		}
		return fmt.Errorf("%s: refresh keeper evidence or choose a compatible build and target", strings.Join(reasons, ", "))
	}
	return nil
}

// Fresh covers both physical observations and emulator readiness.
func Fresh(at, now time.Time) bool {
	return !at.IsZero() && !at.After(now) && now.Sub(at) < 5*time.Minute
}
