package command

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/autostart"
	"github.com/YgorPerez/devq/internal/device"
	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/filelock"
	"github.com/YgorPerez/devq/internal/guard"
	"github.com/YgorPerez/devq/internal/seam"
	"github.com/YgorPerez/devq/internal/session"
	"github.com/YgorPerez/devq/internal/store"
	"github.com/YgorPerez/devq/internal/taildrop"
	"github.com/YgorPerez/devq/internal/userpath"
)

const (
	rolePrimary   = "primary"
	roleStandby   = "standby"
	roleRequester = "requester"

	installLock = "install.lock"
	startLimit  = time.Minute // for a watcher that was started to say so

	installUsage = "[--role primary|standby|requester] [--standby-for machine] [--settings file | -] [--machine name] [--bin folder] [--adb file]..."
	installAbout = `set this machine up, or update it to this devq; needs --role the first time only;
      --settings has the T3 threads of the keepers, as watch.json in the README,
      and "devices", the private addresses, serials and models (see README);
      primary and standby also get the watcher, started when you sign in;
      a request or a release that runs goes on undisturbed`
)

func install(e env, args []string) error {
	flags := newFlags()
	role := flags.String("role", "", "")
	standbyFor := flags.String("standby-for", "", "")
	settingsFrom := flags.String("settings", "", "")
	machine := flags.String("machine", "", "")
	bin := flags.String("bin", "", "")
	var adbs []string
	flags.Func("adb", "", func(path string) error { adbs = append(adbs, path); return nil })
	if _, err := parse(flags, args); err != nil {
		return err
	}
	home, err := dirs.Settings()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	return filelock.Do(filepath.Join(home, installLock), func() error {
		// Everything is known and checked before the first change.
		old, err := guard.ReadInstalled()
		if err != nil {
			return err
		}
		if old == nil {
			old = new(guard.Installed)
		}
		now := *old
		now.Role = cmp.Or(*role, old.Role)
		switch now.Role {
		case rolePrimary, roleStandby, roleRequester:
		case "":
			return usageError("devq is not installed here yet: give --role primary, standby or requester")
		default:
			return usageError("--role is primary, standby or requester, not %q", now.Role)
		}
		if now.Role != roleStandby && *standbyFor != "" {
			return usageError("--standby-for is for the standby")
		}
		if now.Program, err = programPath(*bin, old.Program); err != nil {
			return err
		}
		given, err := e.givenSettings(*settingsFrom)
		if err != nil {
			return err
		}
		var files settingsFiles
		if len(given.Devices) > 0 || device.Problem() != nil {
			if files.devices, err = device.Corrected(given.Devices); err != nil {
				return usageError("--settings: %v", err)
			}
		}
		if now.Machine, err = machineName(*machine, old.Machine); err != nil {
			return err
		}
		if now.Role != roleRequester {
			if files.watch, err = newSettings(now, *standbyFor, given.watchSettings); err != nil {
				return err
			}
		} else if *settingsFrom != "" && (len(given.Devices) == 0 || !reflect.DeepEqual(given.watchSettings, watchSettings{})) {
			return usageError("a requester has no keepers, so its --settings can only have devices")
		}
		return e.setUp(home, *old, now, files, adbs)
	})
}

// givenSettings is what --settings takes: those of the watcher, and what this
// build does not know about the devices or has wrong.
type givenSettings struct {
	watchSettings
	Devices map[string]device.Identity `json:"devices"`
}

// settingsFiles are the new contents. One that is nil stays as it is.
type settingsFiles struct{ watch, devices []byte }

func (e env) givenSettings(from string) (given givenSettings, err error) {
	if from == "" {
		return given, nil
	}
	data, err := e.input(from)
	if err != nil {
		return given, err
	}
	if err := decodeStrictly(data, &given); err != nil {
		return given, usageError("--settings: %v", err)
	}
	return given, nil
}

// programPath is where devq goes: the folder that was asked for, the one it is
// in, or ~/.local/bin, which is on the PATH of agents on every machine we have.
func programPath(bin, old string) (string, error) {
	if bin == "" && old != "" {
		return old, nil
	}
	if bin == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		bin = filepath.Join(user, ".local", "bin")
	}
	name := "devq"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Abs(filepath.Join(bin, name))
}

// machineName is the name that the other machines find this one under.
func machineName(asked, old string) (string, error) {
	name := cmp.Or(asked, seam.Get("DEVQ_MACHINE"), old)
	if name == "" {
		var err error
		if name, err = os.Hostname(); err != nil {
			return "", fmt.Errorf("this machine has no name, give one with --machine: %w", err)
		}
	}
	found, sure, err := taildrop.Self(name)
	switch {
	case err != nil && asked == "":
		return "", fmt.Errorf("cannot learn this machine's name on the tailnet; start Tailscale, or give the name with --machine: %w", err)
	case err == nil && !found && asked != "":
		return "", usageError("this machine is %s on the tailnet, not %s", sure, asked)
	case err == nil && !found:
		name = sure
	}
	if _, err := store.SignName(name); err != nil {
		return "", err
	}
	return name, nil
}

