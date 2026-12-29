package proc

import (
	"encoding/binary"
	"fmt"
	"syscall"
	"unsafe"
)

var (
	getExtendedTCPTable    = syscall.NewLazyDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")
	queryFullProcessImage  = kernel32.NewProc("QueryFullProcessImageNameW")
	queryLimited           = uint32(0x1000)
	ownerPIDListener       = uintptr(3)
	errInsufficientBuffer  = uintptr(122)
	bytesPerRow, firstPart = 24, 4
)

// Listener returns the process that listens on this port of 127.0.0.1, or on all
// addresses, and the file of its program. The PID is 0 when there is none.
func Listener(port int) (pid int, program string, err error) {
	size := uint32(16 << 10)
	var table []byte
	for range 5 {
		table = make([]byte, size)
		code, _, _ := getExtendedTCPTable.Call(uintptr(unsafe.Pointer(&table[0])), uintptr(unsafe.Pointer(&size)), 0, syscall.AF_INET, ownerPIDListener, 0)
		if code == 0 {
			break
		}
		if table = nil; code != errInsufficientBuffer {
			return 0, "", fmt.Errorf("cannot see who listens on the port %d: %w", port, syscall.Errno(code))
		}
	}
	if table == nil {
		return 0, "", fmt.Errorf("cannot see who listens on the port %d: the list keeps growing", port)
	}
	// Each row: state, local address, local port, remote address, remote port, PID.
	for i := range int(binary.LittleEndian.Uint32(table)) {
		row := table[firstPart+i*bytesPerRow:]
		if address := row[4:8]; int(binary.BigEndian.Uint16(row[8:])) != port || address[0] != 127 && binary.LittleEndian.Uint32(address) != 0 {
			continue
		}
		pid = int(binary.LittleEndian.Uint32(row[20:]))
		program, err = programOf(pid)
		return pid, program, err
	}
	return 0, "", nil
}

func programOf(pid int) (string, error) {
	h, err := syscall.OpenProcess(queryLimited, false, uint32(pid))
	if err != nil {
		return "", fmt.Errorf("cannot see which program the process %d is: %w", pid, err)
	}
	defer syscall.CloseHandle(h)
	name := make([]uint16, 32<<10)
	size := uint32(len(name))
	if ok, _, err := queryFullProcessImage.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&size))); ok == 0 {
		return "", fmt.Errorf("cannot see which program the process %d is: %w", pid, err)
	}
	return syscall.UTF16ToString(name[:size]), nil
}
