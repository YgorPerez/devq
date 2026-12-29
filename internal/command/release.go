package command

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/filelock"
	"github.com/YgorPerez/devq/internal/guard"
	"github.com/YgorPerez/devq/internal/proc"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/store"
	"github.com/YgorPerez/devq/internal/t3"
)

const (
	releaseBranch  = "master"
	releaseLimit   = 6 * time.Hour // for one release; its own steps have shorter limits
	statusLimit    = 2 * time.Minute
	releaseOverdue = 2 * time.Hour // of a release that no machine takes, before the Owner hears of it
)

// releaseSettings say how this machine publishes Finder: with the command that
// its repository has for that, which holds the release lock.
type releaseSettings struct {
	Checkout string   `json:"checkout"` // of the repository, where the command runs
	Command  []string `json:"command"`  // status and publish <commit> <lock> are added to it
}

func (s *releaseSettings) check() error {
	if info, err := os.Stat(s.Checkout); err != nil {
		return fmt.Errorf("checkout: %w", err)
	} else if !info.IsDir() || !filepath.IsAbs(s.Checkout) {
		return errors.New("checkout must be the full path of a folder")
	}
	if len(s.Command) == 0 {
		return errors.New("command is empty")
	}
	if _, err := exec.LookPath(s.Command[0]); err != nil {
		return fmt.Errorf("command: %w", err)
	}
	return nil
}

func (s *releaseSettings) run(ctx context.Context, args ...string) *exec.Cmd {
	args = append(slices.Clone(s.Command[1:]), args...)
	cmd := exec.CommandContext(ctx, s.Command[0], args...)
	cmd.Dir, cmd.WaitDelay = s.Checkout, 5*time.Second
	return cmd
}

// published is what the release command's status says.
type published struct {
	Lock *struct {
		Who     string         `json:"who"`
		Version releaseVersion `json:"version"`
	} `json:"lock"`
	Teste   releaseVersion `json:"teste"`
	Estavel int            `json:"estavel"`
}

type releaseVersion struct {
	Code int    `json:"code"`
	Name string `json:"name"`
}

