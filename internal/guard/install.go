package guard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/filelock"
)

// Install puts the guard in front of the adb at path, or repairs it, and says
// what it did. It is safe to repeat, and to stop at any point: adb works all
// the time.
func Install(path string) (did string, err error) {
	path, err = resolve(path)
	if err != nil {
		return "", err
	}
	if name := strings.ToLower(filepath.Base(path)); strings.TrimSuffix(name, ".exe") != "adb" {
		return "", fmt.Errorf("%s is not called adb", path)
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	err = locked(func() error {
		did, err = filesOf(path).install(self)
		return err
	})
	return did, err
}

// Heal puts the guard back in front of each adb that was given one and lost it,
// as after an SDK update, with the adb found there as the real program. It says
// what it did. A look that finds nothing to do only opens the files, so it can
// be repeated all the time.
func Heal() (did []string, err error) {
	known, err := Known()
	if err != nil {
		return nil, err
	}
	var failed []error
	for _, path := range known {
		if !filesOf(path).lost() {
			continue
		}
		err := locked(func() error {
			known, err := Known()
			if err != nil {
				return err
			}
			f := filesOf(path)
			if !slices.Contains(known, path) || !f.lost() {
				return nil // somebody else was at work on it
			}
			if kindOf(f.adb) == program {
				// Perhaps the update still writes it. Install would put the old one back.
				if _, err := answer(f.adb); err != nil {
					return err
				}
			}
			self, err := os.Executable()
			if err != nil {
				return err
			}
			if i, err := ReadInstalled(); err == nil && i != nil && kindOf(i.Program) == guard {
				self = i.Program
			}
			what, err := f.install(self)
			if err == nil {
				did = append(did, fmt.Sprintf("%s had lost its guard, as after an SDK update; the guard is back (%s)", path, what))
			}
			return err
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("%s has no guard: %w", path, err))
		}
	}
	return did, errors.Join(failed...)
}

// lost says that the guard or the real program is not where it belongs. It is
// not lost when both are gone: then there is no adb to guard.
func (f files) lost() bool {
	switch kindOf(f.adb) {
	case absent:
		return kindOf(f.real) != absent
	case guard:
		_, err := os.Stat(f.real)
		return errors.Is(err, fs.ErrNotExist)
	}
	return true
}

func (f files) install(self string) (did string, err error) {
	f.clean()
	defer f.clean()
	before := kindOf(f.adb)
	if before == unreadable || kindOf(f.real) == unreadable {
		return "", errUnreadable
	}
	if before == absent && kindOf(f.real) == absent {
		return "", fmt.Errorf("there is no adb at %s", f.adb)
	}
	// Known first, so that repair finds a file whose install was interrupted.
	if err := change(filesFile, func(all map[string]struct{}) { all[f.adb] = struct{}{} }); err != nil {
		return "", err
	}
	step()

	did = "guarded"
	var adbErr error
	if before == program {
		_, adbErr = answer(f.adb)
	}
	switch {
	case before == program && adbErr == nil:
		if !same(f.adb, f.real) {
			if kindOf(f.real) == program {
				did = "guarded again, with the other adb found there"
			}
			// A second name for the same file, or a copy where that is impossible.
			if os.Link(f.adb, f.next) != nil {
				if err := copyFile(f.adb, f.next, 0o755); err != nil {
					return "", err
				}
			}
			step()
			if err := put(f.next, f.real); err != nil {
				return "", err
			}
		}
	default:
		missing := kindOf(f.real) != program
		if err := f.wantReal(); err != nil {
			return "", errors.Join(adbErr, err)
		}
		switch {
		case before == guard && same(self, f.adb) && !missing:
			did = "already guarded"
		case missing:
			did = "guarded again, with the kept copy of the real adb"
		}
	}

	backup, err := f.backup()
	if err != nil {
		return "", err
	}
	if !same(f.real, backup) {
		if err := copyFile(f.real, backup, 0o600); err != nil {
			return "", fmt.Errorf("keep a copy of the real adb: %w", err)
		}
		step()
	}

	if same(self, f.adb) {
		return did, nil
	}
	if err := copyFile(self, f.staged, 0o755); err != nil {
		return "", err
	}
	step()
	// The guard takes over only after it has run the real program from here. The
	// answer holds the program's path, so it is compared with the moved one's.
	version, err := answer(f.real)
	if err != nil {
		return "", err
	}
	if got, err := answer(f.staged); err != nil {
		return "", fmt.Errorf("the guard was not put in place: %w", err)
	} else if got != version {
		return "", fmt.Errorf("the guard was not put in place: through it, adb answers %q instead of %q", got, version)
	}
	if before == program && adbErr == nil && !same(f.adb, f.real) {
		return "", fmt.Errorf("%s changed in the meantime; try again", f.adb)
	}
	return did, put(f.staged, f.adb)
}

// wantReal makes sure that the real program is in place and works, from the
// kept copy if it has to.
func (f files) wantReal() error {
	if kindOf(f.real) == program && works(f.real) {
		return nil
	}
	if err := f.restore(f.next); err != nil {
		return fmt.Errorf("no working adb is left in %s: %w", filepath.Dir(f.adb), err)
	}
	step()
	if _, err := answer(f.next); err != nil {
		return fmt.Errorf("the kept copy of the real adb: %w", err)
	}
	return put(f.next, f.real)
}

// Uninstall puts the real adb back under its name. Like Install, it is safe to
// repeat and to stop at any point.
func Uninstall(path string) (did string, err error) {
	path, err = resolve(path)
	if err != nil {
		return "", err
	}
	err = locked(func() error {
		did, err = filesOf(path).uninstall()
		return err
	})
	return did, err
}

func (f files) uninstall() (did string, err error) {
	if kindOf(f.adb) == unreadable || kindOf(f.real) == unreadable {
		return "", errUnreadable
	}
	f.clean()
	did = "the original adb is back"
	switch before := kindOf(f.adb); {
	case before == absent && kindOf(f.real) == absent:
		did = "is gone; forgotten"
	case before == program && works(f.adb):
		if kindOf(f.real) == absent {
			did = "has no guard"
		}
		if err := os.Remove(f.real); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("adb is the original, but an older one is left; if its server runs, use adb kill-server and repeat: %w", err)
		}
		step()
	default:
		if err := f.wantReal(); err != nil {
			return "", err
		}
		if err := put(f.real, f.adb); err != nil {
			return "", err
		}
	}
	backup, err := f.backup()
	if err != nil {
		return "", err
	}
	if err := os.Remove(backup); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	step()
	f.clean()
	step()
	// Forgotten last, so that an interrupted call can be repeated.
	if err := change(filesFile, func(all map[string]struct{}) { delete(all, f.adb) }); err != nil {
		return "", err
	}
	step()
	return did, nil
}

