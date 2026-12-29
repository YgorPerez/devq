package command

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/proc"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/session"
	"github.com/YgorPerez/devq/internal/t3"
)

// Exit codes of the session commands and in-use.
const (
	exitInUse   = 5 // a person uses the device
	exitHeld    = 6 // another session has the device
	exitOffline = 7 // the device cannot be reached
	exitSpoiled = 8 // begin and end: the run is spoiled
)

const (
	sessionUsage = `open <id> [--app package]... [--keeper name] [--machine name]
  devq session begin <id> | end <id>
  devq session playback <id> [--use play-N|resume --fixed-hdmi --debug-sha256 digest --version version]
  devq session exec <device> -- <command>...
  devq session env <device> [--shell sh | powershell]
  devq session set <device> <system | secure | global> <key> <value> [--persist]
  devq session pair <device> <peer>
  devq session clear <device> <package> [--shared --notify thread ...]
  devq session did <device> <what> [--undo command | --persist]
  devq session status <device> | close <device>`
	sessionAbout = `for keepers: have the devices of a claimed request to yourself, until close or the end of the lease;
      begin and end go around each run and say whether something spoiled it (exit code 8);
      exec and env give adb and agent-device that see only that device;
      set, clear and did note what changes, so that close can put it back;
      exit code 5 a person uses the device, 6 another session has it, 7 it cannot be reached`
)

func sessionCommand(e env, args []string) error {
	if len(args) == 0 {
		return usageError("missing what to do: devq session %s", sessionUsage)
	}
	what, args := args[0], args[1:]
	do, ok := map[string]func(env, []string) error{
		"playback": playback, "open": sessionOpen, "begin": sessionBegin, "end": sessionEnd, "exec": sessionExec, "env": sessionEnv,
		"set": sessionSet, "pair": sessionPair, "clear": sessionClear, "did": sessionDid, "status": sessionStatus, "close": sessionClose,
		"hold": func(e env, _ []string) error { return session.Hold(os.Stdin, os.Stdout, e.stderr) }, // what open starts
		"help": func(env, []string) error { _, err := parse(newFlags(), []string{"-h"}); return err },
	}[strings.TrimLeft(what, "-")]
	if !ok {
		return usageError("%q is not something a session does: devq session %s", what, sessionUsage)
	}
	return sessionExit(do(e, args))
}

// sessionExit gives each reason why there is no session its exit code.
func sessionExit(err error) error {
	var ended *session.Ended
	if errors.As(err, &ended) && strings.HasPrefix(ended.Report.EndedEarly, "human input") {
		return exitError{exitInUse, err.Error()}
	}
	var used *session.InUse
	var busy *session.Busy
	var offline *session.Offline
	switch {
	case errors.As(err, &used):
		return exitError{exitInUse, err.Error()}
	case errors.As(err, &busy):
		return exitError{exitHeld, err.Error()}
	case errors.As(err, &offline):
		return exitError{exitOffline, err.Error()}
	}
	return err
}

// inUse looks at a device that no request runs on. While one does, a look would
// be the second adb client that spoils it.
func inUse(e env, args []string) error {
	pos, err := parse(newFlags(), args, "the device")
	if err != nil {
		return err
	}
	if err := knownDevice(pos[0]); err != nil {
		return err
	}
	v, err := lookAt(e, pos[0])
	if err != nil {
		return err
	}
	if err := e.printJSON(v); err != nil {
		return err
	}
	if v.InUse {
		return exitError{code: exitInUse}
	}
	return nil
}

// lookAt is inUse without its output. Its errors have an exit code.
func lookAt(e env, name string) (v session.Verdict, err error) {
	o, err := openQueue(e)
	if err != nil {
		return v, err
	}
	q, err := o.load()
	if err != nil {
		return v, err
	}
	if off, is := q.OffAt(q.now)[name]; is {
		return v, exitError{exitInUse, fmt.Sprintf("%s is %s; the device was not looked at", name, byHand(off))}
	}
	for _, r := range q.Requests {
		if r.State == request.Running && slices.Contains(r.Devices(), name) && o.now.Before(r.Run.LeaseUntil) {
			return v, exitError{exitHeld, fmt.Sprintf("request %d runs on %s with %s; the device was not looked at", r.ID, name, r.Run)}
		}
	}
	if s, err := session.Current(name); err != nil {
		return v, err
	} else if s != nil {
		return v, exitError{exitHeld, fmt.Sprintf("a session of %s is open on this machine, by %s; the device was not looked at", name, s.Holder)}
	}
	v, err = session.Look(name, q.Released(name))
	return v, sessionExit(err)
}

