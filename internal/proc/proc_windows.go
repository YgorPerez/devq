// Package proc starts other programs without showing a window.
package proc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/YgorPerez/devq/internal/seam"
)

const (
	createNoWindow     = 0x08000000
	createNewGroup     = 0x00000200
	createBreakaway    = 0x01000000
	errAccessDenied    = syscall.Errno(5)
	jobExtendedLimits  = 9
	jobSilentBreakaway = 0x00001000
	jobKillOnClose     = 0x00002000

	extendedStartupInfo = 0x00080000 // EXTENDED_STARTUPINFO_PRESENT
	attributeHandleList = 0x00020002 // PROC_THREAD_ATTRIBUTE_HANDLE_LIST
	attributeJobList    = 0x0002000D // PROC_THREAD_ATTRIBUTE_JOB_LIST, since Windows 10
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	createJobObject          = kernel32.NewProc("CreateJobObjectW")
	setInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	assignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	initAttributeList        = kernel32.NewProc("InitializeProcThreadAttributeList")
	updateAttribute          = kernel32.NewProc("UpdateProcThreadAttribute")
	deleteAttributeList      = kernel32.NewProc("DeleteProcThreadAttributeList")
)

// Hide keeps cmd from opening a console window. Call it before Start.
func Hide(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// StartTied starts cmd hidden. It ends when this process ends, however that is,
// unless this process is killed in the instant between the start and the tie:
// os/exec cannot start a program inside a job, as CreateTied does.
func StartTied(cmd *exec.Cmd) error {
	Hide(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	var tieErr error
	err := cmd.Process.WithHandle(func(h uintptr) { tieErr = tie(syscall.Handle(h)) })
	if err = errors.Join(err, tieErr); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return err
	}
	return nil
}

// StartDetached starts what make returns, hidden, so that it outlives this
// process and, where Windows allows it, the job this process runs in.
func StartDetached(make func() *exec.Cmd) (*exec.Cmd, error) {
	start := func(flags uint32) (*exec.Cmd, error) {
		cmd := make()
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow | createNewGroup | flags}
		return cmd, cmd.Start()
	}
	cmd, err := start(createBreakaway)
	if errors.Is(err, errAccessDenied) {
		return start(0)
	}
	return cmd, err
}

// Become runs the program with this process's streams and variables, and
// returns its exit code. The program ends when this process does.
func Become(program string, args []string) (int, error) {
	cmd := exec.Command(program, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := StartTied(cmd); err != nil {
		return 0, err
	}
	err := cmd.Wait()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return 0, err
	}
	return cmd.ProcessState.ExitCode(), nil
}

// jobLimits is JOBOBJECT_EXTENDED_LIMIT_INFORMATION.
type jobLimits struct {
	perProcessTime, perJobTime int64
	flags                      uint32
	minWorkingSet              uintptr
	maxWorkingSet              uintptr
	activeProcesses            uint32
	affinity                   uintptr
	priority, scheduling       uint32
	io                         [6]uint64
	memory                     [4]uintptr
}

// OutputTied runs the program hidden and returns what it prints. Its errors go to
// this process's stderr. Once it has ended, whoever still holds its output has
// this long to let go. The program is tied as by CreateTied.
func OutputTied(program string, args []string, delay time.Duration) (out []byte, untied, err error) {
	name, err := syscall.UTF16PtrFromString(program)
	if err != nil {
		return nil, nil, err
	}
	line := syscall.EscapeArg(program)
	for _, arg := range args {
		line += " " + syscall.EscapeArg(arg)
	}
	commandLine, err := syscall.UTF16PtrFromString(line)
	if err != nil {
		return nil, nil, err
	}
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		return nil, nil, err
	}
	defer stdin.Close()
	answer, stdout, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer answer.Close()
	defer stdout.Close()

	// The program gets copies of these handles and no other, so that a
	// server it starts cannot keep the caller's output open.
	var streams [3]syscall.Handle
	closeStreams := func() {
		for i, h := range streams {
			if h != 0 {
				syscall.CloseHandle(h)
			}
			streams[i] = 0
		}
	}
	defer closeStreams()
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return nil, nil, err
	}
	var given []syscall.Handle
	for i, f := range []*os.File{stdin, stdout, os.Stderr} {
		h := syscall.Handle(f.Fd())
		if h == 0 || h == syscall.InvalidHandle {
			continue // the caller gave no stderr, and a list with a 0 counts as empty
		}
		if err := syscall.DuplicateHandle(self, h, self, &streams[i], 0, true, syscall.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, nil, os.NewSyscallError("DuplicateHandle", err)
		}
		given = append(given, streams[i])
	}
	start := syscall.StartupInfo{
		Flags:      syscall.STARTF_USESTDHANDLES | syscall.STARTF_USESHOWWINDOW,
		ShowWindow: syscall.SW_HIDE,
		StdInput:   streams[0], StdOutput: streams[1], StdErr: streams[2],
	}
	start.Cb = uint32(unsafe.Sizeof(start))
	child, untied, err := CreateTied(name, commandLine, createNoWindow, &start, given)
	if err != nil {
		return nil, nil, &os.PathError{Op: "run", Path: program, Err: err}
	}
	defer syscall.CloseHandle(child.Process)
	syscall.CloseHandle(child.Thread)
	closeStreams()
	stdout.Close()

	read := make(chan error, 1)
	go func() {
		var err error
		out, err = io.ReadAll(answer)
		read <- err
	}()
	if _, err := syscall.WaitForSingleObject(child.Process, syscall.INFINITE); err != nil {
		return nil, untied, os.NewSyscallError("WaitForSingleObject", err)
	}
	select {
	case err = <-read:
	case <-time.After(delay):
		answer.Close() // ends the read, and what came until now is the answer
		<-read
	}
	if err != nil {
		return nil, untied, err
	}
	var code uint32
	if err := syscall.GetExitCodeProcess(child.Process, &code); err != nil {
		return nil, untied, os.NewSyscallError("GetExitCodeProcess", err)
	}
	if code != 0 {
		return nil, untied, fmt.Errorf("%s: exit code %d", program, code)
	}
	return out, untied, nil
}

