package session

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/YgorPerez/devq/internal/seam"
)

// Busy says that another session has the device.
type Busy struct{ msg string }

func (e *Busy) Error() string { return e.msg }

// folder is where a session keeps its files on the device:
//
//	devq.lock    locked with flock while a session holds the device; never
//	             deleted, or two holders could lock two files of that name
//	devq.owner   who holds it
//	devq.undo    the commands that put the device back, last change first
//	devq.closed  its time is when the last session ended
//	devq.visit   its time is when another machine last asked who has the device
const folder = "/data/local/tmp/"

// lockScript holds the lock while the session speaks. Every line has to come
// within 15 seconds, since the device may not notice a lost network. When the
// session ends without a goodbye, however that happens, the device puts itself
// back. A session begins with "leftover"; one refused before that, because a
// person is there, leaves everything as it found it. Only the shell itself keeps descriptors 8 and 9: the lock ends with the
// last process that has them. They are opened on the block: mksh hides from other
// programs, flock too, what "exec 8>>file" opens.
const lockScript = `: devq-lock
trap '' HUP PIPE
cd ` + folder + ` || exit 1
command -v flock >/dev/null || { echo NOFLOCK; exit 1; }
undo() {
  [ -f devq.undo ] && sh devq.undo </dev/null >/dev/null 2>&1 8>&- 9>&-
  rm -f devq.undo
}
{
  flock -n 9 || { sleep 1; flock -n 9; } || { echo "BUSY $(cat devq.owner 2>/dev/null)"; exit 75; }
  OLD
  IFS= read -r -t 15 owner
  echo "$owner" >devq.owner
  echo LOCKED
  bye= began=
  while IFS= read -r -t 15 x; do
    case $x in
    monitor)
      command -v getevent >/dev/null || { echo NOINPUT; continue; }
      getevent -ql </dev/null 8>&- 9>&- &
      monitor=$!
      echo OK ;;
    ping)
      if [ "$monitor" ] && ! kill -0 "$monitor" 2>/dev/null; then echo NOINPUT; else echo PONG; fi ;;
    yield\ *) echo "${x#yield }" >devq.human || { echo FAILED; break; }
      [ -z "$began" ] || rm -f devq.undo
      bye=1; began=; rm -f devq.closed; echo OK; break ;;
    leftover) said=OK; [ -f devq.undo ] && said=LEFT; undo; began=1; echo $said ;;
    undo\ *) { echo "${x#undo }"; cat devq.undo 2>/dev/null || :; } >devq.new && mv devq.new devq.undo && echo OK ;;
    bye) bye=1; break ;;
    *) break ;;
    esac
  done
  [ -z "$monitor" ] || kill "$monitor" 2>/dev/null
  rm -f devq.owner
  if [ "$began" ]; then
    [ "$bye" ] && rm -f devq.undo || undo
    : >devq.closed
  fi
} 9>>devq.lock ALSO`

// visitScript marks a short visit, and visited says "VISIT" for 20 seconds after
// one, in which a session does not mind one more adb client.
const (
	visitScript = `: >` + folder + `devq.visit`
	visited     = `[ -e ` + folder + `devq.visit ] && [ $(($(date +%s) - $(stat -c %Y ` + folder + `devq.visit))) -lt 20 ] && echo VISIT || :`
)

const (
	pingEvery = 5 * time.Second
	// silence is how long the device may leave a ping unanswered. It is shorter
	// than the 15 seconds after which the device lets go: this side must know
	// first that it no longer holds the lock.
	silence = 12 * time.Second
)

// lock is the hold on one device.
type lock struct {
	*dialogue
	human   chan struct{}
	failed  chan struct{} // closed after publishing failure, independently of process exit
	failure error
	said    chan string  // the answers, without those to pings
	last    atomic.Int64 // when the device last said something, in Unix milliseconds
	busy    atomic.Bool  // it works on an order and answers nothing else
}

func (l *lock) reason(name string) string {
	if l.failure == connectionEnded {
		return fmt.Sprintf("the connection to %s dropped", name)
	}
	return name + ": " + l.failure.Error()
}

var connectionEnded = errors.New("the connection ended")

// listen passes on what the device says, until the lock ends.
func (l *lock) listen() {
	defer close(l.said)
	for line := range l.lines {
		l.last.Store(time.Now().UnixMilli())
		// Android shell input is injected above the kernel event devices.
		// Never log keys, coordinates or the raw event stream.
		if strings.HasPrefix(line, "/dev/input/") {
			fields := strings.Fields(line)
			if len(fields) >= 4 && ((fields[1] == "EV_KEY" && fields[3] == "DOWN") ||
				(fields[1] == "EV_ABS" && fields[2] == "ABS_MT_TRACKING_ID" && fields[3] != "ffffffff") ||
				(fields[1] == "EV_REL" && strings.HasPrefix(fields[2], "REL_"))) {
				select {
				case <-l.human:
				default:
					close(l.human)
				}
			}
			continue
		}
		if line == "NOINPUT" {
			l.failure = errors.New("physical input monitor failed")
			if !l.terminate() {
				l.failure = errors.New("physical input monitor failed; could not terminate connection")
			}
			// Release the remote shell even if Kill failed.
			if err := l.in.Close(); err != nil {
				l.failure = errors.Join(l.failure, errors.New("cannot close lock input"))
			}
			close(l.failed)
			for range l.lines {
			}
			return
		}
		if line != "PONG" {
			l.said <- line
		}
	}
	l.failure = connectionEnded
	close(l.failed)
}

