package test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// Git writes a fetched commit before the files it holds.
func TestACommitThatIsStillArrivingIsNotRead(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	queue(t, w.Machine("demo-note"), nil)
	win := w.Machine("WIN")
	held, release := win.HoldNextFetch()
	first := win.Start("", "show", "1")
	held()
	second := win.Start("", "show", "1")
	ended := make(chan devqtest.Result, 1)
	go func() { ended <- second.Wait() }()
	select {
	case r := <-ended:
		t.Errorf("read half a commit: exit %d\n%s", r.Code, r.Stderr)
		release()
	case <-time.After(2 * time.Second): // it waits for the first one
		release()
		refused(t, <-ended, 0)
	}
	refused(t, first.Wait(), 0)
}

func TestADevqKilledDuringAFetchLeavesAUsableCopy(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	note, win := w.Machine("demo-note"), w.Machine("WIN")
	queue(t, win, nil) // the copy exists and is in use
	queue(t, note, nil)
	held, release := win.HoldNextFetch()
	t.Cleanup(func() {
		release() // ends the git that outlives its devq
		// Windows does not delete its files before it has ended.
		for start := time.Now(); time.Since(start) < 30*time.Second; time.Sleep(50 * time.Millisecond) {
			if os.RemoveAll(win.Home()) == nil {
				return
			}
		}
	})
	killed := win.Start("", "show", "2")
	held()
	if err := killed.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	killed.Wait()
	show(t, win, "2")
	if id := queue(t, win, nil); id != "3" {
		t.Errorf("id %s", id)
	}
}

// Git's own lock files stay behind when it is killed.
func TestLeftoverLocksOfGitDoNotStopTheQueue(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	note, win := w.Machine("demo-note"), w.Machine("WIN")
	queue(t, win, nil)
	copies, err := filepath.Glob(filepath.Join(win.Home(), "queue-*.git"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("%v, %v", copies, err)
	}
	for _, name := range []string{"refs/heads/queue.lock", "packed-refs.lock"} {
		if err := os.WriteFile(filepath.Join(copies[0], filepath.FromSlash(name)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	queue(t, note, nil)
	show(t, win, "2")
	if id := queue(t, win, nil); id != "3" {
		t.Errorf("id %s", id)
	}
}
