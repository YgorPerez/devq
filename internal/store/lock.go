package store

import (
	"fmt"

	"github.com/YgorPerez/devq/internal/filelock"
)

// locked runs f while no other devq writes to the local copy: on Windows, two
// git processes that write the same object at once can make one of them fail.
func (s *Store) locked(f func() error) error {
	if err := filelock.Do(s.repo+".lock", f); err != nil {
		return fmt.Errorf("local copy of the queue: %w", err)
	}
	return nil
}