// ping keeps the lock, and ends the connection when the device is silent.
func (l *lock) ping() {
	for {
		select {
		case <-l.failed:
			return
		case <-l.ended:
			return
		case <-time.After(pingEvery):
		}
		if !l.busy.Load() && time.Since(time.UnixMilli(l.last.Load())) > silence {
			l.cmd.Process.Kill()
			return
		}
		l.say("ping") // when it fails the lock ends too
	}
}

func (l *lock) terminate() bool {
	return seam.Get("DEVQ_FAIL_MONITOR_KILL") == "" && l.cmd.Process.Kill() == nil
}

// drop says goodbye and waits until the device let go.
func (l *lock) drop(now time.Time) error {
	var err error
	select {
	case <-l.human:
		err = l.order(fmt.Sprintf("yield %d", now.Unix()), 5*time.Second)
	default:
		l.say("bye")
	} // when it fails the lock has ended
	l.in.Close()
	select {
	case <-l.ended:
	case <-time.After(seam.Duration("DEVQ_LOCK_DROP_TIMEOUT", 10*time.Second, 10*time.Second)):
		if !l.terminate() {
			return errors.Join(err, errors.New("lock cleanup uncertain: cannot terminate connection"))
		}
		select {
		case <-l.ended:
		case <-time.After(time.Second):
			return errors.Join(err, errors.New("lock cleanup uncertain: connection did not close"))
		}
	}
	// Process exit closes lines. Let listen consume any buffered physical
	// events before the holder publishes the final reason.
	for range l.said {
	}
	return err
}

func (l *link) lock(owner string) (*lock, error) {
	old, also := ":", ""
	if l.device.OldLock != "" {
		old = "flock -n 8 || { echo 'BUSY an older program of ours'; exit 75; }"
		also = "8>>" + l.device.OldLock
	}
	d, err := l.talk(strings.NewReplacer("OLD", old, "ALSO", also).Replace(lockScript))
	if err != nil {
		return nil, err
	}
	err = d.say(owner)
	var said string
	if err == nil {
		said, err = d.answer(20 * time.Second)
	}
	if err == nil && said == "LOCKED" {
		k := &lock{dialogue: d, human: make(chan struct{}), failed: make(chan struct{}), said: make(chan string, 8)}
		k.last.Store(time.Now().UnixMilli())
		go k.listen()
		go k.ping()
		return k, nil
	}
	d.finish(5 * time.Second)
	if by, busy := strings.CutPrefix(said, "BUSY"); busy {
		return nil, &Busy{fmt.Sprintf("%s is held by %s", l.device.Name, strings.TrimSpace(by))}
	}
	if said == "NOFLOCK" {
		err = errors.New("it has no flock command")
	}
	return nil, fmt.Errorf("cannot lock %s: %w %s", l.device.Name, err, said)
}

// order sends a line and waits until the device has done it.
func (l *lock) order(line string, limit time.Duration) error {
	said, err := l.ask(line, limit)
	if err == nil && said != "OK" {
		err = fmt.Errorf("the device says %q", said)
	}
	return err
}

// ask sends a line and returns the device's answer.
func (l *lock) ask(line string, limit time.Duration) (string, error) {
	if strings.ContainsAny(line, "\r\n") {
		return "", errors.New("a line break cannot be sent to the device")
	}
	l.busy.Store(true)
	defer func() {
		l.last.Store(time.Now().UnixMilli())
		l.busy.Store(false)
	}()
	if err := l.say(line); err != nil {
		select {
		case <-l.failed:
			return "", l.failure
		default:
		}
		return "", errors.New("the connection ended")
	}
	select {
	case <-l.failed:
		// A successful yield replies OK and immediately closes the shell.
		if l.failure == connectionEnded && strings.HasPrefix(line, "yield ") {
			select {
			case reply, ok := <-l.said:
				if ok {
					return reply, nil
				}
			default:
			}
		}
		return "", l.failure
	case said, ok := <-l.said:
		select {
		case <-l.failed:
			if l.failure != connectionEnded {
				return "", l.failure
			}
		default:
		}
		if !ok {
			return "", errors.New("the connection ended")
		}
		return said, nil
	case <-time.After(limit):
		l.cmd.Process.Kill() // a late answer would be taken for the next one's
		return "", errors.New("the device does not answer")
	}
}
