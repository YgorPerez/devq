package test

import (
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

const token = "gho_madeUpForThisTest"

// signedOut is a machine whose own Git login is somebody else's.
func signedOut(w *devqtest.World, s *devqtest.Server, ghToken string) *devqtest.Machine {
	m := w.Machine("WIN")
	m.WatchGit()
	m.Env = append(m.Env, "DEVQ_REMOTE="+s.URL, "FAKE_GH_TOKEN="+ghToken,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=!f() { echo username=brother; echo password=other; }; f")
	return m
}

func checkSecret(t *testing.T, m *devqtest.Machine, secret string, results ...devqtest.Result) {
	t.Helper()
	for _, r := range results {
		if strings.Contains(r.Stdout+r.Stderr, secret) {
			t.Error("devq printed the token")
		}
	}
	if strings.Contains(strings.Join(m.GitCalls(), "\n"), secret) {
		t.Error("the token was on a git command line")
	}
}

func TestDevqSignsInAsTheQueueAccountByItself(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	server := w.Serve(token)
	win := signedOut(w, server, token)
	submit := win.RunInput(valid(nil), "submit", "-")
	refused(t, submit, 0)
	list := win.Run("list")
	refused(t, list, 0)
	contains(t, list.Stdout, "time to first frame")
	checkSecret(t, win, token, submit, list)
	for _, login := range server.Logins() {
		if !strings.HasSuffix(login, ":"+token) {
			t.Errorf("signed in as %s", login)
		}
	}
	calls := win.GHCalls()
	if len(calls) != 2 {
		t.Errorf("gh was called %d times by 2 commands: %v", len(calls), calls)
	}
	for _, call := range calls {
		if call != "auth token --user YgorPerez --hostname "+server.Host() {
			t.Errorf("gh was called with %q", call)
		}
	}
}

func TestARefusedLoginIsReportedAndNoOtherIsTried(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	server := w.Serve(token)
	win := signedOut(w, server, "gho_expired")
	r := win.RunInput(valid(nil), "submit", "-")
	refused(t, r, 3, "cannot reach the queue", "nothing was changed")
	checkSecret(t, win, "gho_expired", r)
	for _, login := range server.Logins() {
		if strings.HasPrefix(login, "brother") {
			t.Error("the machine's own login was used")
		}
	}
}

func TestAMissingAccountIsReported(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := signedOut(w, w.Serve(token), "")
	refused(t, win.Run("list"), 1, "YgorPerez", "no oauth token found", "gh auth login")
}

func TestALocalRemoteNeedsNoLogin(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	win := w.Machine("WIN")
	win.OK("list")
	if calls := win.GHCalls(); len(calls) > 0 {
		t.Errorf("gh was called: %v", calls)
	}
}
