package session

import (
	"bufio"
	"errors"
	"io"
	"os/exec"
	"strings"
	"time"
)

// dialogue is a script that runs on the device while it is spoken to.
type dialogue struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan string   // what it says; closed at the end
	ended chan struct{} // closed when it ended
}

func (d *dialogue) read(out io.Reader) {
	s := bufio.NewScanner(out)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		d.lines <- strings.TrimRight(s.Text(), "\r")
	}
	close(d.lines)
	d.cmd.Wait() // how it ended says no more than that it did
	close(d.ended)
}

func (d *dialogue) say(line string) error {
	_, err := io.WriteString(d.in, line+"\n")
	return err
}

// answer returns the next line.
func (d *dialogue) answer(limit time.Duration) (string, error) {
	select {
	case line, ok := <-d.lines:
		if !ok {
			return "", errors.New("the connection ended")
		}
		return line, nil
	case <-time.After(limit):
		return "", errors.New("the device does not answer")
	}
}

// finish closes the script's input and waits for its end, or ends the
// connection to it.
func (d *dialogue) finish(limit time.Duration) bool {
	d.in.Close()
	clean := true
	late := time.After(limit)
	for {
		select {
		case _, ok := <-d.lines:
			if !ok {
				<-d.ended
				return clean
			}
		case <-late:
			clean = false
			d.cmd.Process.Kill()
		}
	}
}
