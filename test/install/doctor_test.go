package install

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// finds checks that the doctor names this problem, once per text, with a fix,
// and shows no thread.
func (p *pc) finds(fix string, texts ...string) {
	p.t.Helper()
	r := p.examine()
	says(p.t, r, 1, texts...)
	if strings.Contains(r.Stdout+r.Stderr, "secret") {
		p.t.Errorf("a thread is shown:\n%s%s", r.Stdout, r.Stderr)
	}
	named := false
	lines := strings.Split(r.Stdout, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "PROBLEM") && strings.Contains(line, texts[0]) {
			named = strings.Contains(lines[i+1], "Fix: ") && strings.Contains(lines[i+1], fix)
		}
	}
	if !named {
		p.t.Errorf("no problem %q with the fix %q in\n%s", texts[0], fix, r.Stdout)
	}
}

func TestDoctorReportsLocalLeaseRenewalAndExpiry(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()
	id := queue(t, w.Machine("note"))
	win.devq("next", "--device", "tcl")
	says(t, win.examine(), 0, "request "+id, "last renewal: unknown")
	env := win.Env
	win.Env = append(slices.Clone(env), "DEVQ_NOW=2026-12-28T12:02:00Z")
	win.devq("renew", id, "--minutes", "30")
	says(t, win.examine(), 0, "last renewal: 2026-12-28T12:02:00Z", "lease until 2026-12-28T12:32:00Z")
	win.Env = append(slices.Clone(env), "DEVQ_NOW=2026-12-28T12:33:00Z")
	win.finds("watch.log", "expired lease", "last renewal: 2026-12-28T12:02:00Z")
}

func TestDoctorChangesNothingAndLeavesDevicesAlone(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()
	files, remote := tree(t, w.Remote), ""
	home, user := tree(t, win.Home()), tree(t, win.User())
	refs := w.Git("for-each-ref")
	calls := len(win.ADBCalls())
	win.healthy()
	sameTree(t, "doctor", files, tree(t, w.Remote))
	sameTree(t, "doctor", home, tree(t, win.Home()))
	sameTree(t, "doctor", user, tree(t, win.User()))
	if remote = w.Git("for-each-ref"); remote != refs {
		t.Errorf("the remote changed:\n%s\n%s", refs, remote)
	}
	if now := win.ADBCalls(); len(now) != calls {
		t.Errorf("doctor called adb: %q", now[calls:])
	}
	if sent := win.Messages(); len(sent) > 0 {
		t.Errorf("doctor sent %v", sent)
	}
}

func TestDoctorLooksAtDevicesWhenAsked(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	tcl := w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()
	tcl.Says("X99TCLSERIAL", "TCL Other TV")
	says(t, win.examine("--devices"), 1, "tcl can be reached and is free", "PROBLEM  tcl says it is X99TCLSERIAL, TCL_Other_TV", "but the guard knows it as no serial, Smart_TV_Pro",
		`install --settings with {"devices":{"tcl":{"serial":"X99TCLSERIAL","model":"TCL_Other_TV"}}}`)
	win.ok(`{"devices": {"tcl": {"serial": "X99TCLSERIAL", "model": "TCL Other TV"}}}`, win.Installed(), "install", "--settings", "-")
	win.Asleep()
	says(t, win.examine("--devices"), 0, "the guard knows tcl by its serial and model")
	tcl.Drop()
	says(t, win.examine("--devices"), 1, "PROBLEM  tcl", "Fix: turn it on")
	tcl.Return()
	id := queue(t, w.Machine("demo-note"))
	win.devq("next", "--device", "tcl")
	calls := len(win.ADBCalls())
	says(t, win.examine("--devices"), 0, "tcl was left alone", "request "+id)
	if now := win.ADBCalls(); len(now) != calls {
		t.Errorf("a look at a device that a request runs on: %q", now[calls:])
	}
}

