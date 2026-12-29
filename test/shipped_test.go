package test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// The program that machines run takes nothing from the variables of the tests.
func TestTheShippedProgramHasNoTestSwitches(t *testing.T) {
	t.Parallel()
	p := unguarded(t)
	shipped := p.w.Shipped()
	run := func(program string, args ...string) devqtest.Result {
		t.Helper()
		c := p.Command(program, args...)
		c.Start()
		return c.Wait()
	}
	p.Machine = p.with("DEVQ_GUARD_STOP=1").Machine
	refused(t, run(shipped, "install", "--role", "requester"), 2, "missing private settings")
	settings := filepath.Join(p.User(), "devq") // not DEVQ_HOME
	for path, until := range map[string]string{
		filepath.Join(settings, "guard-off.json"): "2020-01-01T13:00:00Z", // over, whatever DEVQ_NOW says
		filepath.Join(p.Home(), "guard-off.json"): "2999-01-01T00:00:00Z",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"tcl": "`+until+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(settings, "devices.json"), []byte(`{"firestick":{"ip":"10.123.45.30"},"redmi":{"ip":"100.64.9.19","serial":"TESTPHONE0000001"},"tcl":{"ip":"10.123.45.56"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if r := run(shipped, "guard", "install", p.adb); r.Code != 0 {
		t.Fatalf("exit %d\n%s", r.Code, r.Stderr)
	}

	p.Machine = p.with("DEVQ_NOW=2020-01-01T12:00:00Z", "DEVQ_PORT_SHIFT=1000").Machine
	refused(t, run(p.adb, "connect", "10.123.45.56"), 1, "tcl keeper")
	refused(t, run(p.adb, "-P", "15043", "kill-server"), 1, "tcl keeper")

	// Its queue is the real one, so git is kept from the network.
	list := p.w.Machine("WIN")
	list.Env = append(list.Env, "GIT_ALLOW_PROTOCOL=file", "FAKE_GH_TOKEN=none")
	refused(t, list.RunProgram("", shipped, "list"), 3, "https://github.com/YgorPerez/device-queue.git")

	// So that a new switch cannot get in unnoticed.
	data, err := os.ReadFile(shipped)
	if err != nil {
		t.Fatal(err)
	}
	for _, found := range regexp.MustCompile(`DEVQ_[A-Z_]+`).FindAll(data, -1) {
		// What follows a text in the file may belong to the next one.
		if !slices.ContainsFunc([]string{"DEVQ_INBOX", "DEVQ_SESSION", "DEVQ_TAILSCALE_SOCKET"}, func(name string) bool {
			return strings.HasPrefix(string(found), name)
		}) {
			t.Errorf("the program knows the variable %s", found)
		}
	}
}

func TestATestSwitchThatCannotBeReadEndsDevq(t *testing.T) {
	t.Parallel()
	p := guarded(t)
	for _, v := range []string{"DEVQ_PORT_SHIFT=1O0", "DEVQ_LOOK_EVERY=fast", "DEVQ_LOOK_EVERY=40s", "DEVQ_LOOK_LIMIT=-1s"} {
		name, _, _ := strings.Cut(v, "=")
		refused(t, p.with(v).Run("help"), 2, name)
		refused(t, p.with(v).run("devices"), 2, name)
	}
	refused(t, p.with("DEVQ_GUARD_STOP=first").Run("guard", "repair"), 2, "DEVQ_GUARD_STOP")
	refused(t, p.with("DEVQ_NOW=noon").Run("list"), 1, "noon")
}