func sessionOpen(e env, args []string) error {
	flags := newFlags()
	var apps []string
	flags.Func("app", "", func(app string) error { apps = append(apps, app); return nil })
	holder := holderFlags(flags)
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	q, err := o.load()
	if err != nil {
		return err
	}
	r, err := q.held(id, holder)
	if err != nil {
		return err
	}
	if q.backfillDue(r) {
		return fmt.Errorf("backfill %d must stop: renew to release it", id)
	}
	if why, is := q.ownersDevice(r); is {
		return exitError{exitInUse, why}
	}
	if !q.now.Before(r.Run.LeaseUntil) {
		return fmt.Errorf("the lease of request %d ended at %s: devq renew %d", id, r.Run.LeaseUntil.Format("15:04 MST"), id)
	}
	for _, app := range r.Apps {
		if !slices.Contains(apps, app) {
			apps = append(apps, app)
		}
	}
	if len(apps) == 0 {
		return usageError("request %d does not say which apps it opens: name each with --app, or they count as interference", id)
	}
	if i := slices.IndexFunc(apps, func(app string) bool { return !request.PackageName.MatchString(app) }); i >= 0 {
		return usageError("--app %q is not the name of an Android package", apps[i])
	}
	devices := []string{r.KeeperDevice()}
	for _, name := range r.Devices() {
		if name != devices[0] {
			devices = append(devices, name)
		}
	}
	released := map[string]time.Time{}
	for _, name := range devices {
		released[name] = q.Released(name)
	}
	if r.Mixed != nil {
		here, errHere := thisMachine()
		if errHere != nil {
			return errHere
		}
		if here != r.Run.Machine {
			return errors.New("open the mixed session on its keeper machine")
		}
		// Only one opener may start the adapter, even across concurrent CLI calls.
		err = o.change("Start mixed session", func(q *queue) error {
			current, err := q.held(id, holder)
			if err != nil {
				return err
			}
			if current.Mixed == nil || current.Mixed.Attempt != r.Mixed.Attempt || current.Mixed.Started {
				return errors.New("mixed session already started or reservation changed")
			}
			if why, off := q.ownersDevice(current); off {
				return errors.New(why)
			}
			current.Mixed.Started = true
			r = current
			return nil
		})
		if err != nil {
			return err
		}
	}
	s, err := session.Open(session.Plan{
		Mixed: r.Mixed, BackfillFor: r.Run.BackfillFor, Released: released, Devices: devices, Holder: r.Run.String(), Request: id, LeaseUntil: r.Run.LeaseUntil, Apps: apps,
		Requirements: r.Requirements, Build: request.Build{APK: r.Build.APK},
	}, "session", "hold")
	if err != nil && r.Mixed != nil {
		// A lost reply does not prove the holder failed to start.
		live, checkErr := session.Current(r.Mixed.Physical)
		if checkErr != nil || (live != nil && live.Mixed != nil && *live.Mixed == *r.Mixed) {
			return errors.Join(err, checkErr, errors.New("verify mixed session before release"))
		}
		return errors.Join(err, o.change("Release failed mixed session", func(q *queue) error {
			current, err := q.held(id, holder)
			if err != nil {
				return err
			}
			if current.Mixed == nil || *current.Mixed != *r.Mixed {
				return errors.New("mixed reservation changed")
			}
			current.PutBack()
			return nil
		}))
	}
	if err != nil {
		return err
	}
	if len(s.Agent) == 0 {
		fmt.Fprintln(e.stderr, "warning: there is no agent-device in ~/.t3/tools here, or no node; the session has adb only")
	}
	for _, name := range s.Leftover {
		fmt.Fprintf(e.stdout, "%s: the last session left changes behind; they are put back now.\n", name)
	}
	_, err = fmt.Fprintf(e.stdout, "The session of %s is open until %s. Close it before you finish the last request.\n",
		strings.Join(devices, " and "), s.LeaseUntil.Format(minuteStamp))
	return err
}