// newSettings is the watcher's settings to be: those of now, with what was given.
func newSettings(now guard.Installed, standbyFor string, given watchSettings) ([]byte, error) {
	s, err := readWatchSettings()
	if err != nil {
		return nil, err
	}
	if s == nil {
		s = new(watchSettings)
	}
	s.T3, s.T3Base, s.Owner = cmp.Or(given.T3, s.T3), cmp.Or(given.T3Base, s.T3Base), cmp.Or(given.Owner, s.Owner)
	s.StandbyFor = cmp.Or(standbyFor, given.StandbyFor, s.StandbyFor)
	if given.Release != nil {
		s.Release = given.Release
	}
	if given.Keepers != nil {
		s.Keepers = given.Keepers
	}
	switch {
	case now.Role == rolePrimary:
		s.StandbyFor = ""
	case s.StandbyFor == "":
		return nil, usageError("name the primary with --standby-for")
	case strings.EqualFold(s.StandbyFor, now.Machine):
		return nil, usageError("--standby-for names this machine, %s", now.Machine)
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	s.T3 = cmp.Or(s.T3, findT3(user))
	s.T3Base = cmp.Or(s.T3Base, filepath.Join(user, ".t3"))
	if err := s.check(); err != nil {
		return nil, usageError("the watcher's settings are not complete, give them with --settings: %v", err)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	return append(data, '\n'), err
}

// findT3 returns the t3 program of the user's own T3 Code.
func findT3(user string) string {
	for _, path := range []string{filepath.Join(user, ".t3", "bin", "t3"), filepath.Join(user, ".local", "bin", "t3"), "t3"} {
		if found, err := exec.LookPath(path); err == nil && filepath.IsAbs(found) {
			return found
		}
	}
	return ""
}

func (e env) setUp(home string, old, now guard.Installed, files settingsFiles, adbs []string) error {
	say := func(format string, args ...any) { fmt.Fprintf(e.stdout, format+"\n", args...) }
	changed, err := guard.PutProgram(now.Program)
	if err != nil {
		return err
	}
	say("program: %s, %s", now.Program, map[bool]string{true: "put in place", false: "up to date"}[changed])

	folder := filepath.Dir(now.Program)
	if old.OnPath != "" && old.OnPath != folder {
		if err := userpath.Remove(old.OnPath); err != nil {
			return err
		}
		now.OnPath = ""
	}
	if added, err := userpath.Add(folder); err != nil {
		say("PATH: %s could not be added: %v", folder, err)
	} else if added {
		now.OnPath = folder
		say("PATH: %s was added; programs see it after you sign in again", folder)
	}
	if old.Program != "" && old.Program != now.Program {
		now.Replaces = old.Program
	}
	if now.Replaces == now.Program {
		now.Replaces = ""
	}
	if err := now.Save(); err != nil {
		return err
	}
	if command := guard.Devq(); command != "devq" {
		say("PATH: the shell of this call does not find devq; %s works everywhere", command)
	}
	say("role: %s, as %s", now.Role, now.Machine)

	if files.devices != nil {
		if err := guard.WriteFile(filepath.Join(home, device.File), files.devices, 0o600); err != nil {
			return err
		}
		say("devices: what was given about them is noted")
	}
	// A guard that fails must not keep the watcher from its update.
	failed := e.guardAll(adbs)
	if now.Role == roleRequester {
		failed = errors.Join(failed, e.removeWatcher(home))
	} else {
		failed = errors.Join(failed, e.setUpWatcher(home, now.Program, files.watch))
	}
	if failed == nil && now.Replaces != "" {
		if _, failed = guard.RemoveProgram(now.Replaces); failed == nil {
			now.Replaces = ""
			failed = now.Save()
		}
	}
	if failed != nil {
		return failed
	}
	say("Done. Now run: %s doctor", guard.Devq())
	return nil
}

// guardAll puts the guard, of this version, in front of every adb.
func (e env) guardAll(adbs []string) error {
	known, err := guard.Known()
	if err != nil {
		return err
	}
	adbs = slices.Concat(adbs, guard.Found())
	for _, path := range known {
		if !guard.Look(path, true).Gone {
			adbs = append(adbs, path)
		}
	}
	if len(adbs) == 0 {
		fmt.Fprintln(e.stdout, "guard: there is no adb here, so none is needed")
		return nil
	}
	var all []string
	for _, path := range adbs {
		if !slices.Contains(all, path) {
			all = append(all, path)
		}
	}
	return e.each(all, guard.Install)
}

func (e env) setUpWatcher(home, program string, settings []byte) error {
	path := filepath.Join(home, settingsFile)
	if old, err := os.ReadFile(path); err != nil || !bytes.Equal(old, settings) {
		if err := guard.WriteFile(path, settings, 0o600); err != nil {
			return err
		}
	}
	changed, err := autostart.Set(program)
	if err != nil {
		return err
	}
	want, err := wantRunning(home, program)
	if err != nil {
		return err
	}
	runs := func() (bool, *running, error) {
		r, err := watching(home)
		return err == nil && r != nil && r.Program == want.Program && r.Settings == want.Settings, r, err
	}
	right, r, err := runs()
	if err != nil {
		return err
	}
	if right && !changed {
		fmt.Fprintln(e.stdout, "watcher: runs, up to date")
		return nil
	}
	if r != nil {
		fmt.Fprintln(e.stdout, "watcher: waiting until it ends its pass")
		if err := withoutWatcher(home, func() error { return nil }); err != nil {
			return err
		}
	}
	for start := time.Now(); ; {
		// Repeated, because the system ignores a start while the last one still ends.
		if err := autostart.Start(); err != nil {
			return err
		}
		for range 30 {
			if right, _, err = runs(); right {
				fmt.Fprintln(e.stdout, "watcher: started, and starts when you sign in")
				return nil
			}
			time.Sleep(100 * time.Millisecond)
		}
		if time.Since(start) > startLimit {
			return errors.Join(fmt.Errorf("the watcher does not start: run %s watch here and see why", guard.Devq()), err)
		}
	}
}

// removeWatcher ends the watcher and forgets its settings.
func (e env) removeWatcher(home string) error {
	return withoutWatcher(home, func() error {
		was, err := autostart.Remove()
		if err != nil {
			return err
		}
		if was {
			fmt.Fprintln(e.stdout, "watcher: removed")
		}
		return remove(home, settingsFile, "watch-state.json", "watch.log", "watch.log.old")
	})
}

// remove deletes the files in the folder that match, and does not mind if there
// are none.
func remove(folder string, patterns ...string) error {
	var failed []error
	for _, pattern := range patterns {
		found, err := filepath.Glob(filepath.Join(folder, pattern))
		failed = append(failed, err)
		for _, path := range found {
			failed = append(failed, os.RemoveAll(path))
		}
	}
	return errors.Join(failed...)
}

func uninstall(e env, args []string) error {
	if _, err := parse(newFlags(), args); err != nil {
		return err
	}
	home, err := dirs.Settings()
	if err != nil {
		return err
	}
	cache, err := dirs.Cache()
	if err != nil {
		return err
	}
	if _, err := os.Stat(home); errors.Is(err, fs.ErrNotExist) {
		_, err := fmt.Fprintln(e.stdout, "devq is not installed here.")
		return err
	}
	for _, name := range device.Names() {
		s, err := session.Current(name)
		if err != nil {
			return fmt.Errorf("nothing was changed: %w", err)
		}
		if s != nil {
			return fmt.Errorf("a session of %s is open here, by %s; nothing was changed. Close it first: %s session close %s", name, s.Holder, guard.Devq(), name)
		}
	}
	if held, err := lockHeld(filepath.Join(home, releaseLock)); err != nil {
		return fmt.Errorf("cannot tell whether a release is under way here; nothing was changed: %w", err)
	} else if held {
		return errors.New("a release is under way here; nothing was changed. Repeat this when it is done")
	}
	err = filelock.Do(filepath.Join(home, installLock), func() error {
		i, err := guard.ReadInstalled()
		if err != nil {
			return err
		}
		if err := e.removeWatcher(home); err != nil {
			return err
		}
		if err := guardUninstall(e, nil); err != nil {
			return err
		}
		if i == nil {
			return nil
		}
		if i.OnPath != "" {
			if err := userpath.Remove(i.OnPath); err != nil {
				return err
			}
			fmt.Fprintf(e.stdout, "PATH: %s was taken off\n", i.OnPath)
		}
		to, err := guard.RemoveProgram(i.Program)
		if err != nil {
			return err
		}
		fmt.Fprintf(e.stdout, "program: %s is gone\n", i.Program)
		if to != "" {
			fmt.Fprintf(e.stdout, "program: this running copy is now %s; delete it any time\n", to)
		}
		return (*guard.Installed)(nil).Save() // last, so that an interrupted call can be repeated
	})
	if err != nil {
		return err
	}
	// Recordings, results and keys are the user's.
	err = errors.Join(
		remove(home, "guard-*", "session", "*.lock", device.File),
		remove(cache, "queue-*", downloadDir, "new-*", "*.lock"),
	)
	left := map[string]bool{}
	for _, folder := range []string{home, cache} {
		os.Remove(folder) // only when it is empty
		entries, _ := os.ReadDir(folder)
		for _, entry := range entries {
			left[filepath.Join(folder, entry.Name())] = true
		}
	}
	for _, path := range slices.Sorted(maps.Keys(left)) {
		fmt.Fprintf(e.stdout, "kept: %s\n", path)
	}
	return err
}
