package command

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/filelock"
	"github.com/YgorPerez/devq/internal/files"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/taildrop"
)

// keptFor is how long the machine that ran a test keeps the files after the
// requester has them.
const keptFor = 7 * 24 * time.Hour

const sentFile = "sent.json" // in a request's kept folder

var plainExtension = regexp.MustCompile(`^\.[a-z0-9]{1,5}$`)

// describeResults lists the files of a result under names that tell nothing,
// because the queue is on GitHub: file-1.mp4, file-2.txt. The texts that go to
// the queue must not name them either. earlier are the files of the blocks before.
func describeResults(earlier []request.File, machine string, paths []string, texts ...string) ([]request.File, error) {
	var list []request.File
	for i, path := range paths {
		f, err := files.Describe(path)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(slices.Concat(earlier, list), func(other request.File) bool { return other.SHA256 == f.SHA256 }) {
			return nil, usageError("%s is given twice", path)
		}
		own := strings.ToLower(f.Name)
		f.Name = fmt.Sprintf("file-%d", len(earlier)+i+1)
		f.Machine = machine
		if ext := filepath.Ext(own); plainExtension.MatchString(ext) {
			f.Name += ext
		}
		for _, text := range texts {
			if own != f.Name && strings.Contains(strings.ToLower(text), own) {
				return nil, usageError("the result or the reason names %s, but names may be private: call it %s", path, f.Name)
			}
		}
		list = append(list, f)
	}
	return list, nil
}

// keep copies the files of a result to devq's own folder, where they are named
// by their SHA-256. undo removes what it added.
func keep(id int, paths []string, list []request.File) (undo func() error, err error) {
	dir, err := folderOf(keptDir, id)
	if err != nil {
		return nil, err
	}
	var added []string
	undo = func() error {
		var errs []error
		for _, path := range added {
			errs = append(errs, os.Remove(path))
		}
		if left, err := os.ReadDir(dir); err == nil && len(left) == 0 {
			errs = append(errs, os.Remove(dir))
		}
		return errors.Join(errs...)
	}
	for i, f := range list {
		f.Name = f.SHA256
		have, err := files.Has(dir, f)
		if err == nil && !have {
			if err = saveFile(dir, f, paths[i]); err == nil {
				added = append(added, filepath.Join(dir, f.Name))
			}
		}
		if err != nil {
			return nil, errors.Join(fmt.Errorf("cannot keep %s: %w", paths[i], err), undo())
		}
	}
	return undo, nil
}

// refusedResult keeps what a keeper hands in for a request that it no longer
// holds, and adds to the refusal where that is. Any other error stays as it is.
func refusedResult(id int, refusal error, paths []string, result json.RawMessage) error {
	if !errors.As(refusal, new(request.NotHeld)) || len(paths) == 0 && result == nil {
		return refusal
	}
	dir, err := folderOf(refusedDir, id)
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil && result != nil {
		err = os.WriteFile(filepath.Join(dir, "result.json"), result, 0o600)
	}
	if err == nil {
		var list []request.File
		list, err = describeResults(nil, "", paths)
		for i, f := range list {
			err = errors.Join(err, saveFile(dir, f, paths[i]))
		}
	}
	if err != nil {
		return errors.Join(refusal, fmt.Errorf("and what you handed in could not be kept: %w", err))
	}
	return fmt.Errorf("%w. What you handed in is kept for a week in %s", refusal, dir)
}

// cleanRefused deletes what refusedResult kept a week ago.
func cleanRefused(now time.Time) error {
	one, err := folderOf(refusedDir, 0)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Dir(one))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, entry := range entries {
		if info, statErr := entry.Info(); statErr == nil && now.Sub(info.ModTime()) > keptFor {
			err = errors.Join(err, os.RemoveAll(filepath.Join(filepath.Dir(one), entry.Name())))
		}
	}
	return err
}

func saveFile(dir string, f request.File, from string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	return errors.Join(files.Save(dir, f, in), in.Close())
}

// sent is what this machine has sent of one result, and for which question.
type sent struct {
	Machine string          `json:"machine"`
	AskedAt time.Time       `json:"asked_at"`
	Files   map[string]bool `json:"files"` // by SHA-256
}

