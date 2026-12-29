package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

const recorded = "\x00\x00\x00\x18ftypmp42 a private title"

// run is a request from one machine whose test ran on another.
type run struct {
	w          *devqtest.World
	gh         *devqtest.GitHub
	note, win  *devqtest.Machine
	id         string
	video, log string
}

// runs a request from demo-note on WIN up to its finish.
func newRun(t *testing.T) *run {
	t.Helper()
	w := devqtest.New(t)
	r := &run{w: w, gh: w.GitHub(), note: w.Machine("demo-note"), win: w.Machine("WIN")}
	r.note.JoinTailnet()
	r.win.JoinTailnet()
	app := apk(t, "one")
	r.id = attach(t, r.note, runs(app), save(t, "app.apk", app))
	r.win.OK("next", "--device", "tcl")
	r.video = save(t, "A Private Title.MP4", []byte(recorded))
	r.log = save(t, "logcat A Private Title.txt", []byte("opened A Private Title"))
	return r
}

func (r *run) finish(m *devqtest.Machine) devqtest.Result {
	return m.RunInput(measured, "finish", r.id, "done", "--result", "-", "--send", r.video, "--send", r.log)
}

// received checks what fetch printed: the paths of both files, in order.
func (r *run) received(t *testing.T, out string) {
	t.Helper()
	paths := strings.Split(strings.TrimSpace(out), "\n")
	if len(paths) != 2 || !strings.HasSuffix(paths[0], "file-1.mp4") || !strings.HasSuffix(strings.TrimSpace(paths[1]), "file-2.txt") {
		t.Fatalf("fetch printed %q", out)
	}
	sameFile(t, strings.TrimSpace(paths[0]), []byte(recorded))
	sameFile(t, strings.TrimSpace(paths[1]), []byte("opened A Private Title"))
}

func delivery(t *testing.T, m *devqtest.Machine, id string) map[string]any {
	t.Helper()
	d, _ := show(t, m, id)["delivery"].(map[string]any)
	return d
}

func sends(m *devqtest.Machine) int {
	return strings.Count(strings.Join(m.TailscaleCalls(), "\n"), "file cp")
}

func TestTheRequesterFetchesTheResultsFiles(t *testing.T) {
	t.Parallel()
	for name, join := range map[string]func(*devqtest.Machine){
		"downloads folder": (*devqtest.Machine).JoinTailnet, "tailscale's inbox": (*devqtest.Machine).JoinTailnetOnLinux,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRun(t)
			join(r.note)
			others := []string{"holiday.jpg", "devq-99-" + sum([]byte("x")), "devq-1-notes.txt"}
			for _, other := range others {
				if err := os.WriteFile(filepath.Join(r.note.Inbox(), other), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			done := r.finish(r.win)
			refused(t, done, 0, "file-1.mp4", "file-2.txt")
			contains(t, done.Stdout, "Request 1 is done", "demo-note")
			w := r.note.Run("wait", r.id)
			refused(t, w, 0, "devq fetch 1")
			names := object(t, w.Stdout)["result_files"].([]any)
			if len(names) != 2 || names[0].(map[string]any)["name"] != "file-1.mp4" {
				t.Errorf("the result names %v", names)
			}
			if d := delivery(t, r.win, r.id); d["delivered_at"] != nil {
				t.Error("delivered before the requester has it")
			}
			out := r.note.OK("fetch", r.id)
			r.received(t, out)
			if d := delivery(t, r.win, r.id); d["delivered_at"] != "2026-12-28T12:00:00Z" {
				t.Errorf("delivery is %v", d)
			}
			if left := r.note.Waiting(); len(left) != len(others) {
				t.Errorf("the inbox holds %v, want only what is not ours", left)
			}
			if again := r.note.OK("fetch", r.id); again != out {
				t.Errorf("a repeated fetch printed %q", again)
			}
			if n := sends(r.win); n != 2 {
				t.Errorf("%d files were sent, want 2", n)
			}
		})
	}
}