func sessionBegin(e env, args []string) error {
	flags := newFlags()
	holder := holderFlags(flags)
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	q, err := o.load()
	if err != nil {
		return err
	}
	r, err := q.held(id, holder)
	if err != nil {
		return err
	}
	if q.backfillDue(r) {
		return fmt.Errorf("backfill %d must stop: renew to release it", id)
	}
	if why, is := q.ownersDevice(r); is {
		return exitError{exitInUse, why + ": close the session and pause"}
	}
	s, err := session.Find(r.KeeperDevice())
	if err != nil {
		return err
	}
	if (s.Mixed != nil || r.Mixed != nil) && (s.Mixed == nil || r.Mixed == nil || *s.Mixed != *r.Mixed || len(s.Runs) > 0) {
		return fmt.Errorf("mixed session attempt changed or already ran")
	}
	if (s.BackfillFor != 0 || r.Run.BackfillFor != 0) && (s.Request != id || s.BackfillFor != r.Run.BackfillFor || !s.LeaseUntil.Equal(r.Run.LeaseUntil)) {
		return fmt.Errorf("open a matching backfill session for request %d", id)
	}
	if r.Requirements != nil && (s.Request != id || s.Requirements == nil) {
		return fmt.Errorf("open a checked session for request %d first", id)
	}
	for _, name := range r.Devices() {
		if !slices.Contains(s.Devices, name) {
			return fmt.Errorf("the open session does not hold %s", name)
		}
	}
	if _, _, err := s.Tell(session.Order{Do: "lease", Until: r.Run.LeaseUntil}); err != nil {
		return err
	}
	return e.printRun(s.Tell(session.Order{Do: "begin", Request: id, Quiet: r.Quiet, Apps: r.Apps}))
}

func sessionEnd(e env, args []string) error {
	id, err := parseID(newFlags(), args)
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	q, err := o.load()
	if err != nil {
		return err
	}
	r, err := q.Get(id)
	if err != nil {
		return err
	}
	if why, is := q.ownersDevice(r); is {
		fmt.Fprintf(e.stderr, "Pause after this: %s.\n", why)
	}
	s, err := session.Find(r.KeeperDevice())
	if err != nil {
		return err
	}
	run, _, err := s.Tell(session.Order{Do: "end", Request: id})
	var ended *session.Ended
	if errors.As(err, &ended) { // the run ended with it, and is spoiled
		if n := len(ended.Report.Runs); n > 0 && ended.Report.Runs[n-1].Request == id {
			return e.printRun(ended.Report.Runs[n-1], nil, nil)
		}
	}
	return e.printRun(run, nil, err)
}

func (e env) printRun(run *session.Run, _ *session.Report, err error) error {
	if err != nil {
		return err
	}
	if err := e.printJSON(run); err != nil {
		return err
	}
	if run.Spoiled {
		return exitError{code: exitSpoiled}
	}
	return nil
}

// sessionOf reads the arguments and finds the session of the device they name.
func sessionOf(args []string, positional ...string) (*session.State, []string, error) {
	pos, err := parse(newFlags(), args, append([]string{"the device"}, positional...)...)
	if err != nil {
		return nil, nil, err
	}
	s, err := findSession(pos[0])
	return s, pos, err
}

func findSession(device string) (*session.State, error) {
	if err := knownDevice(device); err != nil {
		return nil, err
	}
	s, err := session.Find(device)
	if err != nil || s.BackfillFor == 0 || s.Report != nil {
		return s, err
	}
	o, err := openQueue(env{os.Stdin, os.Stdout, os.Stderr})
	if err != nil {
		return nil, err
	}
	q, err := o.load()
	if err != nil {
		return nil, err
	}
	r, err := q.Get(s.Request)
	if err != nil {
		return nil, err
	}
	if r.State != request.Running || r.Run.BackfillFor != s.BackfillFor || !r.Run.LeaseUntil.Equal(s.LeaseUntil) {
		return nil, fmt.Errorf("backfill %d is no longer held", s.Request)
	}
	if q.backfillDue(r) {
		_, err = o.recheckBackfills()
		return nil, errors.Join(fmt.Errorf("backfill %d must stop for pair %d", s.Request, s.BackfillFor), err)
	}
	return s, nil
}

