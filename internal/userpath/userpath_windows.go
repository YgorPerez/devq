// Package userpath puts a folder on the user's PATH where a program can do so.
package userpath

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"github.com/YgorPerez/devq/internal/seam"
)

var setValue = syscall.NewLazyDLL("advapi32.dll").NewProc("RegSetValueExW")

// key is where Windows keeps the user's variables. Tests replace it.
func key() string {
	if key := seam.Get("DEVQ_ENV_KEY"); key != "" {
		return key
	}
	return "Environment"
}

type value struct {
	text string
	kind uint32 // whether %NAME% in it stands for a variable
}

func open(access uint32, f func(syscall.Handle) error) error {
	name, err := syscall.UTF16PtrFromString(key())
	if err != nil {
		return err
	}
	var h syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, name, 0, access, &h); err != nil {
		return &os.PathError{Op: "open", Path: `HKCU\` + key(), Err: err}
	}
	defer syscall.RegCloseKey(h)
	return f(h)
}

func read() (v value, err error) {
	v.kind = syscall.REG_EXPAND_SZ
	name, _ := syscall.UTF16PtrFromString("Path")
	return v, open(syscall.KEY_READ, func(h syscall.Handle) error {
		for size := uint32(4096); ; {
			data := make([]uint16, size/2+1)
			n := size
			var kind uint32
			err := syscall.RegQueryValueEx(h, name, nil, &kind, (*byte)(unsafe.Pointer(&data[0])), &n)
			switch {
			case errors.Is(err, syscall.ERROR_FILE_NOT_FOUND):
				return nil
			case errors.Is(err, syscall.ERROR_MORE_DATA):
				size = n
				continue
			case err != nil:
				return err
			case kind != syscall.REG_SZ && kind != syscall.REG_EXPAND_SZ:
				return errors.New("the user's PATH in the registry is no text")
			}
			v = value{syscall.UTF16ToString(data[:n/2]), kind}
			return nil
		}
	})
}

func (v value) write() error {
	name, _ := syscall.UTF16PtrFromString("Path")
	data, err := syscall.UTF16FromString(v.text)
	if err != nil {
		return err
	}
	return open(syscall.KEY_WRITE, func(h syscall.Handle) error {
		code, _, _ := setValue.Call(uintptr(h), uintptr(unsafe.Pointer(name)), 0, uintptr(v.kind), uintptr(unsafe.Pointer(&data[0])), uintptr(2*len(data)))
		if code != 0 {
			return syscall.Errno(code)
		}
		return nil
	})
}

var variable = regexp.MustCompile(`%[^%;]+%`)

func names(entry, folder string) bool {
	entry = variable.ReplaceAllStringFunc(strings.Trim(strings.TrimSpace(entry), `"`), func(v string) string { return os.Getenv(strings.Trim(v, "%")) })
	return entry != "" && strings.EqualFold(filepath.Clean(entry), filepath.Clean(folder))
}

func (v value) has(folder string) bool {
	return slices.ContainsFunc(strings.Split(v.text, ";"), func(e string) bool { return names(e, folder) })
}

// Has says whether the folder is on the PATH the user's programs start with,
// where that can be known.
func Has(folder string) (has, known bool, err error) {
	v, err := read()
	return v.has(folder), true, err
}

// Add puts the folder at the end of the user's PATH unless it is there. Programs
// that run already do not see it.
func Add(folder string) (added bool, err error) {
	v, err := read()
	if err != nil || v.has(folder) {
		return false, err
	}
	if v.text != "" && !strings.HasSuffix(v.text, ";") {
		v.text += ";"
	}
	v.text += folder
	return true, v.write()
}

// Remove takes the folder off the user's PATH and leaves the rest as it is.
func Remove(folder string) error {
	v, err := read()
	if err != nil || !v.has(folder) {
		return err
	}
	v.text = strings.Join(slices.DeleteFunc(strings.Split(v.text, ";"), func(e string) bool { return names(e, folder) }), ";")
	return v.write()
}
