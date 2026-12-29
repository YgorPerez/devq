// Package guard stands in for adb. Installed under adb's name, with the real
// program beside it, it refuses the calls that would reach a kept device and
// becomes the real program for all others.
package guard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/proc"
)

// SessionVar names the one kept device that the programs of a keeper session
// may reach. A keeper session sets it for what it starts, and nothing else does.
const SessionVar = "DEVQ_SESSION"

// Called says whether this program was started as adb.
func Called() bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(self)), ".exe")
	return name == "adb" || name == stagedName
}

// Main does what adb was called for, or refuses it, and returns the exit code.
func Main() int {
	self, err := os.Executable()
	if err != nil {
		return failed(err)
	}
	// A link to adb leads here as well, and the real program is beside the file.
	if target, err := filepath.EvalSymlinks(self); err == nil {
		self = target
	}
	f := filesOf(self)
	// Without this the ordinary server reconnects a paired kept phone by itself.
	if _, set := os.LookupEnv("ADB_MDNS_AUTO_CONNECT"); !set {
		os.Setenv("ADB_MDNS_AUTO_CONNECT", "0")
	}
	real, err := f.program()
	if err != nil {
		return failed(err)
	}
	if err := device.Problem(); err != nil {
		return failed(err)
	}
	var offErr error
	d, kept := readCall(os.Args[1:]).find(
		func(args ...string) string { return ask(real, args) },
		func(d device.Device) bool {
			if d.Name == os.Getenv(SessionVar) {
				return true
			}
			until, err := liftedUntil(d.Name)
			if err != nil {
				offErr = err
				return false
			}
			return !until.IsZero()
		})
	if kept {
		if offErr != nil {
			failed(offErr)
		}
		return refuse(d)
	}
	for range 5 {
		var code int
		if code, err = become(real); err == nil {
			return code
		}
		if !errors.Is(err, fs.ErrNotExist) {
			break
		}
		// The guard was uninstalled or repaired in this very moment.
		if real, err = f.program(); err != nil {
			break
		}
	}
	return failed(err)
}

func failed(err error) int {
	fmt.Fprintln(os.Stderr, "devq guard:", err)
	return 1
}

func refuse(d device.Device) int {
	devq := Devq()
	fmt.Fprintf(os.Stderr, `devq guard: refused, nothing was run. %[1]s (%[2]s) is a kept device: only the %[1]s keeper uses it.
Queue your test instead: %[3]s submit request.json, then %[3]s wait <id>. It says how: %[3]s help request
For an emulator or another device, name it: adb -s <serial> ...
`, d.Name, d.Address, devq)
	if strings.HasPrefix(devq, `"`) {
		fmt.Fprintln(os.Stderr, "In PowerShell, write & before the quoted path.")
	}
	return 1
}

func warnUntied(err error) {
	fmt.Fprintln(os.Stderr, "devq guard: if this adb is killed, the program it runs may stay:", err)
}

// ask runs a question to the adb server. What adb says beside the answer, as
// when it starts the server, goes to the caller, who would see it without the
// guard too. When there is no answer the call itself fails the same way.
func ask(real string, args []string) string {
	// A server it starts may keep the pipe of the answer open.
	out, untied, err := proc.OutputTied(real, args, 2*time.Second)
	if untied != nil {
		warnUntied(untied)
	}
	if err != nil {
		return ""
	}
	return string(out)
}

// liftedUntil returns when the guard of the device comes back, or zero when it
// is not lifted.
func liftedUntil(name string) (time.Time, error) {
	now, err := clock.Now()
	if err != nil {
		return time.Time{}, err
	}
	lifted, err := readLifted()
	if err != nil {
		return time.Time{}, err
	}
	if until := lifted[name]; now.Before(until) {
		return until, nil
	}
	return time.Time{}, nil
}
