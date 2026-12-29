package test

import (
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The guard asks nothing for "help", so its only child is the real program. The
// fake adb goes by the second word and stays.
var staysAtOnce = []string{"help", "logcat"}

// Without a serial the guard asks for the list of devices first.
var asksFirst = []string{"shell"}

// A caller that gives up on adb kills the guard at any moment. The real program
// then ends too and lets go of the caller's output. The delicate moment is right
// after its start, so the kills are spread closely around that.
func TestKillingTheGuardAtAnyMomentLeavesNothing(t *testing.T) {
	t.Parallel()
	killAtAnyMoment(t, guarded(t), staysAtOnce)
}

// The same holds while the guard waits for the answer to a question of its own.
func TestKillingTheGuardDuringAQuestionLeavesNothing(t *testing.T) {
	t.Parallel()
	killAtAnyMoment(t, guarded(t).with("FAKE_ADB_SILENT=1"), asksFirst)
}

func killAtAnyMoment(t *testing.T, p *phone, args []string) {
	t.Helper()
	const callers, kills = 4, 60
	took := make([]time.Duration, 0, 9)
	for range cap(took) {
		took = append(took, startOfChild(t, p, args))
	}
	slices.Sort(took)
	usual := took[len(took)/2]
	var all sync.WaitGroup
	for caller := range callers {
		all.Go(func() {
			for i := range kills {
				if t.Failed() {
					return
				}
				// From 0.7 to 1.7 times the usual, as the callers slow each other.
				part := float64(i*callers+caller) / (callers * kills)
				killGuard(t, p, args, time.Duration((0.7+part)*float64(usual)))
			}
		})
	}
	all.Wait()
}

// startOfChild returns how long after its own start a guard starts the real program.
func startOfChild(t *testing.T, p *phone, args []string) time.Duration {
	t.Helper()
	c := p.Command(p.adb, args...)
	c.Start()
	defer c.Cmd.Wait()
	defer c.Cmd.Process.Kill()
	for start := time.Now(); time.Since(start) < 20*time.Second; time.Sleep(time.Millisecond) {
		if children := childrenOf(t, uint32(c.Cmd.Process.Pid)); len(children) > 0 {
			defer end(children[0]) // the guard may leave it, and it holds the output
			return created(t, children[0]).Sub(created(t, uint32(c.Cmd.Process.Pid)))
		}
	}
	t.Fatal("the guard started nothing")
	return 0
}

func created(t *testing.T, pid uint32) time.Time {
	t.Helper()
	const queryLimited = 0x1000
	h, err := syscall.OpenProcess(queryLimited, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(h)
	var start, end, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &start, &end, &kernel, &user); err != nil {
		t.Fatal(err)
	}
	return time.Unix(0, start.Nanoseconds())
}

// killGuard kills a guard that long after its start.
func killGuard(t *testing.T, p *phone, args []string, after time.Duration) {
	c := p.Command(p.adb, args...)
	c.Cmd.Stdout = nil
	out, err := c.Cmd.StdoutPipe()
	if err != nil {
		t.Error(err)
		return
	}
	c.Cmd.Stderr = c.Cmd.Stdout
	start := time.Now()
	if err := c.Cmd.Start(); err != nil {
		t.Error(err)
		return
	}
	guard := uint32(c.Cmd.Process.Pid)
	for time.Since(start) < after { // a sleep is too coarse
	}
	if err := c.Cmd.Process.Kill(); err != nil {
		t.Error(err)
	}
	ended := make(chan struct{})
	go func() { io.Copy(io.Discard, out); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Errorf("the output is still open 5s after the guard was killed, %v after its start", after)
	}
	// The guard is not waited for until here, so nobody else can get its number.
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		left := childrenOf(t, guard)
		if len(left) == 0 {
			break
		}
		if time.Since(start) > 5*time.Second {
			t.Errorf("the real program outlived the guard, killed %v after its start", after)
			for _, pid := range left {
				end(pid)
			}
			break
		}
	}
	<-ended
	c.Cmd.Wait()
}

func end(pid uint32) {
	if p, err := os.FindProcess(int(pid)); err == nil {
		p.Kill()
		p.Release()
	}
}

// childrenOf returns the real programs that this guard started.
func childrenOf(t *testing.T, guard uint32) (children []uint32) {
	all, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Error(err)
		return nil
	}
	defer syscall.CloseHandle(all)
	var one syscall.ProcessEntry32
	one.Size = uint32(unsafe.Sizeof(one))
	for err := syscall.Process32First(all, &one); err == nil; err = syscall.Process32Next(all, &one) {
		if one.ParentProcessID == guard && syscall.UTF16ToString(one.ExeFile[:]) == "adb-devq-real.exe" {
			children = append(children, one.ProcessID)
		}
	}
	return children
}

// Where Windows does not start a program inside a job, the guard ties it right
// afterwards. Where it allows no job at all, the guard says what is missing.
// adb works in both cases.
func TestAdbWorksWhereJobsAreRefused(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	const warning = "if this adb is killed, the program it runs may stay: "
	for refused, warns := range map[string]bool{"at-start": false, "all": true} {
		q := p.with("DEVQ_REFUSE_JOBS=" + refused)
		c := q.Command(p.adb, "shell", "exit", "7")
		c.Cmd.Stdin = strings.NewReader("input")
		c.Start()
		if r := c.Wait(); r.Code != 7 || r.Stdout != "input" || strings.Contains(r.Stderr, warning) != warns {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", refused, r.Code, r.Stdout, r.Stderr)
		}
	}
	// Long after the start there is no gap left.
	late := p.with("DEVQ_REFUSE_JOBS=at-start", "FAKE_ADB_SILENT=1")
	killGuard(t, late, staysAtOnce, time.Second)
	killGuard(t, late, asksFirst, time.Second)
}

// A parent without a window or a console may give adb no stderr, or no stream at
// all. The guard still gets its answers, and still becomes the real program.
func TestTheGuardWorksWithoutStreams(t *testing.T) {
	t.Parallel()
	const detachedProcess = 0x00000008 // with a console Windows might fill the gaps
	for name, all := range map[string]bool{"no stderr": false, "no stream": true} {
		for device, code := range map[string]int{usbRedmi: 1, emulator: 0} {
			p := guarded(t).with("FAKE_ADB_DEVICES=" + device)
			c := p.Command(p.adb, "reboot")
			none := os.NewFile(0, "none") // os/exec passes a handle of 0 on as none
			c.Cmd.Stderr = none
			if all {
				c.Cmd.Stdin, c.Cmd.Stdout = none, none
			}
			c.Cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess}
			c.Start()
			if r, calls := c.Wait(), p.reached(); r.Code != code || len(calls) != 1-code {
				t.Errorf("%s, %s: exit %d, the real adb got %v", name, device, r.Code, calls)
			}
		}
	}
}
