package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Inspect returns the queue's store for a look that changes nothing here: unlike
// Open it makes no local copy.
func Inspect() (*Store, error) { return locate() }

// Reach asks the remote where the queue and the signs stand. It changes nothing.
func (s *Store) Reach() (string, error) {
	dir := s.repo
	if _, err := os.Stat(dir); err != nil {
		dir = os.TempDir() // there is no copy yet, and asking needs none
	}
	head, err := s.lookAt(dir)
	if err != nil {
		return "", s.unreachable(err, false)
	}
	return head, nil
}

// Snapshot reads only what is already here. Never fetch during doctor.
func (s *Store) Snapshot(head string) (*Queue, error) {
	if head != "" && !s.complete(head) {
		return nil, nil
	}
	files, err := s.files(head)
	if err != nil {
		return nil, err
	}
	return parse(files)
}

// LastRenewal reports the last extension of a running lease. A batch
// renewal changes each mate's file under the same commit. A new claim
// replaces that evidence, even if the keeper is the same.
func (s *Store) LastRenewal(id int) (time.Time, error) {
	out, err := s.git(nil, "log", "-1", "--format=%cI%n%s", s.head, "--", fileOf(id))
	if err != nil {
		return time.Time{}, err
	}
	at, subject, _ := strings.Cut(string(out), "\n")
	if !strings.HasPrefix(subject, "Renew the lease of request ") {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, strings.TrimSpace(at))
}

// OwnSign is the sign that this machine left last, from its own copy, or nil when
// the remote has none. It needs Reach first.
func (s *Store) OwnSign(name string) (*Sign, error) {
	commit := s.signs[name]
	if commit == "" {
		return nil, nil
	}
	data, err := s.git(nil, "cat-file", "blob", commit+":"+signFile)
	if err != nil {
		return nil, fmt.Errorf("the local copy of the queue does not have the last one: %w", err)
	}
	sign := new(Sign)
	if err := json.Unmarshal(data, sign); err != nil {
		return nil, fmt.Errorf("it cannot be read: %w", err)
	}
	return sign, nil
}

// CheckCopy says how the local copy is damaged. No copy is no damage: the next
// command makes one.
func (s *Store) CheckCopy() error {
	if _, err := os.Stat(s.repo); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	check := func() error {
		// Whatever the branch reaches must be whole. Loose ends are normal.
		if _, err := s.git(nil, "fsck", "--full", "--no-dangling", "--no-reflogs", "--no-progress"); err != nil {
			return fmt.Errorf("the local copy of the queue, %s, is damaged: %w", s.repo, err)
		}
		return nil
	}
	if check() == nil {
		return nil
	}
	// A devq at work may have been in the middle of a write.
	return s.locked(check)
}

// Rebuild replaces the local copy with a new one from the remote.
func (s *Store) Rebuild() error {
	return s.locked(func() error {
		home := filepath.Dir(s.repo)
		fresh := &Store{remote: s.remote, token: s.token}
		draft, err := os.MkdirTemp(home, "new-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(draft)
		fresh.repo = draft
		if _, err := fresh.git(nil, "init", "--quiet", "--bare", "--template=", "."); err != nil {
			return err
		}
		// Whole before it takes its place: a watcher at work goes on from the last
		// commit it has read.
		head, err := fresh.lookAt(draft)
		if err != nil {
			return s.unreachable(err, false)
		}
		if head != "" {
			if _, err := fresh.gitRemote("fetch", "--quiet", "--no-tags", "--no-write-fetch-head", s.remote, branch+":"+branch); err != nil {
				return s.unreachable(err, false)
			}
		}
		old := draft + "-old"
		if err := os.Rename(s.repo, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("another program uses the local copy of the queue, try again: %w", err)
		}
		if err := os.Rename(draft, s.repo); err != nil {
			return errors.Join(err, os.Rename(old, s.repo))
		}
		return os.RemoveAll(old)
	})
}
