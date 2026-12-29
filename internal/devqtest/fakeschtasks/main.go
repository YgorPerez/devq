// Command fakeschtasks stands in for schtasks. It knows the calls devq makes,
// keeps one task in the file FAKE_SERVICE.xml and starts what the task says.
package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf16"

	"github.com/YgorPerez/devq/internal/devqtest/fakeservice"
)

type task struct {
	Principals struct {
		Principal struct{ UserId, LogonType, RunLevel string }
	}
	Triggers struct {
		LogonTrigger struct{ UserId string }
	}
	Actions struct {
		Exec struct{ Command, Arguments, WorkingDirectory string }
	}
}

func main() {
	fakeservice.Log()
	kept := fakeservice.Folder() + ".xml"
	args := os.Args[1:]
	if strings.Join(args, " ") == "/query /fo csv /nh" {
		if _, err := os.Stat(kept); err == nil {
			fmt.Println(`"\devq-watch","N/A","Ready"`)
		} else if !os.IsNotExist(err) {
			fakeservice.Fail(err)
		}
		return
	}
	if len(args) < 3 || args[1] != "/tn" || args[2] != "devq-watch" {
		fakeservice.Fail(fmt.Errorf("fakeschtasks does not know %q", args))
	}
	data, err := os.ReadFile(kept)
	if err != nil && args[0] != "/create" {
		fakeservice.Fail(errors.New("The system cannot find the file specified."))
	}
	switch call := strings.Join(append([]string{args[0]}, args[3:]...), " "); {
	case args[0] == "/create" && len(args) == 6 && args[3] == "/xml" && args[5] == "/f":
		text := decode(args[4])
		read(text)
		if err := os.WriteFile(kept, []byte(text), 0o600); err != nil {
			fakeservice.Fail(err)
		}
	case call == "/query":
		if why := os.Getenv("FAKE_SCHTASKS_QUERY_FAILS"); why != "" {
			fakeservice.Fail(errors.New(why))
		}
	case call == "/query /xml":
		fmt.Println(string(data))
	case call == "/delete /f":
		if err := os.Remove(kept); err != nil {
			fakeservice.Fail(err)
		}
	case call == "/run":
		t := read(string(data))
		program, is := strings.CutPrefix(t.Actions.Exec.Arguments, `--headless "`)
		program, rest, _ := strings.Cut(program, `"`)
		if !is || !strings.HasSuffix(t.Actions.Exec.Command, `\System32\conhost.exe`) {
			fakeservice.Fail(fmt.Errorf("this task would open a window: %+v", t.Actions.Exec))
		}
		fakeservice.Start(os.Environ(), program, strings.Fields(rest)...)
	default:
		fakeservice.Fail(fmt.Errorf("fakeschtasks does not know %q", args))
	}
}

// decode reads a UTF-16 file, the only kind schtasks takes for this header.
func decode(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		fakeservice.Fail(err)
	}
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xfe {
		fakeservice.Fail(errors.New("The task XML is malformed."))
	}
	var units []uint16
	for i := 2; i+1 < len(data); i += 2 {
		units = append(units, uint16(data[i])|uint16(data[i+1])<<8)
	}
	return string(utf16.Decode(units))
}

func read(text string) task {
	var t task
	if err := xml.Unmarshal([]byte(strings.Replace(text, `encoding="UTF-16"`, "", 1)), &t); err != nil {
		fakeservice.Fail(fmt.Errorf("The task XML is malformed: %w", err))
	}
	if p := t.Principals.Principal; p.LogonType != "InteractiveToken" || p.RunLevel != "LeastPrivilege" || p.UserId == "" || p.UserId != t.Triggers.LogonTrigger.UserId {
		fakeservice.Fail(fmt.Errorf("not a task for this user's own session: %+v", t))
	}
	return t
}
