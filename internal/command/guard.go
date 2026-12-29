package command

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/guard"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
)

const (
	guardUsage = "<install | uninstall> [adb file]... | <status | repair> | off <device> [--for 1h] | on <device>"
	guardAbout = `refuse direct adb use of the kept devices on this machine;
      install without files takes every adb on PATH and in the SDK, uninstall every guarded one;
      status exits 1 when an adb has no guard, repair puts a guard back after an SDK update;
      off lifts the guard of one device for a while, for the Owner only, and keeps its keepers
      off it on every machine; on ends that early`
	liftLimit = 12 * time.Hour
)

func guardCommand(e env, args []string) error {
	if len(args) == 0 {
		return usageError("missing what to do: devq guard %s", guardUsage)
	}
	what, args := args[0], args[1:]
	switch what {
	case "install", "uninstall":
		if slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "-") }) {
			_, err := parse(newFlags(), args)
			return err
		}
		if what == "install" {
			return guardInstall(e, args)
		}
		return guardUninstall(e, args)
	case "status", "repair":
		if _, err := parse(newFlags(), args); err != nil {
			return err
		}
		if what == "status" {
			return guardStatus(e)
		}
		return guardRepair(e)
	case "off":
		return guardOff(e, args)
	case "on":
		return guardOn(e, args)
	case "-h", "--help", "help":
		_, err := parse(newFlags(), []string{"-h"})
		return err
	}
	return usageError("%q is not something the guard does: devq guard %s", what, guardUsage)
}

// healGuard puts a lost guard back on a machine without a watcher to do it. The
// command goes on whatever comes of it.
func (e env) healGuard() {
	if i, err := guard.ReadInstalled(); err == nil && i != nil && i.Role != roleRequester {
		return
	}
	did, err := guard.Heal()
	for _, line := range did {
		fmt.Fprintln(e.stderr, "devq guard:", line)
	}
	if err != nil {
		fmt.Fprintf(e.stderr, "warning: the kept devices are not guarded here: %v\n", err)
	}
}

func guardInstall(e env, paths []string) error {
	if len(paths) == 0 {
		if paths = guard.Found(); len(paths) == 0 {
			return errors.New("there is no adb on PATH or in the SDK; name the file")
		}
	}
	if err := e.each(paths, guard.Install); err != nil {
		return err
	}
	known, err := guard.Known()
	if err != nil {
		return err
	}
	for _, path := range guard.Found() {
		if s := guard.Look(path, slices.Contains(known, path)); s.Bad {
			fmt.Fprintf(e.stdout, "%s: %s\n", s.Path, s.Text)
		}
	}
	return nil
}

func guardUninstall(e env, paths []string) error {
	if len(paths) == 0 {
		var err error
		if paths, err = guard.Known(); err != nil {
			return err
		}
		if len(paths) == 0 {
			_, err := fmt.Fprintln(e.stdout, "No adb has a guard.")
			return err
		}
	}
	return e.each(paths, guard.Uninstall)
}

func guardRepair(e env) error {
	paths, err := guard.Known()
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("no adb was given a guard here; use devq guard install")
	}
	return e.each(paths, func(path string) (string, error) {
		if s := guard.Look(path, true); s.Gone {
			return s.Text, nil
		}
		return guard.Install(path)
	})
}

// each does the same to all files. One that fails does not stop the others.
func (e env) each(paths []string, do func(string) (string, error)) error {
	var failed []string
	for _, path := range paths {
		did, err := do(path)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		fmt.Fprintf(e.stdout, "%s: %s\n", path, did)
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "\n"))
	}
	return nil
}

func guardStatus(e env) error {
	known, err := guard.Known()
	if err != nil {
		return err
	}
	bad := false
	paths := slices.Clone(known)
	for _, path := range guard.Found() {
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	for _, path := range paths {
		s := guard.Look(path, slices.Contains(known, path))
		bad = bad || s.Bad
		fmt.Fprintf(e.stdout, "%s: %s\n", s.Path, s.Text)
	}
	if len(paths) == 0 {
		fmt.Fprintln(e.stdout, "No adb found.")
	}
	lifted, err := guard.Lifted(device.Names())
	if err != nil {
		return err
	}
	for _, line := range lifted {
		fmt.Fprintln(e.stdout, line)
	}
	if bad {
		return exitError{exitFailed, "the kept devices are not guarded everywhere"}
	}
	return nil
}

func guardOff(e env, args []string) error {
	flags := newFlags()
	length := flags.Duration("for", time.Hour, "")
	pos, err := parse(flags, args, "the device")
	if err != nil {
		return err
	}
	if err := knownDevice(pos[0]); err != nil {
		return err
	}
	if *length <= 0 || *length > liftLimit {
		return usageError("--for must be more than zero and at most %v", liftLimit)
	}
	now, err := clock.Now()
	if err != nil {
		return err
	}
	until := now.Add(*length)
	if err := guard.Lift(pos[0], until); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.stdout, "The guard of %s is off until %s and then comes back by itself.\n", pos[0], until.Format(minuteStamp)); err != nil {
		return err
	}
	// The guard is off whatever comes of the rest.
	if err := e.keepersOff(pos[0], until); err != nil {
		fmt.Fprintf(e.stderr, "warning: the keepers were not told, so one may use %s in the meantime; repeat this to tell them: %v\n", pos[0], err)
	}
	return nil
}

// keepersOff keeps the keepers of every machine off the device until then.
func (e env) keepersOff(name string, until time.Time) error {
	here, err := thisMachine()
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	var running []*request.Request
	err = o.change("The Owner uses "+name+" by hand", func(q *queue) error {
		q.TakeOff(name, store.Off{Until: until, Machine: here})
		running = slices.DeleteFunc(slices.Clone(q.Requests), func(r *request.Request) bool {
			return r.State != request.Running || !slices.Contains(r.Devices(), name)
		})
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "No keeper starts on %s before that, on any machine.\n", name)
	for _, r := range running {
		fmt.Fprintf(e.stdout, "Request %d runs there now with %s, which is told to pause at its next command.\n", r.ID, r.Run)
	}
	return nil
}

// keepersOn lets the keepers use the device again.
func (e env) keepersOn(name string) error {
	here, err := thisMachine()
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	var was store.Off
	var is bool
	err = o.change("The Owner gives "+name+" back", func(q *queue) error {
		was, is = q.PutOn(name)
		return nil
	})
	if err == nil && is && was.Machine != here && o.now.Before(was.Until) {
		fmt.Fprintf(e.stdout, "Its guard on %s stays off until %s, or until devq guard on %s there.\n", was.Machine, was.Until.Format(minuteStamp), name)
	}
	return err
}

func guardOn(e env, args []string) error {
	pos, err := parse(newFlags(), args, "the device")
	if err != nil {
		return err
	}
	if err := knownDevice(pos[0]); err != nil {
		return err
	}
	if err := guard.Lift(pos[0], time.Time{}); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.stdout, "The guard of %s is on.\n", pos[0]); err != nil {
		return err
	}
	if err := e.keepersOn(pos[0]); err != nil {
		fmt.Fprintf(e.stderr, "warning: the keepers were not told, so they leave %s alone until the time of devq guard off; repeat this to tell them: %v\n", pos[0], err)
	}
	return nil
}
