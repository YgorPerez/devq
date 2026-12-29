package autostart

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"text/template"
	"unicode/utf16"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/guard"
)

// Name is the task's name in the Task Scheduler.
const Name = "devq-watch"

const taskFile = Name + ".xml" // in dirs.Settings, the task as it was made

// The second trigger starts the watcher again within 5 minutes after it ended for
// any reason. While it runs, IgnoreNew makes that trigger do nothing. The
// scheduler's own restarts only cover a task that could not start.
//
// Nothing here ends the task, because Windows would end a release that the watcher
// started with it. The watcher ends itself when install asks.
//
// conhost --headless gives the program a console that has no window.
var task = template.Must(template.New("").Funcs(template.FuncMap{"xml": escape}).Parse(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.3" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>Wakes the keepers of the test devices (devq watch). devq install made it, devq uninstall removes it.</Description></RegistrationInfo>
  <Triggers>
    <LogonTrigger><Enabled>true</Enabled><UserId>{{xml .User}}</UserId></LogonTrigger>
    <TimeTrigger><Repetition><Interval>PT5M</Interval><StopAtDurationEnd>false</StopAtDurationEnd></Repetition><StartBoundary>2026-01-01T00:00:00</StartBoundary><Enabled>true</Enabled></TimeTrigger>
  </Triggers>
  <Principals><Principal id="Author"><UserId>{{xml .User}}</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <Enabled>true</Enabled>
    <Hidden>true</Hidden>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author"><Exec><Command>{{xml .Conhost}}</Command><Arguments>--headless "{{xml .Program}}" watch</Arguments><WorkingDirectory>{{xml .Folder}}</WorkingDirectory></Exec></Actions>
</Task>
`))

func escape(s string) (string, error) {
	var out strings.Builder
	err := xml.EscapeText(&out, []byte(s))
	return out.String(), err
}

func environ() []string { return os.Environ() }

// Set makes the task, and says whether it differs from what was there.
func Set(program string) (changed bool, err error) {
	me, err := user.Current()
	if err != nil {
		return false, err
	}
	home, err := dirs.Settings()
	if err != nil {
		return false, err
	}
	var text bytes.Buffer
	if err := task.Execute(&text, map[string]string{
		"User": me.Uid, "Program": program, "Folder": home,
		"Conhost": filepath.Join(os.Getenv("SystemRoot"), "System32", "conhost.exe"),
	}); err != nil {
		return false, err
	}
	data := []byte{0xff, 0xfe} // schtasks reads UTF-16
	for _, unit := range utf16.Encode([]rune(text.String())) {
		data = append(data, byte(unit), byte(unit>>8))
	}
	path := filepath.Join(home, taskFile)
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) && Check() == nil {
		return false, nil
	}
	if err := guard.WriteFile(path, data, 0o600); err != nil {
		return false, err
	}
	if _, err := run("schtasks", "/create", "/tn", Name, "/xml", path, "/f"); err != nil {
		return false, errors.Join(err, os.Remove(path)) // so that the next call tries again
	}
	return true, nil
}

// Start starts the watcher now. It does nothing while one that the task started runs.
func Start() error {
	_, err := run("schtasks", "/run", "/tn", Name)
	return err
}

// Check says what keeps the task from starting the watcher.
func Check() error {
	out, err := run("schtasks", "/query", "/tn", Name, "/xml")
	if err != nil {
		return fmt.Errorf("%w (%w)", ErrMissing, err)
	}
	if strings.Contains(out, "<Enabled>false</Enabled>") {
		return fmt.Errorf("the task %s is turned off", Name)
	}
	return nil
}

// Remove removes the task and says whether there was one.
func Remove() (was bool, err error) {
	home, err := dirs.Settings()
	if err != nil {
		return false, err
	}
	path := filepath.Join(home, taskFile)
	// The exit code of a missing task is that of any failure, so its file tells.
	_, err = os.Stat(path)
	was = err == nil
	if _, err := run("schtasks", "/query", "/tn", Name); err == nil {
		was = true
		if _, err := run("schtasks", "/delete", "/tn", Name, "/f"); err != nil {
			return true, err
		}
	} else if errors.Is(err, exec.ErrNotFound) {
		return was, err // there is no schtasks
	}
	if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
		return was, err
	}
	return was, nil
}