// CreateTied is CreateProcess for a program that inherits these handles, or with
// none given all inheritable ones, and ends when this process does, however that
// is and at any moment: Windows creates it inside the job.
//
// Where Windows refuses that, as before Windows 10, the program is started first
// and tied afterwards. If that is refused too, it runs all the same and untied
// says why.
func CreateTied(program, commandLine *uint16, flags uint32, start *syscall.StartupInfo, handles []syscall.Handle) (child syscall.ProcessInformation, untied, err error) {
	if child, err = createInJob(program, commandLine, flags, start, handles); err == nil {
		return child, nil, nil
	}
	// This also says what is wrong when the program itself cannot start.
	if child, err = create(program, commandLine, flags, start, nil, handles); err != nil {
		return child, nil, err
	}
	return child, tie(child.Process), nil
}

func createInJob(program, commandLine *uint16, flags uint32, start *syscall.StartupInfo, handles []syscall.Handle) (child syscall.ProcessInformation, err error) {
	if seam.Get("DEVQ_REFUSE_JOBS") == "at-start" {
		return child, errAccessDenied
	}
	job, err := newJob()
	if err != nil {
		return child, err
	}
	if child, err = create(program, commandLine, flags, start, []syscall.Handle{job}, handles); err != nil {
		syscall.CloseHandle(job)
	}
	return child, err
}

// create is CreateProcess with the lists of the jobs that the program starts in
// and of the only handles that it inherits. An empty list says nothing.
func create(program, commandLine *uint16, flags uint32, start *syscall.StartupInfo, jobs, handles []syscall.Handle) (child syscall.ProcessInformation, err error) {
	if len(jobs)+len(handles) == 0 {
		err = syscall.CreateProcess(program, commandLine, nil, nil, true, flags, nil, nil, start, &child)
		return child, err
	}
	const most = 2
	var size uintptr
	initAttributeList.Call(0, most, 0, uintptr(unsafe.Pointer(&size))) // fails, and says the size
	if size == 0 {
		return child, errors.New("Windows has no list of process attributes")
	}
	list := make([]uintptr, (size+unsafe.Sizeof(size)-1)/unsafe.Sizeof(size))
	if ok, _, err := initAttributeList.Call(uintptr(unsafe.Pointer(&list[0])), most, 0, uintptr(unsafe.Pointer(&size))); ok == 0 {
		return child, err
	}
	defer deleteAttributeList.Call(uintptr(unsafe.Pointer(&list[0])))
	// The attribute list holds the addresses of these, which Go does not see.
	var pinned runtime.Pinner
	defer pinned.Unpin()
	for attribute, values := range map[uintptr][]syscall.Handle{attributeJobList: jobs, attributeHandleList: handles} {
		if len(values) == 0 {
			continue
		}
		pinned.Pin(&values[0])
		if ok, _, err := updateAttribute.Call(uintptr(unsafe.Pointer(&list[0])), 0, attribute, uintptr(unsafe.Pointer(&values[0])), uintptr(len(values))*unsafe.Sizeof(values[0]), 0, 0); ok == 0 {
			return child, err
		}
	}
	extended := struct { // STARTUPINFOEXW
		syscall.StartupInfo
		attributes *uintptr
	}{*start, &list[0]}
	extended.Cb = uint32(unsafe.Sizeof(extended))
	err = syscall.CreateProcess(program, commandLine, nil, nil, true, flags|extendedStartupInfo, nil, nil, &extended.StartupInfo, &child)
	return child, err
}

// newJob returns a job whose processes end when this process does, which closes
// it. What they start themselves is not in it: the adb server outlives the call
// that started it.
func newJob() (syscall.Handle, error) {
	if seam.Get("DEVQ_REFUSE_JOBS") == "all" {
		return 0, errAccessDenied
	}
	job, _, err := createJobObject.Call(0, 0)
	if job == 0 {
		return 0, err
	}
	limits := jobLimits{flags: jobKillOnClose | jobSilentBreakaway}
	if ok, _, err := setInformationJobObject.Call(job, jobExtendedLimits, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits)); ok == 0 {
		syscall.CloseHandle(syscall.Handle(job))
		return 0, err
	}
	return syscall.Handle(job), nil
}

// tie puts a process that already runs into a job of its own.
func tie(process syscall.Handle) error {
	job, err := newJob()
	if err != nil {
		return err
	}
	if ok, _, err := assignProcessToJobObject.Call(uintptr(job), uintptr(process)); ok == 0 {
		syscall.CloseHandle(job)
		return err
	}
	return nil
}
