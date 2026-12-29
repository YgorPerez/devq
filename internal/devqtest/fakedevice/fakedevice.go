// Package fakedevice is a device in a folder: a file for each thing a dumpsys or
// a proc file would answer, which tests write and the fake adb reads.
package fakedevice

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Folder is the folder of one device.
type Folder string

// Name is how an address or a serial is written as a file name.
func Name(serial string) string { return strings.ReplaceAll(serial, ":", "_") }

// At is the device with that address or serial.
func At(root, serial string) Folder { return Folder(filepath.Join(root, Name(serial))) }

// Path is the file for one thing.
func (d Folder) Path(name string) string { return filepath.Join(string(d), filepath.FromSlash(name)) }

// Online says that the device is there and connected.
func (d Folder) Online() bool {
	_, gone := os.Stat(string(d))
	_, offline := os.Stat(d.Path("offline"))
	return gone == nil && offline != nil
}

// Get returns what the device answers, or nothing.
func (d Folder) Get(name string) string {
	for range 200 {
		data, err := os.ReadFile(d.Path(name))
		if err == nil {
			return string(data)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		time.Sleep(5 * time.Millisecond) // it is being replaced right now
	}
	panic("cannot read " + d.Path(name))
}

// Set changes what the device answers.
func (d Folder) Set(name, value string) {
	path := d.Path(name)
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	for range 200 {
		draft := fmt.Sprintf("%s.%d", path, os.Getpid())
		if err = os.WriteFile(draft, []byte(value), 0o600); err == nil {
			if err = os.Rename(draft, path); err == nil {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	panic(err)
}

// Remove makes the device answer nothing.
func (d Folder) Remove(name string) {
	for range 200 {
		if err := os.Remove(d.Path(name)); err == nil || errors.Is(err, fs.ErrNotExist) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	panic("cannot remove " + d.Path(name))
}

var (
	words  = regexp.MustCompile(`(?:'[^']*'|\\'|[^\s'])+`)
	quotes = regexp.MustCompile(`'([^']*)'|\\(')`)
)

// Run does what the commands, one per line, would do on the device, records
// them in the file ran and returns their output.
func (d Folder) Run(script string) string {
	var out strings.Builder
	for line := range strings.Lines(script) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		d.Set("ran", d.Get("ran")+line+"\n")
		w := words.FindAllString(line, -1)
		for i := range w {
			w[i] = quotes.ReplaceAllString(w[i], "$1$2")
		}
		switch {
		case line == "dumpsys hdmi_control":
			enabled := d.Get("hdmi") == "enabled" || d.Get("settings/global/hdmi_control_enabled") != "0"
			fmt.Fprintf(&out, "mHdmiControlEnabled: %t\n", enabled)
		case w[0] == "settings" && len(w) >= 4:
			name := "settings/" + w[2] + "/" + w[3]
			switch w[1] {
			case "get":
				value := d.Get(name)
				if value == "" {
					value = "null"
				}
				fmt.Fprintln(&out, value)
			case "put":
				if d.Get("stuck") != w[3] {
					d.Set(name, w[4])
				}
			case "delete":
				d.Remove(name)
			}
		case w[0] == "am" && w[1] == "force-stop" && d.Get("protected") == w[2]:
			fmt.Printf("%sjava.lang.SecurityException: Cannot force stop protected package: %s\n\tat com.android.server.am.ActivityManagerService.java:1\n", out.String(), w[2])
			os.Exit(255)
		case w[0] == "am" && w[1] == "force-stop":
			if strings.Contains(d.Get("window"), w[2]+"/") {
				d.Set("window", Front("com.example.launcher/.Home"))
			}
		case w[0] == "pm" && w[1] == "list":
			out.WriteString(d.Get("packages"))
		case w[0] == "pm" && w[1] == "clear" && w[2] == "com.example.app":
			d.Remove("downloads")
			d.Remove("permanent")
			fmt.Fprintln(&out, "Success")
		case w[0] == "pm":
			fmt.Fprintln(&out, "Success")
		case w[0] == "kill":
			d.Set("ps", strings.Join(slices.DeleteFunc(strings.SplitAfter(d.Get("ps"), "\n"), func(p string) bool {
				f := strings.Fields(p)
				return len(f) > 0 && f[0] == w[1] && !strings.Contains(p, "immortal")
			}), ""))
		case w[0] == "logcat":
			if strings.HasSuffix(line, "-m 1") {
				out.WriteString(d.Get("oldest"))
			} else {
				out.WriteString(d.Get("events"))
			}
		}
	}
	return out.String()
}

// Front is what the window manager says when this activity has the focus.
func Front(activity string) string {
	return "  mCurrentFocus=Window{1a2b3c u0 " + activity + "}\n  mFocusedApp=ActivityRecord{4d5e6f u0 " + activity + " t7}\n"
}
