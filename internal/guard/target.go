package guard

import (
	"context"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/device"
)

// asker runs the real adb for a question to its server and returns the answer,
// or "" when it gave none.
type asker func(args ...string) string

// find returns the kept device that the call would reach, or false. Devices in
// skip count as any other device.
func (c call) find(ask asker, skip func(device.Device) bool) (device.Device, bool) {
	var kept []device.Device
	for _, d := range device.All() {
		if !skip(d) {
			kept = append(kept, d)
		}
	}
	for _, d := range kept {
		if c.port == strconv.Itoa(d.KeeperPort) {
			return d, true
		}
	}
	if c.serves {
		return device.Device{}, false
	}
	if (c.command == "connect" || c.command == "pair") && len(c.args) > 0 {
		if d, ok := named(kept, c.args[0]); ok {
			return d, true
		}
		if d, ok := resolved(kept, hostOf(c.args[0])); ok {
			return d, true
		}
		if d, ok := announced(kept, c.args[0], ask); ok {
			return d, true
		}
	}
	if !c.reachesDevice() {
		return device.Device{}, false
	}
	if c.id == "" && c.serial != nil {
		if d, ok := named(kept, *c.serial); ok {
			return d, true
		}
		if hostPort.MatchString(*c.serial) {
			if d, ok := resolved(kept, hostOf(*c.serial)); ok {
				return d, true
			}
		}
		// A plain serial says all there is to know, once we know those of the kept
		// devices. An address may have changed hands, and "model:..." or "usb:..."
		// says nothing without the list.
		unknown := slices.ContainsFunc(kept, func(d device.Device) bool { return d.Serial == "" })
		if !unknown && !strings.ContainsAny(*c.serial, ":-.") || strings.HasPrefix(*c.serial, "emulator-") {
			return device.Device{}, false
		}
	}
	var reached []transport
	for _, t := range transports(ask(append(c.server, "devices", "-l")...)) {
		switch {
		case strings.HasPrefix(t.state, "no permissions"): // adb passes over it
		case c.id != "":
			if t.id == c.id {
				reached = append(reached, t)
			}
		case c.serial != nil:
			if t.matches(*c.serial) {
				reached = append(reached, t)
			}
		case c.kind == "" || c.kind == t.kind():
			reached = append(reached, t)
		}
	}
	if len(reached) != 1 {
		return device.Device{}, false // adb itself refuses none and several
	}
	for _, d := range kept {
		if is(d, reached[0].serial) || d.Model != "" && reached[0].info["model"] == d.Model {
			return d, true
		}
	}
	return device.Device{}, false
}

// is says whether adb would show the device under this serial or address, with
// any port: wireless debugging changes it.
func is(d device.Device, name string) bool {
	return d.Address != "" && hostOf(name) == d.Host() || d.Named(name)
}

func named(kept []device.Device, name string) (device.Device, bool) {
	for _, d := range kept {
		if is(d, name) {
			return d, true
		}
	}
	return device.Device{}, false
}

// resolved finds the device behind a host name.
func resolved(kept []device.Device, host string) (device.Device, bool) {
	if host == "localhost" || net.ParseIP(host) != nil || strings.ContainsAny(host, ": ") || strings.Contains(host, "._") {
		return device.Device{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// A name that does not resolve reaches nothing, and adb says so.
	addresses, _ := net.DefaultResolver.LookupHost(ctx, host)
	for _, address := range addresses {
		if d, ok := named(kept, address); ok {
			return d, true
		}
	}
	return device.Device{}, false
}

// announced finds the device that announces wireless debugging at this address.
func announced(kept []device.Device, address string, ask asker) (device.Device, bool) {
	host := hostOf(address)
	if ip := net.ParseIP(host); ip == nil || ip.IsLoopback() {
		return device.Device{}, false
	}
	for _, line := range strings.Split(ask("mdns", "services"), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || hostOf(fields[len(fields)-1]) != host {
			continue
		}
		if d, ok := named(kept, fields[0]); ok {
			return d, true
		}
	}
	return device.Device{}, false
}

func hostOf(address string) string {
	address = strings.TrimPrefix(strings.TrimPrefix(address, "tcp:"), "udp:")
	if host, _, err := net.SplitHostPort(address); err == nil {
		address = host
	}
	return strings.Trim(address, "[]")
}

// transport is one line of "adb devices -l".
type transport struct {
	serial, state, path, id string
	info                    map[string]string // product, model, device
}

// A serial may hold spaces, as in "adb-X (2)._adb-tls-connect._tcp".
var transportLine = regexp.MustCompile(`^(.+?)\s+(no permissions.*?|offline|bootloader|device|host|recovery|rescue|sideload|unauthorized|authorizing|connecting|detached|unknown)((?: +\S+)*)$`)

func transports(list string) []transport {
	var all []transport
	for _, line := range strings.Split(list, "\n") {
		m := transportLine.FindStringSubmatch(strings.TrimRight(line, "\r "))
		if m == nil {
			continue
		}
		t := transport{serial: m[1], state: m[2], info: map[string]string{}}
		for _, field := range strings.Fields(m[3]) {
			switch key, value, _ := strings.Cut(field, ":"); key {
			case "transport_id":
				t.id = value
			case "product", "model", "device":
				t.info[key] = value
			default:
				t.path = field
			}
		}
		all = append(all, t)
	}
	return all
}

var hostPort = regexp.MustCompile(`:\d+$`)

// kind is how adb reaches it: -e means every transport that is not USB.
func (t transport) kind() string {
	if strings.HasPrefix(t.path, "usb:") {
		return "usb"
	}
	if strings.HasPrefix(t.serial, "emulator-") || strings.Contains(t.serial, ":") || strings.Contains(t.serial, "._adb") {
		return "local"
	}
	return "usb"
}

// matches follows atransport::MatchesTarget.
func (t transport) matches(target string) bool {
	if target == t.serial || target == t.path {
		return true
	}
	if key, value, ok := strings.Cut(target, ":"); ok && t.info[key] != "" {
		return value == t.info[key]
	}
	target = strings.TrimPrefix(strings.TrimPrefix(target, "tcp:"), "udp:")
	return t.kind() == "local" && (target == t.serial || hostOf(t.serial) == target)
}