func TestDoctorNamesWhatIsWrongWithTheWatcher(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	win.primary()
	win.Asleep()

	restore := win.AgeT3()
	win.finds("update T3 Code", "fresh session")
	restore()
	restore = win.LoseThread(win.Thread("tcl"))
	win.finds("install --settings", "the thread of the keeper of tcl")
	restore()
	restore = win.LoseThread("mcp:launch:secret-owner")
	win.finds("install --settings", "the thread of the Owner")
	restore()

	restore = win.ThreadRuns(win.Thread("tcl"), `{"model":"claude-sonnet-5-6","options":[{"id":"effort","value":"high"}]}`)
	says(t, win.examine(), 0, "the keeper of tcl runs on claude-sonnet-5-6 with effort high", "policy: fresh sessions")
	restore()
	restore = win.ThreadRuns(win.Thread("tcl"), "{}")
	win.finds("look in T3 Code", "the model of the keeper of tcl could not be checked")
	restore()

	// Settings that somebody changed by hand are not those of the running watcher.
	settings := filepath.Join(win.Home(), "watch.json")
	old := bytesOf(t, settings)
	if err := os.WriteFile(settings, []byte(strings.Replace(old, "mcp:launch:secret-owner", "secret-other", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	win.finds("install", "older settings")
	if err := os.WriteFile(settings, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	win.finds("mend the file", "settings cannot be read")
	if err := os.WriteFile(settings, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	win.healthy()

	// It runs, but nothing of it reaches the queue any more.
	env := win.Env
	win.Env = append(slices.Clone(env), "DEVQ_NOW=2026-12-28T13:00:00Z")
	win.finds("watch.log", "last sign of life is from 2026-12-28 12:00")
	win.Env = env

	win.KillWatcher()
	win.finds("install", "the watcher does not run", "watch.log")
}

func TestDoctorNamesWhatIsWrongWithTheMachine(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	says(t, win.RunProgram("", win.Download("1"), "doctor"), 1, "not installed", "--role")
	win.primary()
	win.Asleep()

	// An SDK update puts the original back.
	w.PutADB(win.adb, "2")
	win.finds("install", "NOT GUARDED", "guard coverage: 0/1")
	win.devq("install")
	says(t, win.examine(), 0, "guard coverage: 1/1", "installed build SHA-256", "installed as primary")

	// The task or service is gone.
	service := filepath.Join(win.User(), "systemd", "user", "devq-watch.service")
	if runtime.GOOS == "windows" {
		service = win.Home() + "-service.log.xml"
		task := strings.Replace(bytesOf(t, service), "--headless ", "", 1)
		// The scheduler may return the original UTF-16 XML verbatim.
		if err := os.WriteFile(service, []byte(bytesOf(t, filepath.Join(win.Home(), "devq-watch.xml"))), 0o600); err != nil {
			t.Fatal(err)
		}
		win.healthy()
		if err := os.WriteFile(service, []byte(task), 0o600); err != nil {
			t.Fatal(err)
		}
		win.finds("install", "hidden startup")
	}
	if err := os.Remove(service); err != nil {
		t.Fatal(err)
	}
	win.finds("install", "nothing starts the watcher")
	win.devq("install")

	// The name on the tailnet changed, or the variable is wrong.
	env := win.Env
	win.Env = append(slices.Clone(env), "FAKE_TAILSCALE_SELF=WIN-NEW")
	win.finds("install --machine win-new", "win-new on the tailnet")
	win.Env = append(slices.Clone(env), "DEVQ_MACHINE=laptop.example.com")
	win.finds("install --machine", "laptop.example.com")
	win.Env = append(slices.Clone(env), "FAKE_TAILNET="+filepath.Join(win.User(), "none"))
	win.finds("start Tailscale", "tailscale is stopped")
	win.Env = env

	// A devq from elsewhere.
	says(t, win.RunProgram("", win.Download("2"), "doctor"), 1, "is not the installed one")
	says(t, win.RunProgram("", win.Installed(), "doctor"), 1, "not on the PATH of this shell", "--bin")

	// The queue's account is not signed in.
	server := w.Serve("the token of the queue")
	win.Env = append(slices.Clone(env), "DEVQ_REMOTE="+server.URL)
	win.finds("gh auth login", "YgorPerez")
}

func TestDoctorNeedsTheOperatorToFetchOnLinux(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	lt := newPC(t, w, "BUILD-PC")
	lt.ok("", lt.Download("1"), "install", "--role", "requester")
	lt.JoinTailnetOnLinux()
	lt.healthy()
	restore := lt.NotOperator()
	lt.finds("", "devq fetch cannot take what arrives", "sudo tailscale set --operator=$USER")
	restore()
}

func TestDoctorRebuildsADamagedCopyOfTheQueue(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.Device("tcl")
	win := withADB(t, w, "WIN")
	note := w.Machine("demo-note")
	queue(t, note)
	w.SetClock(w.Now.Add(time.Minute))
	win.primary()
	win.Asleep()
	win.healthy()

	copies, err := filepath.Glob(filepath.Join(win.Home(), "queue-*.git"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("%v, %v", copies, err)
	}
	for path, content := range tree(t, filepath.Join(copies[0], "objects")) {
		os.Chmod(path, 0o600)
		if err := os.WriteFile(path, []byte(content[:len(content)/2]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	damaged := tree(t, copies[0])
	win.finds("doctor --rebuild", "is damaged")
	sameTree(t, "doctor", damaged, tree(t, copies[0]))

	// The watcher that is at work goes on with the new copy.
	says(t, win.examine("--rebuild"), 1, "was damaged and is new now", "sign of life could not be checked")
	win.devq("next", "--device", "tcl")
	w.SetClock(w.Now.Add(4 * time.Minute))
	win.Asleep()
	win.healthy()
}