var versionName = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]{0,39}$`)

func (s *releaseSettings) status() (*published, error) {
	ctx, cancel := context.WithTimeout(context.Background(), statusLimit)
	defer cancel()
	cmd := s.run(ctx, "status")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := proc.StartTied(cmd); err != nil {
		return nil, fmt.Errorf("the release command: %w", err)
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("the release command's status: %w: %s", err, lastLine(stderr.String()))
	}
	p := new(published)
	if err := json.Unmarshal([]byte(lastLine(stdout.String())), p); err != nil { // pnpm prints lines before it
		return nil, fmt.Errorf("the release command's status: %w", err)
	}
	// The queue shows the version.
	if p.Lock != nil && !versionName.MatchString(p.Lock.Version.Name) {
		return nil, fmt.Errorf("the release command's status names no usable version: %q", p.Lock.Version.Name)
	}
	if p.Teste.Code == 0 || p.Estavel == 0 {
		return nil, errors.New("the release command's status does not say what is published")
	}
	return p, nil
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

const releaseLock = "release.lock" // in dirs.Settings, held by the devq release at work

// releaser makes the releases on this machine, one after the other.
type releaser struct {
	env
	settings   *watchSettings
	here, home string
}

// release makes every release that waits. The queue notes that a release was
// started before it starts, and nothing starts it again: when this process died
// in the middle, the next one finds out what is published and tells the Owner.
func release(e env, args []string) error {
	if _, err := parse(newFlags(), args); err != nil {
		return err
	}
	settings, err := readWatchSettings()
	if err != nil {
		return err
	}
	if settings == nil || settings.Release == nil {
		return fmt.Errorf("this machine makes no releases: its %s has no release", settingsFile)
	}
	if err := settings.check(); err != nil {
		return fmt.Errorf("%s: %w", settingsFile, err)
	}
	r := &releaser{env: e, settings: settings}
	if r.here, err = thisMachine(); err != nil {
		return err
	}
	if r.home, err = dirs.Settings(); err != nil {
		return err
	}
	err = filelock.Try(filepath.Join(r.home, releaseLock), func() error {
		for {
			if more, err := r.step(); err != nil || !more {
				return err
			}
		}
	})
	if errors.Is(err, filelock.ErrLocked) {
		return exitError{exitNothing, "another devq release runs on this machine"}
	}
	return err
}

// step does the next thing there is to do, or says that there is none.
func (r *releaser) step() (more bool, err error) {
	o, err := openQueue(r.env)
	if err != nil {
		return false, err
	}
	q, err := o.load()
	if err != nil {
		return false, err
	}
	var untold, waiting *request.Request
	for _, one := range q.Requests {
		mine := one.Releasing != nil && strings.EqualFold(one.Releasing.Machine, r.here)
		switch {
		case mine && one.Releasing.State == request.ReleaseRunning:
			// This process holds the lock file, so whoever ran it is gone.
			return true, r.record(o, one, r.outcome(one, "devq release was stopped in the middle."))
		case mine && !one.Releasing.Told && untold == nil:
			untold = one
		case one.Releasing != nil && one.Releasing.State == request.ReleaseWaiting && waiting == nil:
			waiting = one
		}
	}
	if untold != nil {
		return true, r.tell(o, untold)
	}
	if waiting != nil {
		return true, r.publish(o, waiting)
	}
	return false, nil
}

// ending is how a release ended. It is kept on this machine until the queue has
// it. The reason goes to the queue, so it is made of the texts here and of version
// codes only; what others said goes to the release's log.
type ending struct {
	State  request.ReleaseState `json:"state"`
	Reason string               `json:"reason"`
}

func (r *releaser) file(one *request.Request, kind string) string {
	return filepath.Join(r.home, fmt.Sprintf("release-%d.%s", one.ID, kind))
}

func (r *releaser) publish(o *opened, one *request.Request) error {
	version, why, err := r.refusal(one)
	if err != nil {
		return err // it goes on waiting
	}
	message := fmt.Sprintf("Release for request %d", one.ID)
	err = o.change(message, func(q *queue) error {
		now, err := q.Get(one.ID)
		if err != nil {
			return err
		}
		if err := now.TakeRelease(r.here, q.now); err != nil {
			return err
		}
		now.Releasing.Version, now.Releasing.Code = version.Name, version.Code
		if why != "" {
			now.Releasing.StartedAt = nil
			now.Releasing.State, now.Releasing.Reason, now.Releasing.EndedAt = request.ReleaseRefused, why, &q.now
		}
		one = now
		return nil
	})
	if err != nil || why != "" {
		return err
	}
	end := r.outcome(one, r.runPublish(one))
	data, err := json.Marshal(end)
	if err == nil {
		err = guard.WriteFile(r.file(one, "json"), data, 0o600)
	}
	if err != nil {
		fmt.Fprintln(r.stderr, "warning: how the release ended is not kept here:", err)
	}
	if o, err = openQueue(r.env); err != nil { // hours may have gone by
		return err
	}
	return r.record(o, one, end)
}

// refusal says why the release must not start, or which version it is.
func (r *releaser) refusal(one *request.Request) (version releaseVersion, why string, err error) {
	on, err := store.OnBranch(r.settings.Release.Checkout, releaseBranch, one.ReleaseCommit)
	if err != nil {
		return version, "", err
	}
	if !on {
		return version, fmt.Sprintf("the commit %s is not on %s", one.ReleaseCommit, releaseBranch), nil
	}
	now, err := r.settings.Release.status()
	switch {
	case err != nil:
		return version, "", err
	case now.Lock == nil:
		return version, "nobody holds the release lock: take it before the version goes up on " + releaseBranch, nil
	case now.Lock.Who != one.ReleaseLock:
		r.note(one, "the release lock belongs to %q", now.Lock.Who)
		return version, "another release holds the release lock", nil
	}
	return now.Lock.Version, "", nil
}

// note adds to the release's log, which stays on this machine.
func (r *releaser) note(one *request.Request, format string, args ...any) {
	log, err := r.openLog(one)
	if err == nil {
		_, err = fmt.Fprintf(log, "devq: "+format+"\n", args...)
		err = errors.Join(err, log.Close())
	}
	if err != nil {
		fmt.Fprintf(r.stderr, "warning: this is not in the log of the release for request %d (%v): %s\n", one.ID, err, fmt.Sprintf(format, args...))
	}
}

func (r *releaser) openLog(one *request.Request) (*os.File, error) {
	return os.OpenFile(r.file(one, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// runPublish runs the release command and says how it failed, or nothing. What
// the command prints stays on this machine, because it may name the server.
func (r *releaser) runPublish(one *request.Request) (failure string) {
	log, err := r.openLog(one)
	if err != nil {
		fmt.Fprintln(r.stderr, "the release has no log:", err)
		return "its log could not be opened, so the release command was not started."
	}
	defer log.Close()
	ctx, cancel := context.WithTimeout(context.Background(), releaseLimit)
	defer cancel()
	cmd := r.settings.Release.run(ctx, "publish", one.ReleaseCommit, one.ReleaseLock)
	cmd.Env = append(os.Environ(), "FINDER_RELEASE_NOTES="+strings.Join(one.ReleaseNotes, "\n"))
	cmd.Stdout, cmd.Stderr = log, log
	if err := proc.StartTied(cmd); err != nil {
		r.note(one, "the release command did not start: %v", err)
		return "the release command did not start."
	}
	if err := cmd.Wait(); ctx.Err() != nil {
		return fmt.Sprintf("the release command did not end in %d hours.", releaseLimit/time.Hour)
	} else if err != nil {
		r.note(one, "the release command ended with %v", err)
		return "the release command ended with an error."
	}
	return ""
}

// outcome is how a started release ended: as noted here, or by what is
// published now.
func (r *releaser) outcome(one *request.Request, failure string) ending {
	var noted ending
	if data, err := os.ReadFile(r.file(one, "json")); err == nil && json.Unmarshal(data, &noted) == nil {
		return noted
	}
	if failure == "" {
		return ending{State: request.ReleasePublished}
	}
	end := ending{request.ReleaseFailed, failure}
	now, err := r.settings.Release.status()
	if err != nil {
		r.note(one, "%v", err)
		end.Reason += " What is published is not known, because the release command's status fails too. Check teste and estavel."
		return end
	}
	has := func(channel string, code int) string {
		if code == one.Releasing.Code {
			return channel + " has the new version."
		}
		return fmt.Sprintf("%s does not have it and is at %d.", channel, code)
	}
	end.Reason += " " + has("teste", now.Teste.Code) + " " + has("estavel", now.Estavel)
	if now.Teste.Code == one.Releasing.Code && now.Estavel == one.Releasing.Code {
		end.State = request.ReleasePublished
	}
	switch {
	case now.Lock == nil:
	case now.Lock.Who == one.ReleaseLock:
		end.Reason += " The release lock is still held for this request."
	default:
		r.note(one, "the release lock belongs to %q", now.Lock.Who)
		end.Reason += " Another release holds the release lock now."
	}
	return end
}

func (r *releaser) record(o *opened, one *request.Request, end ending) error {
	err := o.change(fmt.Sprintf("The release for request %d is %s", one.ID, end.State), func(q *queue) error {
		now, err := q.Get(one.ID)
		if err != nil {
			return err
		}
		if now.Releasing == nil || now.Releasing.State != request.ReleaseRunning {
			return nil // an earlier push did arrive
		}
		now.Releasing.State, now.Releasing.Reason, now.Releasing.EndedAt = end.State, end.Reason, &q.now
		return nil
	})
	if err != nil {
		return err
	}
	if err := os.Remove(r.file(one, "json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// A subscribed waiter routes the outcome to the requester first. Keep the
// original Owner message for releases with no subscriber.
func (r *releaser) tell(o *opened, one *request.Request) error {
	end := one.Releasing
	what := "The release"
	if end.Version != "" {
		what = fmt.Sprintf("Finder %s (%d)", end.Version, end.Code)
	}
	var text string
	switch end.State {
	case request.ReleasePublished:
		text = fmt.Sprintf("%s is published in teste and estavel, as request %d asked after its device tests passed.", what, one.ID)
		if end.Reason != "" {
			text += " But " + end.Reason
		}
	case request.ReleaseRefused:
		text = fmt.Sprintf("The release for request %d was refused and nothing was published: %s.", one.ID, end.Reason)
	default:
		text = fmt.Sprintf("%s was not released completely for request %d: %s It is not tried again. The log is %s.", what, one.ID, end.Reason, r.file(one, "log"))
	}
	files, err := o.store.Read()
	if err != nil {
		return err
	}
	if files[subscription(one)] == nil {
		err = r.settings.server().Send(r.settings.Owner, fmt.Sprintf("For the Owner from the device queue on %s. %s", r.here, text))
		if err != nil && !errors.As(err, new(t3.Unsure)) {
			return fmt.Errorf("the message to the Owner about the release for request %d: %w", one.ID, err)
		}
	}
	return o.change(fmt.Sprintf("Release notification routed for request %d", one.ID), func(q *queue) error {
		now, err := q.Get(one.ID)
		if err == nil {
			now.Releasing.Told = true
		}
		return err
	})
}

// release runs devq release beside the passes when there is something for it. It
// is a process of its own, so that a restart of the watcher does not cut a
// release in two. Whether this machine serves the devices does not matter.
func (w *watcher) release(q *store.Queue) {
	mine := w.settings.Release != nil
	needed := false
	overdue := map[problem]bool{}
	for _, r := range q.Requests {
		if r.Releasing == nil {
			continue
		}
		waits := r.Releasing.State == request.ReleaseWaiting
		needed = needed || waits || !r.Releasing.Told && strings.EqualFold(r.Releasing.Machine, w.here)
		if waits && !mine && w.primary() {
			key := lateRelease.of(strconv.Itoa(r.ID))
			overdue[key] = true
			w.trouble(key, releaseOverdue, "The release that request %d asks for has waited for %d hours. Check that the machine that releases Finder is on and runs devq watch.", r.ID, releaseOverdue/time.Hour)
		}
	}
	for key := range w.state.Problems {
		if key.is(lateRelease) && !overdue[key] {
			w.solved(key)
		}
	}
	if !mine {
		return
	}
	select {
	case err := <-w.releasing: // blocks for ever while it is nil
		w.releasing = nil
		if err == nil {
			w.releasedAt = time.Time{}
			w.solved(releaseFails)
			break
		}
		w.log.printf("release: %v", err)
		w.trouble(releaseFails, undelivered, "devq release on this machine fails. Run it here and see why. It said: %v", err)
	default:
	}
	if now := w.now(); needed && w.releasing == nil && now.Sub(w.releasedAt).Abs() >= sendEvery {
		w.releasedAt = now
		done := make(chan error, 1)
		w.releasing = done
		if err := startRelease(filepath.Dir(w.path), done); err != nil {
			done <- err
		}
	}
}

// startRelease starts devq release and reports how it ends.
func startRelease(home string, done chan<- error) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// A file and no pipe, since it may outlive this process.
	said, err := os.Create(filepath.Join(home, "release.log"))
	if err != nil {
		return err
	}
	defer said.Close()
	cmd, err := proc.StartDetached(func() *exec.Cmd {
		cmd := exec.Command(self, "release")
		cmd.Stdout, cmd.Stderr = said, said
		return cmd
	})
	if err != nil {
		return err
	}
	go func() {
		err := cmd.Wait()
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == exitNothing {
			err = nil // one that an earlier watcher started still runs
		}
		if err != nil {
			text, _ := os.ReadFile(said.Name())
			err = fmt.Errorf("%w: %s", err, cmp.Or(oneLine(string(text)), "it said nothing"))
		}
		done <- err
	}()
	return nil
}