func TestNoRecordingOrLogReachesGitHub(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	refused(t, r.finish(r.win), 0)
	r.note.OK("fetch", r.id)
	r.win.OK("send")
	queue := r.w.Git("log", "--patch", "queue")
	for where, text := range map[string]string{"GitHub": r.gh.Received(), "the queue": queue} {
		if text == "" {
			t.Fatalf("nothing reached %s, so this proves nothing", where)
		}
		if strings.Contains(strings.ToLower(text), "private title") {
			t.Errorf("a private title reached %s", where)
		}
	}
	// The commands that upload refuse the kept copies too.
	kept, err := filepath.Glob(filepath.Join(r.win.Home(), "results", "1", "*"))
	if err != nil || len(kept) < 2 {
		t.Fatalf("kept %v, %v", kept, err)
	}
	uploads := r.gh.Uploads()
	log := []byte("opened A Private Title")
	disguised := []string{save(t, "run.sh", log), save(t, "run.zip", archive(t, "run.sh", "echo", "log.md", string(log)))}
	for _, path := range slices.Concat(kept, []string{r.video, r.log}, disguised) {
		if got := r.win.RunInput(valid(nil), "submit", "-", "--file", path); got.Code != 2 {
			t.Errorf("submit --file %s: exit %d", path, got.Code)
		}
	}
	if r.gh.Uploads() != uploads {
		t.Error("a recording was uploaded")
	}
}

func TestAResultThatNamesARecordingIsRefused(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	head := r.w.Head()
	got := r.win.RunInput(`{"file": "a private title.mp4"}`, "finish", r.id, "done", "--result", "-", "--send", r.video)
	refused(t, got, 2, "file-1.mp4")
	got = r.win.Run("finish", r.id, "failed", "--reason", "see A Private Title.MP4", "--send", r.video)
	refused(t, got, 2, "file-1.mp4")
	refused(t, r.win.Run("finish", r.id, "failed", "--reason", "x", "--send", r.video+".gone"), 1, ".gone")
	refused(t, r.win.Run("finish", r.id, "failed", "--reason", "x", "--send", r.log, "--send", r.log), 2, "twice")
	refused(t, r.finish(r.note), 1, "WIN")
	if kept, _ := os.ReadDir(filepath.Join(r.note.Home(), "results")); len(kept) > 0 {
		t.Errorf("a refused finish kept %v", kept)
	}
	if r.w.Head() != head || sends(r.win) > 0 {
		t.Error("a refused finish did something")
	}
}

func TestFetchOnTheMachineThatRanTheTest(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN") // without Tailscale
	r := &run{w: w, win: win, id: queue(t, win, nil),
		video: save(t, "a.mp4", []byte(recorded)), log: save(t, "b.txt", []byte("opened A Private Title"))}
	win.OK("next", "--device", "tcl")
	refused(t, r.finish(win), 0)
	r.received(t, win.OK("fetch", r.id))
	dir := t.TempDir()
	r.received(t, win.OK("fetch", r.id, "--to", dir))
	sameFile(t, filepath.Join(dir, "file-1.mp4"), []byte(recorded))
	if calls := win.TailscaleCalls(); len(calls) > 0 {
		t.Errorf("tailscale was called: %v", calls)
	}
}

func TestAnOfflineRequesterGetsTheFilesLater(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	back := r.note.GoOffline()
	check := func(result devqtest.Result, code int) {
		t.Helper()
		refused(t, result, code, "offline", "Online=false", "ping", "tailscale status", "devq send 1")
		if strings.Contains(result.Stderr, r.note.Name) || strings.Contains(result.Stderr, "100.64.") {
			t.Error("offline diagnostic exposed the destination")
		}
	}
	check(r.finish(r.win), 0)
	check(r.win.Run("send", r.id), 4)
	if sends(r.win) > 0 {
		t.Error("devq sent to an offline machine")
	}
	back()
	refused(t, r.note.Run("fetch", r.id, "--every", "20ms", "--limit", "60ms"), 13, "2 of 2", "WIN", "again")
	contains(t, r.win.OK("send"), "demo-note")
	r.win.OK("send") // sends nothing twice
	if n := sends(r.win); n != 2 {
		t.Errorf("%d files were sent, want 2", n)
	}
	r.received(t, r.note.OK("fetch", r.id))
}

