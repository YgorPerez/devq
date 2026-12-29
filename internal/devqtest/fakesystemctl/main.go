// Command fakesystemctl stands in for "systemctl --user". Like the real one it
// starts a service as it was at the last daemon-reload, with that service's own
// PATH. The file FAKE_SERVICE.loaded holds that copy.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/YgorPerez/devq/internal/devqtest/fakeservice"
)

const name = "devq-watch.service"

func main() {
	fakeservice.Log()
	loaded, enabled := fakeservice.Folder()+".loaded", fakeservice.Folder()+".enabled"
	unit := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "systemd", "user", name)
	switch call := strings.Join(os.Args[1:], " "); call {
	case "--user daemon-reload":
		data, err := os.ReadFile(unit)
		if errors.Is(err, os.ErrNotExist) {
			err = os.Remove(loaded)
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		} else if err == nil {
			err = os.WriteFile(loaded, data, 0o600)
		}
		if err != nil {
			fakeservice.Fail(err)
		}
	case "--user enable " + name:
		service(loaded)
		if err := os.WriteFile(enabled, nil, 0o600); err != nil {
			fakeservice.Fail(err)
		}
	case "--user is-enabled " + name:
		if _, err := os.Stat(enabled); err != nil {
			fmt.Println("disabled")
			os.Exit(1)
		}
		fmt.Println("enabled")
	case "--user disable --now " + name:
		if err := os.Remove(enabled); err != nil && !errors.Is(err, os.ErrNotExist) {
			fakeservice.Fail(err)
		}
	case "--user start " + name:
		s := service(loaded)
		program := words(s["ExecStart"], true)
		env := os.Environ()
		for _, v := range words(s["Environment"], false) {
			env = append(env, v)
		}
		if s["Restart"] != "always" || len(program) != 2 {
			fakeservice.Fail(fmt.Errorf("bad unit file setting: %v", s))
		}
		if s["KillMode"] != "process" {
			fakeservice.Fail(errors.New("with this KillMode the end of the watcher ends all that it started"))
		}
		fakeservice.Start(env, program[0], program[1:]...)
	default:
		fakeservice.Fail(fmt.Errorf("fakesystemctl does not know %q", call))
	}
}

func service(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		fakeservice.Fail(fmt.Errorf("Unit %s not found.", name))
	}
	settings := map[string]string{}
	for line := range strings.Lines(string(data)) {
		if key, value, is := strings.Cut(strings.TrimSpace(line), "="); is {
			settings[key] = value
		}
	}
	return settings
}

// words splits a value the way systemd does.
func words(value string, command bool) []string {
	var all []string
	var word strings.Builder
	quoted, started := false, false
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case c == '\\' && i+1 < len(value):
			i++
			word.WriteByte(value[i])
		case c == '%' || c == '$' && command:
			i++
			if i >= len(value) || value[i] != c {
				fakeservice.Fail(fmt.Errorf("a bare %c in %s", c, value))
			}
			word.WriteByte(c)
		case c == '"':
			quoted, started = !quoted, true
		case c == ' ' && !quoted:
			if started || word.Len() > 0 {
				all = append(all, word.String())
			}
			word.Reset()
			started = false
		default:
			word.WriteByte(c)
		}
	}
	if started || word.Len() > 0 {
		all = append(all, word.String())
	}
	return all
}
