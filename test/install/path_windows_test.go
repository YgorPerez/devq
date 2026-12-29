package install

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestInstallAddsItsFolderToTheUsersPathOnce(t *testing.T) {
	t.Parallel()
	const before = `%USERPROFILE%\tools;C:\Usuários\João;;C:\last`
	for _, kind := range []uint32{syscall.REG_SZ, syscall.REG_EXPAND_SZ} {
		note := newPC(t, devqtest.New(t), "demo-note")
		note.SetUserPath(before, kind)
		check := func(want string) {
			t.Helper()
			if text, is := note.UserPath(); text != want || is != kind {
				t.Errorf("the PATH is %q of kind %d, want %q of kind %d", text, is, want, kind)
			}
		}
		says(t, note.RunProgram("", note.Download("1"), "install", "--role", "requester"), 0, "sign in again")
		note.devq("install")
		check(before + ";" + filepath.Dir(note.Installed()))
		note.devq("uninstall")
		check(before)

		// One that the user put there stays theirs.
		own := `%USERPROFILE%\.local\bin\;` + before
		note.SetUserPath(own, kind)
		note.ok("", note.Download("1"), "install", "--role", "requester")
		check(own)
		note.devq("uninstall")
		check(own)
	}
}