func TestAnotherMachineOfTheRequesterFetches(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	laptop := r.w.Machine("BUILD-PC")
	laptop.JoinTailnetOnLinux()
	refused(t, r.finish(r.win), 0)
	r.note.OK("fetch", r.id)
	r.w.Device("tcl") // share the moving clock with the running fetch
	r.w.SetClock(r.w.Now.Add(time.Minute))
	fetch := laptop.Start("", "fetch", r.id, "--every", "20ms", "--limit", "60s")
	for start := time.Now(); delivery(t, r.win, r.id)["machine"] != "BUILD-PC"; time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 30*time.Second {
			t.Fatal("fetch did not ask for the files")
		}
	}
	r.w.SetClock(r.w.Now.Add(3 * time.Minute))
	r.win.OK("send", r.id)
	got := fetch.Wait()
	refused(t, got, 0)
	r.received(t, got.Stdout)
	checkReceipt := func() {
		t.Helper()
		d := delivery(t, r.win, r.id)
		if d["asked_at"] != "2026-12-28T12:01:00Z" || d["delivered_at"] != "2026-12-28T12:04:00Z" {
			t.Errorf("wrong request or receipt time: %v", d)
		}
	}
	checkReceipt()
	r.w.SetClock(r.w.Now.Add(time.Minute))
	r.received(t, laptop.OK("fetch", r.id))
	checkReceipt()
}

func TestAFailedSendIsReportedAndCanBeRepeated(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	env := r.win.Env
	r.win.Env = append(r.win.Env, "FAKE_TAILSCALE_FAILS=1")
	refused(t, r.finish(r.win), 0, "file-1.mp4", "connection reset", "devq send 1")
	if s := show(t, r.win, r.id)["state"]; s != "done" {
		t.Errorf("the request is %v", s)
	}
	refused(t, r.win.Run("send", r.id), 1, "connection reset")
	r.win.Env = env
	r.win.OK("send", r.id)
	r.received(t, r.note.OK("fetch", r.id))
}

