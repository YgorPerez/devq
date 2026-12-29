// Package device lists the kept devices: the physical test devices that only
// their keeper may use.
package device

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/seam"
)

// Device is one kept device.
type Device struct {
	Name string
	// Address is where adb reaches it over the network.
	Address string
	Identity
	// KeeperPort is where the adb server of the device's keeper listens. The
	// ordinary server, on 5037, never holds a kept device.
	KeeperPort int
	// OldLock is a lock file on the device that other software of ours takes.
	// A session holds it too, until that software is gone.
	OldLock string
}

// Identity is what a device says of itself, wherever it is.
type Identity struct {
	IP string `json:"ip,omitempty"` // private device address from local settings
	// Serial is the hardware serial, when known. adb shows it over USB, and
	// inside the names of the wireless-debugging addresses, which change.
	Serial string `json:"serial,omitempty"`
	// Model is how adb writes the model, see ADBModel. It tells the device apart
	// at an address nobody knew before.
	Model string `json:"model,omitempty"`
}

// Host is the address without its port.
func (d Device) Host() string {
	host, _, _ := net.SplitHostPort(d.Address)
	return host
}

// Named says whether the device's serial is part of this name.
func (d Device) Named(name string) bool {
	return d.Serial != "" && strings.Contains(strings.ToUpper(name), strings.ToUpper(d.Serial))
}

// kept are the devices as this build knows them. File corrects it.
var kept = []Device{
	{Name: "firestick", Identity: Identity{Model: "AFTSS"}, KeeperPort: 15041},
	{Name: "firestick2", KeeperPort: 15044},
	{Name: "redmi", Identity: Identity{Model: "Redmi_Note_11_Pro"}, KeeperPort: 15042, OldLock: "/data/local/tmp/redmi-runner.lock"},
	{Name: "tcl", Identity: Identity{Model: "Smart_TV_Pro"}, KeeperPort: 15043},
}

// Tests move the ports, so that they run side by side and never meet a real
// keeper.
func init() {
	shift := seam.Int("DEVQ_PORT_SHIFT", 0)
	for i := range kept {
		kept[i].KeeperPort += shift
	}
}

// File, in dirs.Settings, holds the serials and models that install was given,
// by device.
const File = "devices.json"

var load = sync.OnceValues(func() ([]Device, error) {
	list := slices.Clone(kept)
	given, err := readFile()
	if err != nil {
		return list, err
	}
	return apply(list, given)
})

func apply(list []Device, given map[string]Identity) ([]Device, error) {
	for i, d := range list {
		list[i].Identity = d.with(given[d.Name])
		if list[i].IP != "" {
			list[i].Address = net.JoinHostPort(list[i].IP, "5555")
		}
	}
	return list, configured(list)
}

func (i Identity) with(given Identity) Identity {
	if given.IP != "" {
		i.IP = given.IP
	}
	if given.Serial != "" {
		i.Serial = given.Serial
	}
	if given.Model != "" {
		i.Model = given.Model
	}
	return i
}

func readFile() (map[string]Identity, error) {
	dir, err := dirs.Settings()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, File)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]Identity{}, nil
	}
	if err != nil {
		return nil, err
	}
	given := map[string]Identity{}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&given); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if given == nil {
		return nil, errors.New("devices: expected an object")
	}
	return given, nil
}

// Problem says why File cannot be read. The devices are then only as this build
// knows them.
func Problem() error {
	_, err := load()
	return err
}

var (
	serialForm = regexp.MustCompile(`^[A-Za-z0-9]{6,40}$`) // a shorter one is part of too many names
	notInModel = regexp.MustCompile(`[^A-Za-z0-9]`)
)

// ADBModel writes a device's model as "adb devices -l" does.
func ADBModel(model string) string { return notInModel.ReplaceAllString(strings.TrimSpace(model), "_") }

// Corrected returns the content of File once these are added to it.
func Corrected(given map[string]Identity) ([]byte, error) {
	all, err := readFile()
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if _, ok := Find(name); !ok {
			return nil, fmt.Errorf("devices: %q is not a kept device: use one of %s", name, strings.Join(Names(), ", "))
		}
		one := given[name]
		if one.Serial != "" && !serialForm.MatchString(one.Serial) {
			return nil, fmt.Errorf("devices: %q is not the serial of %s: it has 6 to 40 letters and digits", one.Serial, name)
		}
		one.Model = ADBModel(one.Model)
		all[name] = all[name].with(one)
	}
	if _, err := apply(slices.Clone(kept), all); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(all, "", "  ")
	return append(data, '\n'), err
}

// All returns the kept devices, by name.
func All() []Device {
	list, _ := load() // Problem says why it may lack something
	return slices.Clone(list)
}

// Names returns the names of the kept devices, in order.
func Names() []string {
	names := make([]string, len(kept))
	for i, d := range kept {
		names[i] = d.Name
	}
	return names
}

// Find returns the device with that name.
func Find(name string) (Device, bool) {
	list, _ := load()
	i := slices.IndexFunc(list, func(d Device) bool { return d.Name == name })
	if i < 0 {
		return Device{}, false
	}
	return list[i], true
}

var _, tailnet, _ = net.ParseCIDR("100.64.0.0/10")

// No private infrastructure is embedded in a distributed executable.
func configured(list []Device) error {
	hosts := map[string]string{}
	for _, d := range list {
		if d.Address == "" && d.Name == "firestick2" {
			continue
		}
		if d.Host() == "" || d.Name == "redmi" && d.Serial == "" {
			return fmt.Errorf("devices: missing private settings for %s", d.Name)
		}
		ip := net.ParseIP(d.Host())
		if ip.To4() == nil || (!ip.IsPrivate() && !tailnet.Contains(ip)) || ip.String() != d.Host() {
			return fmt.Errorf("devices: invalid private address for %s", d.Name)
		}
		if d.Serial != "" && !serialForm.MatchString(d.Serial) {
			return fmt.Errorf("devices: invalid serial for %s", d.Name)
		}
		if other, exists := hosts[d.Host()]; exists {
			return fmt.Errorf("devices: address already belongs to %s", other)
		}
		hosts[d.Host()] = d.Name
	}
	return nil
}
