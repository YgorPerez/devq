package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

const holder = "ticket 4806"

// releasing is a world whose laptop makes the releases, with the lock held by lock.
func releasing(t *testing.T, lock string) (w *devqtest.World, win, laptop *devqtest.Machine, app *devqtest.Release) {
	t.Helper()
	w, win, laptop = two(t)
	return w, win, laptop, laptop.SetUpRelease(lock)
}

// candidate queues a request that asks for the release of the commit, and claims it.
func candidate(t *testing.T, m *devqtest.Machine, commit string) string {
	t.Helper()
	id := queue(t, m, fields{"release_commit": commit, "release_lock": holder, "release_notes": []string{"Volta certa.", "Menos espera."}})
	claim(t, m, "tcl")
	return id
}

func pass(m *devqtest.Machine, id string) {
	m.OKInput(measured, "finish", id, "done", "--release", "--result", "-")
}

func state(t *testing.T, m *devqtest.Machine, id string) any {
	t.Helper()
	release, _ := show(t, m, id)["release"].(map[string]any)
	return release["state"]
}

func TestTheLaptopReleasesWhileWINServes(t *testing.T) {
	t.Parallel()
	w, win, laptop, app := releasing(t, holder)
	win.Watch()
	laptop.Watch()
	id := candidate(t, win, app.Master)
	w.Passes(4 * time.Minute)
	want(t, "releases before the tests passed", len(app.Published()), 0)
	pass(win, id)
	waiting := win.Start("", "wait", id, "--every", "20ms")
	w.Pass(time.Minute)
	if r := waiting.Wait(); r.Code != 0 {
		t.Errorf("wait: exit %d\n%s", r.Code, r.Stderr)
	}
	devqtest.Until(t, "the Owner knows", func() bool { return strings.Contains(win.OK("show", id), `"told": true`) })
	w.Passes(12 * time.Minute)
	laptop.OK("release")

	calls := app.Published()
	want(t, "releases", len(calls), 1)
	want(t, "call", strings.Join(calls[0].Args, " "), "publish "+app.Master+" "+holder)
	want(t, "notes", calls[0].Notes, "Volta certa.\nMenos espera.")
	want(t, "folder", calls[0].In, "app")
	want(t, "state", state(t, win, id), any("published"))
	want(t, "messages from WIN to the Owner", len(win.Alerts()), 0)
	want(t, "messages to the Owner", len(laptop.Alerts()), 1)
	contains(t, laptop.Alerts()[0], "1.2.0-beta.67 (1146)", "published in teste and estavel", "request "+id)
	want(t, "wakes on the laptop", laptop.Wakes("tcl"), 0)
}

func TestNoReleaseWithoutAPassedTest(t *testing.T) {
	t.Parallel()
	_, win, laptop, app := releasing(t, holder)
	id := candidate(t, win, app.Master)
	laptop.OK("release")
	refused(t, win.RunInput(measured, "finish", id, "done", "--result", "-"), 1, "--release", "failed")
	refused(t, win.Run("finish", id, "failed", "--release", "--reason", "the player stays black"), 2, "every device test passed")
	refused(t, win.Run("finish", id, "returned", "--release", "--reason", "spoiled twice"), 2, "every device test passed")
	win.OK("finish", id, "failed", "--reason", "the player stays black")
	refused(t, win.RunInput(measured, "finish", id, "done", "--release", "--result", "-"), 1, "already failed")
	laptop.OK("release")

	plain := queue(t, win, nil)
	claim(t, win, "tcl")
	refused(t, win.RunInput(measured, "finish", plain, "done", "--release", "--result", "-"), 1, "does not ask for a release")
	want(t, "state", show(t, win, plain)["state"], any("running"))
	want(t, "releases", len(app.Published()), 0)
	want(t, "messages", len(laptop.Messages()), 0)
}

func TestARefusedRelease(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lock   string
		commit func(app *devqtest.Release) string
		why    string
	}{
		"a commit beside master": {holder, func(app *devqtest.Release) string { return app.Beside }, "is not on master"},
		"a commit nobody knows":  {holder, func(*devqtest.Release) string { return strings.Repeat("ab", 20) }, "is not on master"},
		"another holds the lock": {"failure 31", func(app *devqtest.Release) string { return app.Master }, "another release holds the release lock"},
		"nobody holds the lock":  {"", func(app *devqtest.Release) string { return app.Master }, "nobody holds the release lock"},
		"it waits for the Owner": {"owner", func(app *devqtest.Release) string { return app.Master }, "another release holds the release lock"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, win, laptop, app := releasing(t, c.lock)
			id := candidate(t, win, c.commit(app))
			pass(win, id)
			laptop.OK("release")
			refused(t, win.Run("wait", id), 14, "its release was refused")
			want(t, "state", state(t, win, id), any("refused"))
			contains(t, win.OK("show", id), c.why)
			if c.lock != "" && c.lock != holder && strings.Contains(win.OK("show", id), c.lock) {
				t.Errorf("the queue names the holder of the lock, %s", c.lock)
			}
			app.Lock(holder)
			laptop.OK("release")
			want(t, "releases", len(app.Published()), 0)
			want(t, "messages to the Owner", len(laptop.Alerts()), 1)
			contains(t, laptop.Alerts()[0], "nothing was published", "request "+id)
		})
	}
}

