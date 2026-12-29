// Package clock tells the time. Tests fix it with DEVQ_NOW: a time, or @ and the
// file that holds it, which moves the clock of processes that already run.
package clock

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/YgorPerez/devq/internal/seam"
)

// Now returns the time in UTC, to the second.
func Now() (time.Time, error) {
	fixed := seam.Get("DEVQ_NOW")
	if fixed == "" {
		return time.Now().UTC().Truncate(time.Second), nil
	}
	if file, is := strings.CutPrefix(fixed, "@"); is {
		data, err := os.ReadFile(file)
		if err != nil {
			return time.Time{}, fmt.Errorf("the test's clock: %w", err)
		}
		fixed = string(data)
	}
	now, err := time.Parse(time.RFC3339, fixed)
	if err != nil {
		return time.Time{}, fmt.Errorf("the test's clock is not a time like 2026-12-28T12:00:00Z: %w", err)
	}
	return now.UTC(), nil
}

// Lap returns a function that says how much time went by since its last call. It
// does not see a clock that somebody sets.
func Lap() (func() time.Duration, error) {
	if seam.Get("DEVQ_NOW") == "" {
		last := time.Now()
		return func() time.Duration {
			now := time.Now()
			lap := now.Sub(last)
			last = now
			return lap
		}, nil
	}
	now, err := Running()
	if err != nil {
		return nil, err
	}
	last := now()
	return func() time.Duration {
		at := now()
		lap := at.Sub(last)
		last = at
		return lap
	}, nil
}

// Sleep pauses this process. With a clock in a file it writes to <file>.asleep
// until when it sleeps, and goes on once a test has moved the clock that far. It
// ends early when enough says so, which it asks about once a second.
func Sleep(d time.Duration, enough func() bool) error {
	file, is := strings.CutPrefix(seam.Get("DEVQ_NOW"), "@")
	if !is {
		for ; d > 0 && !enough(); d -= time.Second {
			time.Sleep(min(d, time.Second))
		}
		return nil
	}
	now, err := Running()
	if err != nil {
		return err
	}
	until := now().Add(d)
	if err := os.WriteFile(file+".asleep", []byte(until.Format(time.RFC3339)), 0o600); err != nil {
		return err
	}
	for now().Before(until) && !enough() {
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

// Running returns a clock for a process that lives on.
func Running() (func() time.Time, error) {
	last, err := Now()
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		if now, err := Now(); err == nil { // a test may be moving the clock right now
			last = now
		}
		return last
	}, nil
}
