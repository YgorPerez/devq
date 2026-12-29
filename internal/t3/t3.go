// Package t3 sends messages to threads of the T3 Code server on this machine,
// through its command line. The ids of the threads are secrets: no error or log
// shows one.
package t3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/proc"
)

// Server is a T3 Code server on this machine.
type Server struct {
	Program string // the full path of t3
	Base    string // its data folder, which tells two servers apart
}

// Unsure says that the message may have arrived.
type Unsure struct{ err error }

func (u Unsure) Error() string { return "the message may have arrived: " + u.err.Error() }

const sendLimit = time.Minute

// threadID allows the colons of a thread that an agent started, as in
// "mcp:launch:4add0d82". It keeps out what cmd would expand on Windows.
var threadID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_-]*$`)

// Check says what keeps the server from being called, before any call.
func (s Server) Check() error {
	var problems []error
	if _, err := exec.LookPath(s.Program); err != nil {
		problems = append(problems, fmt.Errorf("the t3 program: %w", err))
	}
	// On Windows t3 is a batch file, whose arguments cmd would expand.
	if s.Base == "" || strings.ContainsAny(s.Base, "\"%!&|<>^\r\n") {
		problems = append(problems, errors.New("the T3 folder is missing or holds a character that cannot be passed on"))
	}
	return errors.Join(problems...)
}

// CheckThread refuses what is no id, without repeating it.
func CheckThread(id string) error {
	if !threadID.MatchString(id) {
		return errors.New("is not the id of a T3 thread")
	}
	return nil
}

// Send gives the thread a message that starts a fresh session. T3 queues it
// behind what the thread is doing. Without a fresh session, a thread that waits
// for the answer to a question would take the message for it.
//
// T3 does not notice a repeated message. After an Unsure, do not repeat it.
func (s Server) Send(thread, message string) error {
	ctx, cancel := context.WithTimeout(context.Background(), sendLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Program, "thread", "send", "--fresh", "--json", "--base-dir", s.Base, thread, "-")
	cmd.Stdin = strings.NewReader(message)
	cmd.WaitDelay = time.Second
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &said
	proc.Hide(cmd)
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return Unsure{fmt.Errorf("t3 gave no answer in %v", sendLimit)}
	}
	return fmt.Errorf("t3 refused the message: %w: %s", err, tidy(said.String(), thread))
}

// tidy is what t3 said, short and without the thread's id.
func tidy(said, thread string) string {
	text := strings.Join(strings.Fields(said), " ")
	text = strings.ReplaceAll(text, thread, "<thread>")
	if len(text) > 500 {
		text = text[:500] + "..."
	}
	return text
}

// KnowsFresh says whether this t3 can start a fresh session in a thread. It only
// reads the program's help.
func (s Server) KnowsFresh() (bool, error) {
	out, said, err := s.ask("thread", "send", "--help")
	if strings.Contains(out+said, "--fresh") {
		return true, nil
	}
	if out == "" && err != nil {
		return false, fmt.Errorf("t3 does not work: %w: %s", err, tidy(said, "\x00"))
	}
	return false, nil
}

// HasThread asks the server for the thread. It changes and sends nothing.
func (s Server) HasThread(thread string) error {
	_, said, err := s.ask("thread", "show", "--json", "--messages", "1", "--base-dir", s.Base, thread)
	if err != nil {
		return fmt.Errorf("t3 does not show it: %w: %s", err, tidy(said, thread))
	}
	return nil
}

// Runs asks the server which model works in the thread, and how hard. It changes
// nothing.
func (s Server) Runs(thread string) (model, effort string, err error) {
	out, said, err := s.ask("thread", "configure", "--json", "--base-dir", s.Base, thread)
	if err != nil {
		return "", "", fmt.Errorf("t3 does not say it: %w: %s", err, tidy(said, thread))
	}
	var is struct {
		Model   string
		Options []struct {
			ID    string
			Value any
		}
	}
	if err := json.Unmarshal([]byte(out), &is); err != nil || is.Model == "" {
		return "", "", errors.New("t3 answers without a model")
	}
	for _, o := range is.Options {
		if o.ID == "effort" {
			effort = fmt.Sprint(o.Value)
		}
	}
	return is.Model, effort, nil
}

// ask runs t3. What it prints may hold messages of a thread, so nobody prints out.
func (s Server) ask(args ...string) (out, said string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), sendLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Program, args...)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	proc.Hide(cmd)
	if err = cmd.Run(); err != nil && ctx.Err() != nil {
		err = fmt.Errorf("no answer in %v", sendLimit)
	}
	return stdout.String(), stderr.String(), err
}
