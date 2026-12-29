package test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// block is a fenced block of a text: a request, then the command that submits it.
var block = regexp.MustCompile("(?s)```(json|sh)\n(.*?)```")

func TestSubmitAcceptsEachExampleOfTheRequestGuide(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.GitHub()
	m := w.Machine("demo-note")
	guide := m.OK("help", "request")
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "app.apk"), apk(t, "guide"), 0o600); err != nil {
		t.Fatal(err)
	}
	var requests []map[string]any
	example := ""
	for _, b := range block.FindAllStringSubmatch(guide, -1) {
		if b[1] == "json" {
			example = b[2]
			continue
		}
		args := strings.Fields(b[2])
		if example == "" || len(args) < 3 || args[1] != "submit" {
			continue
		}
		args[2] = "-"
		for i, arg := range args {
			if arg == "app.apk" {
				args[i] = filepath.Join(folder, arg)
			}
		}
		id := strings.TrimSpace(m.OKInput(example, args[1:]...))
		requests = append(requests, show(t, m, id))
		example = ""
	}
	if len(requests) != 5 {
		t.Fatalf("the guide submits %d examples, want 5: a check, a measurement, trial and error, two devices, a release", len(requests))
	}
	for i, field := range map[int]string{1: "quiet", 2: "follows", 3: "second_device", 4: "release_commit"} {
		if requests[i][field] == nil {
			t.Errorf("example %d has no %s", i+1, field)
		}
	}
	for i, r := range requests {
		if r["apps"] == nil {
			t.Errorf("example %d does not name the apps it opens", i+1)
		}
	}
}

// Each command the playbook names must exist, or a keeper with an empty context
// is lost.
func TestThePlaybookNamesOnlyCommandsThatExist(t *testing.T) {
	t.Parallel()
	m := devqtest.New(t).Machine("WIN")
	playbook, commands := m.OK("help", "keeper"), m.OK("help")
	named := map[string]bool{}
	for _, call := range regexp.MustCompile(`devq ((?:session )?[a-z][a-z-]*)`).FindAllStringSubmatch(playbook, -1) {
		named[call[1]] = true
		what := strings.TrimPrefix(call[1], "session ")
		if what == call[1] && what != "help" && !strings.Contains(commands, "\n  devq "+what+" ") && !strings.Contains(commands, "\n  devq "+what+"\n") {
			t.Errorf("there is no devq %s", call[1])
		}
		if what != call[1] && !regexp.MustCompile(`(\| |devq session )`+what+` <`).MatchString(commands) {
			t.Errorf("there is no devq %s", call[1])
		}
	}
	for _, needed := range []string{"in-use", "next", "renew", "download", "pause", "finish",
		"session open", "session begin", "session end", "session exec", "session set", "session clear", "session did", "session close"} {
		if !named[needed] {
			t.Errorf("the playbook does not name devq %s", needed)
		}
	}
}

func TestHelpOfOneTopicOrCommand(t *testing.T) {
	t.Parallel()
	m := devqtest.New(t).Machine("WIN")
	contains(t, m.OK("help"), "devq help keeper", "devq help request")
	contains(t, m.OK("help", "wait"), "devq wait <id>")
	refused(t, m.Run("help", "nothing"), 2, `"nothing"`, "keeper", "request")
}
