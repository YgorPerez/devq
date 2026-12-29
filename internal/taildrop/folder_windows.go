package taildrop

import (
	"fmt"
	"syscall"
	"unsafe"
)

// The Tailscale app empties the service's inbox by itself.
const defaultSocket = ""

var (
	getKnownFolderPath = syscall.NewLazyDLL("shell32.dll").NewProc("SHGetKnownFolderPath")
	taskMemFree        = syscall.NewLazyDLL("ole32.dll").NewProc("CoTaskMemFree")

	downloadsID = syscall.GUID{Data1: 0x374DE290, Data2: 0x123F, Data3: 0x4565,
		Data4: [8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B}}
)

// downloads asks Windows, because the user can move the folder.
func downloads() (string, error) {
	var path *uint16
	code, _, _ := getKnownFolderPath.Call(uintptr(unsafe.Pointer(&downloadsID)), 0, 0, uintptr(unsafe.Pointer(&path)))
	defer taskMemFree.Call(uintptr(unsafe.Pointer(path)))
	if code != 0 {
		return "", fmt.Errorf("SHGetKnownFolderPath answered %#x", code)
	}
	return syscall.UTF16ToString(unsafe.Slice(path, 1<<15)[:length(path)]), nil
}

func length(s *uint16) int {
	n := 0
	for p := s; *p != 0; p = (*uint16)(unsafe.Add(unsafe.Pointer(p), 2)) {
		n++
	}
	return n
}
