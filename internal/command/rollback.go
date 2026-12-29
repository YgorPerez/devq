package command

import (
	"errors"
	"fmt"
)

// Check the stored keys, including explicit zero values rejected by strict readers.
func rollbackCheck(e env, args []string) error {
	if _, err := parse(newFlags(), args); err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	problems, err := o.store.LegacyProblems()
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("keep the current version or use a compatible recovery build; preserve all records: %w", errors.Join(problems...))
	}
	return e.printJSON(map[string]bool{"legacy_records_compatible": true})
}
