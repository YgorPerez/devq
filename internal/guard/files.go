package guard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/proc"
	"github.com/YgorPerez/devq/internal/seam"
)

// The files of one adb folder. adb itself is always one whole working program:
// it changes by one rename over the old file, never by removing it first. The
// others are made complete before that rename.
const (
	realName   = "adb-devq-real" // the real program; its libraries are in this folder
	nextName   = "adb-devq-next" // the real program to be
	stagedName = "adb-devq-new"  // the guard to be
	oldName    = "adb-devq-old-" // files that were replaced while they ran
)

type files struct{ adb, real, next, staged string }

func filesOf(adb string) files {
	beside := func(name string) string { return filepath.Join(filepath.Dir(adb), name+filepath.Ext(adb)) }
	return files{adb, beside(realName), beside(nextName), beside(stagedName)}
}

type kind int

const (
	absent     kind = iota
	guard           // devq
	program         // anything else
	unreadable      // nobody knows, so nothing may take it for the real adb
)

func kindOf(path string) kind {
	var f *os.File
	err := patiently(func() (err error) { f, err = os.Open(path); return err })
	if errors.Is(err, fs.ErrNotExist) {
		return absent
	}
	if err != nil {
		return unreadable
	}
	defer f.Close()
	if info, err := buildinfo.Read(f); err == nil && (info.Path == "github.com/YgorPerez/devq/cmd/devq" || info.Path == "github.com/YgorPerez/device-queue/cmd/devq") {
		return guard
	}
	return program
}

var errUnreadable = errors.New("it cannot be read, so nothing was changed")

// program returns the real adb of this folder. When it is missing, it puts back
// the copy that install kept.
func (f files) program() (string, error) {
	if _, err := os.Stat(f.real); err == nil {
		return f.real, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if kindOf(f.adb) == program {
		return f.adb, nil // the guard was uninstalled since this call began
	}
	if err := f.restore(f.real); err != nil {
		return "", fmt.Errorf("the real adb, %s, is missing and there is no copy to put back. Install the platform-tools again: %w", f.real, err)
	}
	fmt.Fprintf(os.Stderr, "devq guard: the real adb, %s, was missing; put a copy back\n", f.real)
	return f.real, nil
}

// Real returns the program behind the adb at path, which may have a guard.
func Real(path string) (string, error) {
	if kindOf(path) != guard {
		return path, nil
	}
	return filesOf(path).program()
}

// backup is where the copy of the real program is kept.
func (f files) backup() (string, error) {
	dir, err := dirs.Settings()
	if err != nil {
		return "", err
	}
	key := f.adb
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(dir, fmt.Sprintf("guard-real-%x", sum[:8])), nil
}

func (f files) restore(to string) error {
	backup, err := f.backup()
	if err != nil {
		return err
	}
	return copyFile(backup, to, 0o755)
}

func copyFile(from, to string, mode os.FileMode) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return WriteFile(to, data, mode)
}

// answer is what the adb at path prints for "version", which asks no server and
// no device. An error means that it does not work.
func answer(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.WaitDelay = time.Second
	proc.Hide(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s does not work: %w", path, err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return "", fmt.Errorf("%s does not work: it does not say its version", path)
	}
	return string(out), nil
}

func works(path string) bool {
	_, err := answer(path)
	return err == nil
}

func same(a, b string) bool {
	x, errX := os.ReadFile(a)
	y, errY := os.ReadFile(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// step marks a change on disk that is complete. Tests set DEVQ_GUARD_STOP to n
// to end devq right after the nth one, as a crash would.
func step() {
	steps++
	if seam.Int("DEVQ_GUARD_STOP", 0) == steps {
		os.Exit(99)
	}
}

var steps int

// put moves the file over target in one step, also while target runs.
func put(file, target string) error { return replace(file, target, oldName) }

// replace is put with the start of the name that a replaced file keeps while it runs.
func replace(file, target, oldName string) error {
	if runtime.GOOS == "windows" {
		// Windows lets go of the name of a running program only when the program
		// has another name as well.
		// Without that second name the rename still works, unless the target runs:
		// then it fails and changes nothing.
		for i := range 100 {
			second := filepath.Join(filepath.Dir(target), oldName+strconv.Itoa(i)+filepath.Ext(target))
			if err := os.Link(target, second); !errors.Is(err, fs.ErrExist) {
				break
			}
		}
		step()
	}
	if err := patiently(func() error { return os.Rename(file, target) }); err != nil {
		return err
	}
	step()
	return nil
}

// clean removes what this or an earlier run left. Windows keeps a replaced file
// that still runs; it does no harm and goes at a later call.
func (f files) clean() {
	entries, err := os.ReadDir(filepath.Dir(f.adb))
	if err != nil {
		return // the folder is gone, or the next change in it will say why
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "adb-devq-") && e.Name() != filepath.Base(f.real) {
			os.Remove(filepath.Join(filepath.Dir(f.adb), e.Name()))
		}
	}
}
