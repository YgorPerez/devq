package command

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	logSize   = 1 << 20   // of watch.log, before it becomes watch.log.old
	sayAgain  = time.Hour // until a line that repeats is written again
	timeStamp = "2006-01-02 15:04:05"
)

// watchLog writes the watcher's lines to a file and to stdout. A failure that
// repeats at every pass is written once an hour.
type watchLog struct {
	mu   sync.Mutex
	path string
	out  io.Writer
	now  func() time.Time
	said map[string]time.Time
}

func (l *watchLog) printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	line := strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ")
	if last, is := l.said[line]; is && now.Sub(last).Abs() < sayAgain {
		return
	}
	for old, at := range l.said {
		if now.Sub(at).Abs() >= sayAgain {
			delete(l.said, old)
		}
	}
	l.said[line] = now
	line = now.Format(timeStamp) + " " + line + "\n"
	io.WriteString(l.out, line) // nobody may be there to read it
	if err := l.append(line); err != nil {
		fmt.Fprintln(os.Stderr, "devq watch: cannot write its log:", err)
	}
}

func (l *watchLog) append(line string) error {
	if info, err := os.Stat(l.path); err == nil && info.Size() > logSize {
		if err := os.Rename(l.path, l.path+".old"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Write logs what a command inside the watcher prints.
func (l *watchLog) Write(p []byte) (int, error) {
	for line := range strings.Lines(string(p)) {
		if strings.TrimSpace(line) != "" {
			l.printf("%s", line)
		}
	}
	return len(p), nil
}