func TestADamagedFileIsAskedForAgain(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	refused(t, r.finish(r.win), 0)
	for i, name := range r.note.Waiting() {
		path := filepath.Join(r.note.Inbox(), name)
		if strings.HasSuffix(name, sum([]byte(recorded))) {
			// Still arriving: too short, and left alone.
			if err := os.WriteFile(path, []byte(recorded[:5]), 0o600); err != nil {
				t.Fatal(i, err)
			}
		}
	}
	short := r.note.Run("fetch", r.id, "--every", "20ms", "--limit", "60ms")
	refused(t, short, 13, "1 of 2", "--again")
	if len(r.note.Waiting()) != 1 {
		t.Errorf("the inbox holds %v", r.note.Waiting())
	}
	broken := strings.Replace(recorded, "private", "pr1vate", 1)
	if err := os.WriteFile(filepath.Join(r.note.Inbox(), r.note.Waiting()[0]), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	refused(t, r.note.Run("fetch", r.id, "--every", "20ms", "--limit", "60ms"), 13, "file-1.mp4", "damaged")
	if left := r.note.Waiting(); len(left) > 0 {
		t.Errorf("the inbox holds %v", left)
	}
	r.win.OK("send")
	r.received(t, r.note.OK("fetch", r.id))
}

func TestFetchTakesACopyThatWasRenamed(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	refused(t, r.finish(r.win), 0)
	for _, name := range r.note.Waiting() {
		data, err := os.ReadFile(filepath.Join(r.note.Inbox(), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.note.Inbox(), name+" (1)"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, sum([]byte(recorded))) {
			if err := os.Remove(filepath.Join(r.note.Inbox(), name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.received(t, r.note.OK("fetch", r.id))
	if left := r.note.Waiting(); len(left) > 0 {
		t.Errorf("the inbox holds %v", left)
	}
}

func TestFetchSaysWhyThereIsNothing(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	id := queue(t, win, nil)
	refused(t, win.Run("fetch", id), 1, "waiting", "devq wait 1")
	win.OK("next", "--device", "tcl")
	win.OKInput(measured, "finish", id, "done", "--result", "-")
	r := win.Run("fetch", id)
	refused(t, r, 0, "no files")
	if r.Stdout != "" {
		t.Errorf("printed %q", r.Stdout)
	}
	refused(t, win.Run("send", "9"), 1, "no request 9")
	refused(t, win.Run("send", id), 1, "no files")
	refused(t, win.Run("fetch", id, "--every", "0s"), 2, "--every")
}

func TestKeptFilesGoAWeekAfterTheDelivery(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	refused(t, r.finish(r.win), 0)
	folder := filepath.Join(r.win.Home(), "results", r.id)
	r.w.Now = r.w.Now.Add(30 * 24 * time.Hour)
	r.win.OK("send")
	if _, err := os.Stat(folder); err != nil {
		t.Errorf("deleted before the delivery: %v", err)
	}
	r.note.OK("fetch", r.id)
	r.w.Now = r.w.Now.Add(6 * 24 * time.Hour)
	r.win.OK("send")
	if _, err := os.Stat(folder); err != nil {
		t.Errorf("deleted too early: %v", err)
	}
	r.w.Now = r.w.Now.Add(2 * 24 * time.Hour)
	r.win.OK("send")
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("still there: %v", err)
	}
	refused(t, r.w.Machine("WIN").Run("fetch", r.id, "--to", t.TempDir()), 1, "no longer")
}

// WIN ran the first block and goes away; BUILD-PC runs the rest.
func TestEachMachineSendsTheFilesOfItsBlocks(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	laptop := r.w.Machine("BUILD-PC")
	laptop.JoinTailnet()
	refused(t, r.win.Run("pause", r.id, "--unstarted", "--send", r.video), 2, "--send")
	refused(t, r.win.RunInput(`{"see": "a private title.mp4"}`, "pause", r.id, "--progress", "-", "--send", r.video), 2, "file-1.mp4")
	paused := r.win.RunInput(partial, "pause", r.id, "--progress", "-", "--left", "5", "--send", r.video)
	refused(t, paused, 0, "file-1.mp4")
	r.win.OK("send") // nothing goes out before the request closes
	want(t, "taken over", claim(t, laptop, "tcl"), r.id)
	refused(t, laptop.RunInput(measured, "finish", r.id, "done", "--result", "-", "--send", r.video), 2, "twice")
	refused(t, laptop.RunInput(measured, "finish", r.id, "done", "--result", "-", "--send", r.log), 0, "file-2.txt")
	if n := sends(laptop); n != 1 {
		t.Errorf("BUILD-PC sent %d files, want its own", n)
	}
	refused(t, r.note.Run("fetch", r.id, "--every", "20ms", "--limit", "60ms"), 13, "1 of 2", "file-1.mp4 from WIN")
	r.win.OK("send")
	laptop.OK("send")
	if a, b := sends(r.win), sends(laptop); a != 1 || b != 1 {
		t.Errorf("WIN sent %d files and BUILD-PC %d, want one each", a, b)
	}
	r.received(t, r.note.OK("fetch", r.id))
}

func TestACancelledRequestDeliversTheBlocksThatRan(t *testing.T) {
	t.Parallel()
	r := newRun(t)
	r.win.OKInput(partial, "pause", r.id, "--progress", "-", "--send", r.video, "--send", r.log)
	r.note.OK("cancel", r.id)
	r.win.OK("send")
	r.received(t, r.note.OK("fetch", r.id))
}
