package devqtest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Release is the release of an app that a machine can make: a checkout whose
// origin has a commit on master and one beside it, and a fake release command.
type Release struct {
	Master, Beside string // the commits
	Origin         string // the bare repository
	w              *World
	dir            string
}

// SetUpRelease lets the machine, which has the settings of a watcher, make
// releases. Version 1145 is published, and holder has the lock for 1146, unless
// it is empty.
func (m *Machine) SetUpRelease(holder string) *Release {
	w := m.w
	w.T.Helper()
	r := &Release{Origin: filepath.Join(w.dir, "app.git"), w: w, dir: filepath.Join(w.dir, "releases")}
	author, checkout := filepath.Join(w.dir, "author"), filepath.Join(w.dir, "app")
	w.git("init", "--quiet", "--bare", "--initial-branch", "master", r.Origin)
	w.git("clone", "--quiet", r.Origin, checkout) // before there is anything
	w.git("init", "--quiet", "--initial-branch", "master", author)
	commit := func(message string) string {
		w.T.Helper()
		w.git("-C", author, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "--quiet", "--allow-empty", "--message", message)
		return w.git("-C", author, "rev-parse", "HEAD")
	}
	r.Master = commit("1146")
	commit("later")
	w.git("-C", author, "push", "--quiet", r.Origin, "master")
	w.git("-C", author, "checkout", "--quiet", "-b", "beside")
	r.Beside = commit("not merged")
	w.git("-C", author, "push", "--quiet", r.Origin, "beside")
	w.git("-C", checkout, "fetch", "--quiet", "origin") // so that the checkout knows it

	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		w.T.Fatal(err)
	}
	r.Lock(holder)
	file := filepath.Join(m.home, "watch.json")
	settings := map[string]any{}
	data, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, &settings)
	}
	if err == nil {
		settings["release"] = map[string]any{"checkout": checkout, "command": []string{filepath.Join(binDir, exe("release")), r.dir}}
		data, err = json.Marshal(settings)
	}
	if err == nil {
		err = os.WriteFile(file, data, 0o600)
	}
	if err != nil {
		w.T.Fatal(err)
	}
	return r
}

// Lock puts version 1145 in both channels and gives the lock for 1146 to holder.
func (r *Release) Lock(holder string) {
	r.w.T.Helper()
	lock := "null"
	if holder != "" {
		lock = fmt.Sprintf(`{"who": %q, "since": "2026-12-28T10:00:00Z", "version": {"code": 1146, "name": "1.2.0-beta.67"}}`, holder)
	}
	r.put("state.json", fmt.Sprintf(`{"lock": %s, "teste": {"code": 1145, "name": "1.2.0-beta.66"}, "estavel": 1145}`, lock))
}

func (r *Release) put(name, content string) {
	r.w.T.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o600); err != nil {
		r.w.T.Fatal(err)
	}
}

// Mark sets one of the marks that fakerelease describes, and returns what
// removes it.
func (r *Release) Mark(name string) (remove func()) {
	r.w.T.Helper()
	r.put(name, "")
	return func() {
		r.w.T.Helper()
		if err := os.Remove(filepath.Join(r.dir, name)); err != nil {
			r.w.T.Fatal(err)
		}
	}
}

// Held waits until the release command is about to publish.
func (r *Release) Held() {
	r.w.T.Helper()
	Until(r.w.T, "the release command runs", func() bool {
		_, err := os.Stat(filepath.Join(r.dir, "held"))
		return err == nil
	})
}

// ReleaseCall is one call of the release command.
type ReleaseCall struct {
	Args      []string
	Notes, In string
}

// Published returns the calls that publish.
func (r *Release) Published() []ReleaseCall {
	r.w.T.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "calls.log"))
	if err != nil && !os.IsNotExist(err) {
		r.w.T.Fatal(err)
	}
	var calls []ReleaseCall
	for line := range strings.Lines(string(data)) {
		var one ReleaseCall
		if err := json.Unmarshal([]byte(line), &one); err != nil {
			r.w.T.Fatal(err)
		}
		if one.Args[0] == "publish" {
			calls = append(calls, one)
		}
	}
	return calls
}