func sessionExec(_ env, args []string) error {
	if len(args) > 1 && args[1] == "--" {
		args = slices.Delete(slices.Clone(args), 1, 2)
	}
	if len(args) < 2 {
		return usageError("missing the device and the command: devq session exec tcl -- adb shell ls")
	}
	s, err := findSession(args[0])
	if err != nil {
		return err
	}
	if _, _, err := s.Tell(session.Order{Do: "status"}); err != nil {
		return err
	}
	set, unset, err := s.Environ(args[0])
	if err != nil {
		return err
	}
	for _, name := range unset {
		os.Unsetenv(name)
	}
	for _, v := range set {
		name, value, _ := strings.Cut(v, "=")
		os.Setenv(name, value)
	}
	program, rest, err := s.Program(args[1:])
	if err != nil {
		return err
	}
	// Keep control of this child so even a long script yields when the
	// holder detects input. Status is local and never probes the device.
	cmd := exec.Command(program, rest...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := proc.StartTied(cmd); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return exitError{code: exit.ExitCode()}
			}
			return err
		case <-tick.C:
			if _, _, err := s.Tell(session.Order{Do: "status"}); err != nil {
				if killErr := cmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
					return errors.Join(err, killErr)
				}
				<-done
				return err
			}
		}
	}
}

func sessionEnv(e env, args []string) error {
	flags := newFlags()
	usual := "sh"
	if runtime.GOOS == "windows" {
		usual = "powershell"
	}
	shell := flags.String("shell", usual, "")
	pos, err := parse(flags, args, "the device")
	if err != nil {
		return err
	}
	if *shell != "sh" && *shell != "powershell" {
		return usageError("--shell must be sh or powershell")
	}
	s, err := findSession(pos[0])
	if err != nil {
		return err
	}
	if _, _, err := s.Tell(session.Order{Do: "status"}); err != nil {
		return err
	}
	set, unset, err := s.Environ(pos[0])
	if err != nil {
		return err
	}
	for _, name := range unset {
		if *shell == "sh" {
			fmt.Fprintf(e.stdout, "unset %s\n", name)
		} else {
			fmt.Fprintf(e.stdout, "Remove-Item Env:%s\n", name)
		}
	}
	for _, v := range set {
		name, value, _ := strings.Cut(v, "=")
		if *shell == "sh" {
			if name == "PATH" && runtime.GOOS == "windows" {
				value = posixPath(value)
			}
			fmt.Fprintf(e.stdout, "export %s='%s'\n", name, strings.ReplaceAll(value, "'", `'\''`))
		} else {
			fmt.Fprintf(e.stdout, "$env:%s = '%s'\n", name, strings.ReplaceAll(value, "'", "''"))
		}
	}
	return nil
}

var driveLetter = regexp.MustCompile(`^([A-Za-z]):`)