func TestAReleaseThatStopsHalfway(t *testing.T) {
	t.Parallel()
	_, win, laptop, app := releasing(t, holder)
	repair := app.Mark("stop-at-teste")
	id := candidate(t, win, app.Master)
	pass(win, id)
	laptop.OK("release")
	repair()
	laptop.OK("release")
	refused(t, win.Run("wait", id), 14, "its release failed", "teste has the new version", "estavel does not have it and is at 1145")
	want(t, "releases", len(app.Published()), 1)
	want(t, "messages to the Owner", len(laptop.Alerts()), 1)
	contains(t, laptop.Alerts()[0], "teste has the new version", "estavel does not have it", "still held", "not tried again", "release-"+id+".log")
	// The command's own words may name the server.
	log, err := os.ReadFile(filepath.Join(laptop.Home(), "release-"+id+".log"))
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(log), "vps.example")
	if strings.Contains(win.OK("show", id), "vps.example") {
		t.Error("the queue shows what the release command printed")
	}
}

func TestTheQueueShowsNothingThatTheReleaseCommandSays(t *testing.T) {
	t.Parallel()
	_, win, laptop, app := releasing(t, holder)
	app.Mark("stop-at-teste")
	goOn := app.Mark("hold")
	id := candidate(t, win, app.Master)
	pass(win, id)
	running := laptop.Start("", "release")
	app.Held()
	app.Mark("broken") // from now on status fails too, and names the server
	goOn()
	want(t, "exit code", running.Wait().Code, 0)
	shown := win.OK("show", id)
	contains(t, shown, "the release command ended with an error", "What is published is not known")
	for _, text := range append(laptop.Alerts(), shown) {
		if strings.Contains(text, "vps.example") {
			t.Errorf("it names the server: %s", text)
		}
	}
	log, err := os.ReadFile(filepath.Join(laptop.Home(), "release-"+id+".log"))
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(log), "verify teste: failed", "the site does not answer")
}

func TestAReleaseWhoseProcessDies(t *testing.T) {
	t.Parallel()
	_, win, laptop, app := releasing(t, holder)
	app.Mark("hold")
	id := candidate(t, win, app.Master)
	pass(win, id)
	running := laptop.Start("", "release")
	app.Held()
	refused(t, laptop.Run("release"), 4, "another devq release runs")
	want(t, "state", state(t, win, id), any("running"))
	refused(t, win.Run("wait", id, "--limit", "1ms"), 13, "with its release running")
	if err := running.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	running.Wait()
	laptop.OK("release")
	want(t, "releases", len(app.Published()), 1)
	want(t, "state", state(t, win, id), any("failed"))
	want(t, "messages to the Owner", len(laptop.Alerts()), 1)
	contains(t, laptop.Alerts()[0], "stopped in the middle", "teste does not have it and is at 1145", "estavel does not have it")
}

func TestTheEndOfAReleaseOutlivesAnOutage(t *testing.T) {
	t.Parallel()
	_, win, laptop, app := releasing(t, holder)
	lose := laptop.CanLoseNetwork()
	goOn := app.Mark("hold")
	id := candidate(t, win, app.Master)
	pass(win, id)
	running := laptop.Start("", "release")
	app.Held()
	restore := lose()
	goOn()
	want(t, "exit code", running.Wait().Code, 3)
	restore()
	stopT3 := laptop.StopT3("no server")
	refused(t, laptop.Run("release"), 1, "the message to the Owner")
	want(t, "state", state(t, win, id), any("published"))
	stopT3()
	laptop.OK("release")
	want(t, "releases", len(app.Published()), 1)
	want(t, "messages to the Owner", len(laptop.Alerts()), 1)
	contains(t, laptop.Alerts()[0], "published in teste and estavel")
}

func TestAReleaseThatCannotBeCheckedWaits(t *testing.T) {
	t.Parallel()
	_, win, laptop, app := releasing(t, holder)
	repair := app.Mark("broken")
	id := candidate(t, win, app.Master)
	pass(win, id)
	refused(t, laptop.Run("release"), 1, "the site does not answer")
	want(t, "state", state(t, win, id), any("waiting"))
	repair()
	laptop.OK("release")
	want(t, "state", state(t, win, id), any("published"))
}

func TestTheOwnerHearsOfAReleaseThatNobodyMakes(t *testing.T) {
	t.Parallel()
	w, win, _, app := releasing(t, holder)
	win.Watch()
	id := candidate(t, win, app.Master)
	pass(win, id)
	w.Passes(100 * time.Minute)
	want(t, "alerts before two hours", len(win.Alerts()), 0)
	w.Passes(40 * time.Minute)
	want(t, "alerts", len(win.Alerts()), 1)
	contains(t, win.Alerts()[0], "request "+id, "devq watch")
	refused(t, win.Run("release"), 1, "makes no releases")
}

func TestSubscribedRelease(t *testing.T) {
	t.Parallel()
	_, win, laptop, app := releasing(t, holder)
	app.Mark("stop-at-teste")
	id := candidate(t, win, app.Master)
	args := []string{"wait", id, "--notify", "requester", "--limit", "1ms"}
	refused(t, win.Run(args...), 13, "running")
	pass(win, id)
	laptop.OK("release")
	want(t, "premature owner alerts", len(laptop.Alerts()), 0)
	for range 2 {
		refused(t, win.Run(args...), 14, "release failed")
		laptop.OK("release")
	}
	want(t, "publication attempts", len(app.Published()), 1)
	got := win.Messages()
	if len(got) != 2 || got[0].Thread != "requester" || len(win.Alerts()) != 1 {
		t.Fatal(got)
	}
	contains(t, got[0].Message, "release failed", "devq show")
}
