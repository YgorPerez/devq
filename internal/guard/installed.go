package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/YgorPerez/devq/internal/dirs"
)

const installedFile = "install.json"

// Installed is what devq install did on this machine.
type Installed struct {
	Role    string `json:"role"`
	Machine string `json:"machine"` // its name on the tailnet
	Program string `json:"program"` // the installed devq
	// OnPath is the folder that install added to the user's PATH, or nothing.
	OnPath string `json:"on_path,omitempty"`
	// Replaces is a devq in another folder that goes once this one is set up.
	Replaces string `json:"replaces,omitempty"`
}

// ReadInstalled returns nil on a machine where devq was not installed.
func ReadInstalled() (*Installed, error) {
	var i Installed
	if err := readState(installedFile, &i); err != nil {
		return nil, err
	}
	if i.Program == "" {
		return nil, nil
	}
	return &i, nil
}

// Save keeps what was installed. Nil forgets it.
func (i *Installed) Save() error {
	dir, err := dirs.Settings()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, installedFile)
	if i == nil {
		if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(i, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(path, append(data, '\n'), 0o600)
}

// Devq is how this process's caller can start devq: by its name when their PATH
// has it, otherwise with the full path of the installed one.
func Devq() string {
	i, err := ReadInstalled()
	if err != nil || i == nil || sameFile(lookPath("devq"), i.Program) {
		return "devq"
	}
	return i.Command()
}

// Command starts the installed devq from any folder, whatever PATH holds.
func (i *Installed) Command() string { return shellPath(i.Program) }

func lookPath(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func sameFile(a, b string) bool {
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}

// shellPath writes a program's path so that a shell can run it. Git Bash would
// eat the backslashes of a Windows path, and PowerShell takes forward ones too.
func shellPath(path string) string {
	if runtime.GOOS == "windows" {
		path = filepath.ToSlash(path)
		if strings.ContainsAny(path, " '&()$`;,") {
			return `"` + path + `"` // PowerShell wants & before it
		}
		return path
	}
	if strings.ContainsAny(path, " \t'\"\\$`&|;<>()*?[]#~!{}") {
		return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	}
	return path
}

const oldProgram = "devq-old-" // files of devq that were replaced while they ran

// PutProgram copies this program to target in one step, also while the old one
// runs, which goes on undisturbed. It says whether anything changed.
func PutProgram(target string) (changed bool, err error) {
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	CleanProgram(target)
	if sameFile(self, target) || same(self, target) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false, err
	}
	switch kindOf(target) {
	case program:
		return false, errors.New(target + " is another program; choose a folder with --bin")
	case unreadable:
		return false, errors.New(target + " cannot be read, so it may be another program; choose a folder with --bin")
	}
	staged := filepath.Join(filepath.Dir(target), oldProgram+"new"+filepath.Ext(target))
	defer os.Remove(staged)
	if err := copyFile(self, staged, 0o755); err != nil {
		return false, err
	}
	return true, replace(staged, target, oldProgram)
}

// RemoveProgram removes the installed program. Windows deletes no program that
// runs, so that one moves to the folder for temporary files, and to is its path.
func RemoveProgram(target string) (to string, err error) {
	if kindOf(target) != guard {
		return "", nil
	}
	err = os.Remove(target)
	if err != nil && runtime.GOOS == "windows" {
		to = filepath.Join(os.TempDir(), fmt.Sprintf("devq-removed-%d%s", os.Getpid(), filepath.Ext(target)))
		err = os.Rename(target, to)
	}
	CleanProgram(target)
	return to, err
}

// CleanProgram deletes the replaced programs beside target that no longer run.
func CleanProgram(target string) {
	old, _ := filepath.Glob(filepath.Join(filepath.Dir(target), oldProgram+"*"))
	for _, path := range old {
		os.Remove(path)
	}
}