// posixPath writes a Windows PATH the way Git Bash does.
func posixPath(path string) string {
	dirs := strings.Split(path, ";")
	for i, dir := range dirs {
		dir = driveLetter.ReplaceAllStringFunc(dir, func(d string) string { return "/" + strings.ToLower(d[:1]) })
		dirs[i] = strings.ReplaceAll(dir, `\`, "/")
	}
	return strings.Join(dirs, ":")
}

var settingName = regexp.MustCompile(`^[\w.:-]+$`)

func sessionSet(_ env, args []string) error {
	action := "set"
	if len(args) == 5 && args[4] == "--persist" {
		action = "persist"
		args = args[:4]
	}
	if len(args) != 4 { // not parse, since a value may be -1
		return usageError("needs the device, the namespace, the key and the value")
	}
	pos := args
	s, err := findSession(pos[0])
	if err != nil {
		return err
	}
	if !slices.Contains([]string{"system", "secure", "global"}, pos[1]) {
		return usageError("%q is not a namespace: use system, secure or global", pos[1])
	}
	if !settingName.MatchString(pos[2]) || pos[3] == "" || strings.ContainsAny(pos[3], "\r\n") {
		return usageError("this is not a setting and a value of one line")
	}
	_, _, err = s.Tell(session.Order{Do: action, Device: pos[0], Args: pos[1:]})
	return err
}

func sessionPair(e env, args []string) error {
	pos, err := parse(newFlags(), args, "the device", "its peer")
	if err != nil {
		return err
	}
	s, err := findSession(pos[0])
	if err != nil {
		return err
	}
	if len(s.Devices) != 2 || pos[0] == pos[1] || !slices.Contains(s.Devices, pos[1]) {
		return errors.New("open one keeper session holding both endpoints")
	}
	if _, _, err = s.Tell(session.Order{Do: "pair", Device: pos[0], Args: pos[1:]}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.stdout, "Verified dedicated pairing between %s and %s.\n", pos[0], pos[1])
	return err
}

func sessionClear(_ env, args []string) error {
	flags := newFlags()
	shared := flags.Bool("shared", false, "")
	var notify []string
	flags.Func("notify", "", func(id string) error {
		if err := t3.CheckThread(id); err != nil {
			return err
		}
		if !slices.Contains(notify, id) {
			notify = append(notify, id)
		}
		return nil
	})
	pos, err := parse(flags, args, "the device", "the package")
	if err != nil {
		return err
	}
	if *shared != (len(notify) > 0) {
		return usageError("shared cleanup requires --shared and --notify for each affected agent")
	}
	s, err := findSession(pos[0])
	if err != nil {
		return err
	}
	if !request.PackageName.MatchString(pos[1]) {
		return usageError("%q is not the name of an Android package", pos[1])
	}
	order := session.Order{Do: "clear", Device: pos[0], Args: pos[1:]}
	if *shared {
		order.Do = "can-clear"
		if _, _, err := s.Tell(order); err != nil {
			return err
		}
		settings, err := readWatchSettings()
		if err != nil {
			return err
		}
		if settings == nil {
			return errors.New("shared cleanup requires T3 settings to notify affected agents")
		}
		server := settings.server()
		if err := server.Check(); err != nil {
			return err
		}
		for _, thread := range notify {
			if err := server.Send(thread, fmt.Sprintf("The keeper plans to clear shared development data for %s on %s before testing.", pos[1], pos[0])); err != nil {
				return fmt.Errorf("shared cleanup stopped before deletion: %w", err)
			}
		}
		order.Do = "shared-clear"
	}
	_, _, err = s.Tell(order)
	return err
}

// sessionDid notes a change that the keeper is about to make by other means.
func sessionDid(_ env, args []string) error {
	flags := newFlags()
	undo := flags.String("undo", "", "")
	persist := flags.Bool("persist", false, "")
	pos, err := parse(flags, args, "the device", "what changes")
	if err != nil {
		return err
	}
	if strings.ContainsAny(*undo, "\r\n") {
		return usageError("--undo must be one line for the device's shell")
	}
	s, err := findSession(pos[0])
	if err != nil {
		return err
	}
	action := "did"
	if *persist {
		if *undo != "" {
			return usageError("--persist cannot have --undo")
		}
		action = "keep"
	}
	_, _, err = s.Tell(session.Order{Do: action, Device: pos[0], Args: []string{pos[1], *undo}})
	return err
}

func sessionStatus(e env, args []string) error {
	s, _, err := sessionOf(args)
	if err != nil {
		return err
	}
	_, _, err = s.Tell(session.Order{Do: "status"})
	var ended *session.Ended
	if err != nil && !errors.As(err, &ended) {
		return err
	}
	s.Token = "" // it opens the session's process to whoever reads this
	return errors.Join(e.printJSON(s), err)
}

func sessionClose(e env, args []string) error {
	pos, err := parse(newFlags(), args, "the device")
	if err != nil {
		return err
	}
	if err := knownDevice(pos[0]); err != nil {
		return err
	}
	s, err := session.Find(pos[0])
	if err != nil {
		return err
	}
	report, err := s.Close()
	if err != nil {
		return err
	}
	return e.printJSON(report)
}

// extendSession lets the open session of a renewed request live as long.
func extendSession(e env, r *request.Request) {
	s, err := session.Find(r.KeeperDevice())
	if errors.As(err, new(*session.None)) || err == nil && (s.Holder != r.Run.String() || s.Report != nil) {
		return // renewed without a session
	}
	if err == nil {
		_, _, err = s.Tell(session.Order{Do: "lease", Until: r.Run.LeaseUntil})
	}
	if err != nil {
		fmt.Fprintln(e.stderr, "warning: the session still ends with the old lease:", err)
	}
}