func locked(f func() error) error {
	dir, err := dirs.Settings()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return filelock.Do(filepath.Join(dir, "guard.lock"), f)
}

// resolve gives the one path of the file, whatever link leads to it.
func resolve(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return path, nil
}

// Known returns the files that were given a guard.
func Known() ([]string, error) {
	all := map[string]struct{}{}
	if err := readState(filesFile, &all); err != nil {
		return nil, err
	}
	var paths []string
	for path := range all {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths, nil
}

// Found returns the adb files on PATH and in the usual SDK folders.
func Found() []string {
	name := "adb"
	if runtime.GOOS == "windows" {
		name = "adb.exe"
	}
	dirs := filepath.SplitList(os.Getenv("PATH"))
	sdks := []string{os.Getenv("ANDROID_HOME"), os.Getenv("ANDROID_SDK_ROOT")}
	if runtime.GOOS == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			sdks = append(sdks, filepath.Join(local, "Android", "Sdk"))
		}
	} else if user, err := os.UserHomeDir(); err == nil {
		sdks = append(sdks, filepath.Join(user, "Android", "Sdk"))
	}
	for _, sdk := range sdks {
		if sdk != "" {
			dirs = append(dirs, filepath.Join(sdk, "platform-tools"))
		}
	}
	var found []string
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		path, err := resolve(filepath.Join(dir, name))
		if err != nil || slices.Contains(found, path) {
			continue
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			found = append(found, path)
		}
	}
	return found
}

// State is how things stand with one adb file.
type State struct {
	Path string
	Text string
	// Bad means that kept devices are not guarded there, or that adb is broken.
	Bad bool
	// Old means that the guard is another version of devq.
	Old bool
	// Gone means that the folder no longer exists.
	Gone bool
}

// Look tells the state of the file. Known says that it was given a guard.
func Look(path string, known bool) State {
	f := filesOf(path)
	s := State{Path: path}
	if _, err := os.Stat(filepath.Dir(path)); errors.Is(err, fs.ErrNotExist) {
		s.Text, s.Gone = "gone, with its folder", true
		return s
	}
	self, _ := os.Executable()
	switch now, real := kindOf(f.adb), kindOf(f.real); {
	case now == unreadable || real == unreadable:
		s.Text, s.Bad = "UNKNOWN, the adb files in the folder cannot be read", true
	case now == guard && real == program && same(self, f.adb):
		s.Text = "guarded"
	case now == guard && real == program:
		s.Text, s.Old = "guarded, by another version of devq: devq guard repair", true
	case now == guard:
		s.Text, s.Bad = "BROKEN, the real adb is missing: devq guard repair", true
	case now == absent && real == absent:
		s.Text, s.Bad = "MISSING, there is no adb in the folder", true
	case now == absent:
		s.Text, s.Bad = "MISSING, but the real adb is there: devq guard repair", true
	case known:
		s.Text, s.Bad = "NOT GUARDED, the original adb is back, as after an SDK update: devq guard repair", true
	default:
		s.Text, s.Bad = "NOT GUARDED: devq guard install \""+path+"\"", true
	}
	return s
}

// Lifted returns the devices whose guard is off now, by name.
func Lifted(names []string) ([]string, error) {
	var lines []string
	for _, name := range names {
		until, err := liftedUntil(name)
		if err != nil {
			return nil, err
		}
		if !until.IsZero() {
			lines = append(lines, fmt.Sprintf("%s: the guard is off until %s", name, until.Format("2006-01-02 15:04 MST")))
		}
	}
	return lines, nil
}
