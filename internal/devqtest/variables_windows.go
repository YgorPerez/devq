package devqtest

import (
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	advapi32  = syscall.NewLazyDLL("advapi32.dll")
	createKey = advapi32.NewProc("RegCreateKeyExW")
	deleteKey = advapi32.NewProc("RegDeleteKeyW")
	setValue  = advapi32.NewProc("RegSetValueExW")
)

// userVariables makes a registry key in place of the one that holds the user's
// real variables. Windows forgets it when the user signs out, if not before.
func (m *Machine) userVariables() string {
	t := m.w.T
	t.Helper()
	key := `Software\devq-test-` + filepath.Base(filepath.Dir(m.w.dir)) + "-" + filepath.Base(m.w.dir) + "-" + m.Name
	const volatile = 1
	h := m.openVariables(key, volatile)
	syscall.RegCloseKey(h)
	t.Cleanup(func() {
		name, _ := syscall.UTF16PtrFromString(key)
		if code, _, _ := deleteKey.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(unsafe.Pointer(name))); code != 0 {
			t.Errorf("delete the test's registry key: %v", syscall.Errno(code))
		}
	})
	return key
}

func (m *Machine) openVariables(key string, options uintptr) syscall.Handle {
	m.w.T.Helper()
	name, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		m.w.T.Fatal(err)
	}
	var h syscall.Handle
	code, _, _ := createKey.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(unsafe.Pointer(name)), 0, 0, options, syscall.KEY_READ|syscall.KEY_WRITE, 0, uintptr(unsafe.Pointer(&h)), 0)
	if code != 0 {
		m.w.T.Fatal(syscall.Errno(code))
	}
	return h
}

func (m *Machine) variablesKey() string {
	for _, v := range m.Env {
		if len(v) > 13 && v[:13] == "DEVQ_ENV_KEY=" {
			return v[13:]
		}
	}
	m.w.T.Fatal("the machine is not Installable")
	return ""
}

// SetUserPath gives the user a PATH in the registry, of this kind.
func (m *Machine) SetUserPath(text string, kind uint32) {
	m.w.T.Helper()
	h := m.openVariables(m.variablesKey(), 1)
	defer syscall.RegCloseKey(h)
	name, _ := syscall.UTF16PtrFromString("Path")
	data, err := syscall.UTF16FromString(text)
	if err != nil {
		m.w.T.Fatal(err)
	}
	if code, _, _ := setValue.Call(uintptr(h), uintptr(unsafe.Pointer(name)), 0, uintptr(kind), uintptr(unsafe.Pointer(&data[0])), uintptr(2*len(data))); code != 0 {
		m.w.T.Fatal(syscall.Errno(code))
	}
}

// UserPath is the user's PATH in the registry and its kind.
func (m *Machine) UserPath() (string, uint32) {
	m.w.T.Helper()
	h := m.openVariables(m.variablesKey(), 1)
	defer syscall.RegCloseKey(h)
	name, _ := syscall.UTF16PtrFromString("Path")
	data := make([]uint16, 32<<10)
	size, kind := uint32(2*len(data)), uint32(0)
	if err := syscall.RegQueryValueEx(h, name, nil, &kind, (*byte)(unsafe.Pointer(&data[0])), &size); err != nil {
		m.w.T.Fatal(err)
	}
	return syscall.UTF16ToString(data), kind
}