func send(e env, args []string) error {
	var ids []int
	named := len(args) > 0
	if now, err := clock.Now(); err != nil {
		return err
	} else if err := cleanRefused(now); err != nil {
		fmt.Fprintln(e.stderr, "warning: old refused results stay here:", err)
	}
	if named {
		id, err := parseID(newFlags(), args)
		if err != nil {
			return err
		}
		ids = []int{id}
	} else {
		all, err := folderOf(keptDir, 0)
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(filepath.Dir(all))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if id, err := strconv.Atoi(entry.Name()); err == nil {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
	}
	if len(ids) == 0 {
		return nil
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	q, err := o.load()
	if err != nil {
		return err
	}
	var failed []error
	offline := true // is the only reason so far
	for _, id := range ids {
		r, err := q.Get(id)
		if err == nil && named && len(r.ResultFiles) == 0 {
			err = fmt.Errorf("the result of request %d has no files", id)
		}
		if err == nil {
			err = o.sendResult(r)
		}
		if err != nil {
			failed = append(failed, err)
			offline = offline && errors.As(err, new(taildrop.Offline))
		}
	}
	if len(failed) > 0 && offline {
		return exitError{exitNothing, errors.Join(failed...).Error()}
	}
	return errors.Join(failed...)
}

// sendResult sends the files of a closed request that this machine has kept
// and not yet sent to where they are wanted.
func (o *opened) sendResult(r *request.Request) error {
	d := r.Delivery
	if d == nil || d.Machine == "" {
		return nil // not closed yet, or nobody has said where to
	}
	dir, err := folderOf(keptDir, r.ID)
	if err != nil {
		return err
	}
	if d.DeliveredAt != nil {
		if o.now.Sub(*d.DeliveredAt) < keptFor {
			return nil
		}
		return errors.Join(os.RemoveAll(dir), os.RemoveAll(dir+".lock"))
	}
	here, err := thisMachine()
	if err != nil {
		return err
	}
	if strings.EqualFold(d.Machine, here) {
		return nil // fetch finds them in this folder
	}
	ours := filesOn(r, here)
	if len(ours) == 0 {
		return nil
	}
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("the files of request %d are not on this machine: %w", r.ID, err)
	}
	return filelock.Try(dir+".lock", func() error { return o.sendLocked(r, ours, dir) })
}

// filesOn are the files of the result that this machine has.
func filesOn(r *request.Request, machine string) []request.File {
	return slices.DeleteFunc(slices.Clone(r.ResultFiles), func(f request.File) bool { return !strings.EqualFold(f.Machine, machine) })
}

func (o *opened) sendLocked(r *request.Request, ours []request.File, dir string) error {
	record := filepath.Join(dir, sentFile)
	var before sent
	if data, err := os.ReadFile(record); err == nil {
		if err := json.Unmarshal(data, &before); err != nil {
			fmt.Fprintf(o.stderr, "warning: %s cannot be read, so all files are sent again: %v\n", record, err)
			before = sent{}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	d := r.Delivery
	if before.Machine != d.Machine || !before.AskedAt.Equal(d.AskedAt) || before.Files == nil {
		before = sent{d.Machine, d.AskedAt, map[string]bool{}}
	}
	left := slices.DeleteFunc(slices.Clone(ours), func(f request.File) bool { return before.Files[f.SHA256] })
	if len(left) == 0 {
		return nil
	}
	failed := func(err error) error {
		return fmt.Errorf("%d of %d files of request %d stay here, retry with devq send %d: %w",
			len(left), len(ours), r.ID, r.ID, err)
	}
	to, err := taildrop.Find(d.Machine)
	if err != nil {
		return failed(err)
	}
	for len(left) > 0 {
		f := left[0]
		if err := to.Send(filepath.Join(dir, f.SHA256), taildrop.Name(r.ID, f.SHA256)); err != nil {
			return failed(fmt.Errorf("%s: %w", f.Name, err))
		}
		left = left[1:]
		before.Files[f.SHA256] = true
		data, err := json.Marshal(before)
		if err == nil {
			err = os.WriteFile(record, data, 0o600)
		}
		if err != nil {
			return fmt.Errorf("%s was sent, but this machine cannot remember it: %w", f.Name, err)
		}
	}
	_, err = fmt.Fprintf(o.stdout, "Sent the files of request %d to %s.\n", r.ID, d.Machine)
	return err
}

// fetch measures its patience with the real clock, not the queue's.
func fetch(e env, args []string) error {
	flags := newFlags()
	to := flags.String("to", "", "")
	every := flags.Duration("every", 5*time.Second, "")
	limit := flags.Duration("limit", 2*time.Minute, "")
	again := flags.Bool("again", false, "")
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	if *every <= 0 || *limit <= 0 {
		return usageError("--every and --limit must be more than zero")
	}
	o, r, err := getRequest(e, newFlags(), []string{strconv.Itoa(id)})
	if err != nil {
		return err
	}
	if !r.State.Closed() {
		return fmt.Errorf("request %d is still %s: wait for it with devq wait %d", id, r.State, id)
	}
	if len(r.ResultFiles) == 0 {
		fmt.Fprintf(e.stderr, "The result of request %d has no files.\n", id)
		return nil
	}
	here, err := thisMachine()
	if err != nil {
		return err
	}
	dir, err := target(*to, receivedDir, id)
	if err != nil {
		return err
	}
	var missing []request.File
	for _, f := range r.ResultFiles {
		if have, err := files.Has(dir, f); err != nil {
			return err
		} else if !have {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		kept, err := folderOf(keptDir, id)
		if err != nil {
			return err
		}
		var elsewhere []request.File
		for _, f := range missing {
			if !strings.EqualFold(f.Machine, here) {
				elsewhere = append(elsewhere, f)
				continue
			}
			err := saveFile(dir, f, filepath.Join(kept, f.SHA256))
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("this machine ran request %d but no longer has %s: %w", id, f.Name, err)
			}
			if err != nil {
				return fmt.Errorf("cannot copy %s: %w", f.Name, err)
			}
		}
		if len(elsewhere) > 0 {
			if err := o.receive(r, here, dir, elsewhere, *every, *limit, *again); err != nil {
				return err
			}
		}
	}
	if r.Delivery == nil || r.Delivery.DeliveredAt == nil || !strings.EqualFold(r.Delivery.Machine, here) {
		// Fetch may have waited for the sender. Date the receipt only after
		// all files have arrived and passed verification.
		o.now, err = clock.Now()
		if err != nil {
			return err
		}
		err = o.change(fmt.Sprintf("Files of request %d are delivered", id), func(q *queue) error {
			r, err := q.Get(id)
			if err != nil {
				return err
			}
			if r.Delivery == nil || !strings.EqualFold(r.Delivery.Machine, here) {
				r.Delivery = &request.Delivery{Machine: here, AskedAt: q.now}
			}
			if r.Delivery.DeliveredAt == nil {
				r.Delivery.DeliveredAt = &q.now
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("the files are in %s, but the queue does not know it, run the command again: %w", dir, err)
		}
	}
	return e.printPaths(dir, r.ResultFiles)
}

// receive takes the missing files out of this machine's inbox as they arrive,
// and asks the other machine for them when it does not send them by itself.
func (o *opened) receive(r *request.Request, here, dir string, missing []request.File, every, limit time.Duration, again bool) error {
	d := r.Delivery
	ask := again || d == nil || d.DeliveredAt != nil || !strings.EqualFold(d.Machine, here)
	for start := time.Now(); ; {
		arrived, err := taildrop.List(r.ID)
		if err != nil {
			return err
		}
		var left []request.File
		for _, f := range missing {
			got, damaged, err := take(f, arrived, dir)
			if damaged {
				fmt.Fprintf(o.stderr, "%s arrived damaged and is asked for again\n", f.Name)
				ask = true
			}
			if err != nil {
				return fmt.Errorf("cannot take %s: %w", f.Name, err)
			}
			if !got {
				left = append(left, f)
			}
		}
		if missing = left; len(missing) == 0 {
			return nil
		}
		if ask {
			if err := o.askFor(r.ID, here); err != nil {
				return err
			}
			ask = false
		}
		if time.Since(start) >= limit {
			var late []string
			for _, f := range missing {
				late = append(late, f.Name+" from "+f.Machine)
			}
			return exitError{exitLimit, fmt.Sprintf("%d of %d files have not arrived after %v: %s. A machine sends its own when both are online: "+
				"run the command again later, or with --again if one was sent and got lost", len(missing), len(r.ResultFiles), limit, strings.Join(late, ", "))}
		}
		time.Sleep(min(every, max(0, limit-time.Since(start))))
	}
}

// askFor tells the machine that has the files to send them here, even when it
// has done so before.
func (o *opened) askFor(id int, here string) error {
	return o.change(fmt.Sprintf("Ask for the files of request %d", id), func(q *queue) error {
		r, err := q.Get(id)
		if err != nil {
			return err
		}
		at := q.now
		if d := r.Delivery; d != nil && !at.After(d.AskedAt) {
			at = d.AskedAt.Add(time.Second)
		}
		r.Delivery = &request.Delivery{Machine: here, AskedAt: at}
		return nil
	})
}

// take moves one file out of the inbox. A copy that is too short may still be
// arriving and stays.
func take(want request.File, arrived []taildrop.Arrived, dir string) (got, damaged bool, err error) {
	var spent []taildrop.Arrived
	for _, a := range arrived {
		if a.SHA256 != want.SHA256 || a.Size < want.Size {
			continue
		}
		spent = append(spent, a)
		if got {
			continue
		}
		content, err := a.Open()
		if err != nil {
			return false, damaged, err
		}
		err = errors.Join(files.Save(dir, want, content), content.Close())
		var bad files.Damaged
		switch {
		case err == nil:
			got = true
		case errors.As(err, &bad):
			damaged = true
		default:
			return false, damaged, err
		}
	}
	for _, a := range spent {
		err = errors.Join(err, a.Remove())
	}
	return got, damaged && !got, err
}
