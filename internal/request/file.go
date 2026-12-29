package request

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// File is a file that belongs to a request. The content travels elsewhere, and
// SHA256 says whether it arrived whole.
type File struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// Machine has a file of a result: the one that ran that block.
	Machine string `json:"machine,omitempty"`
}

// Delivery is the way of the result's files to the requester.
type Delivery struct {
	Machine     string     `json:"machine"`  // where they must go
	AskedAt     time.Time  `json:"asked_at"` // a later time asks to send them again
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
}

var (
	safeName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,99}$`)
	// Windows opens a device for these names, whatever follows the dot.
	deviceName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)
)

// CheckName refuses a name that is not a plain file name on every system. A
// file is created under its name on another machine.
func CheckName(name string) error {
	if !safeName.MatchString(name) || strings.HasSuffix(name, ".") || deviceName.MatchString(name) {
		return fmt.Errorf("the file name %q is not allowed: use letters, digits, dot, dash and underscore", name)
	}
	return nil
}

// CheckFiles refuses a list that could not be saved in one folder everywhere.
func CheckFiles(files []File) error {
	names := map[string]bool{}
	for _, f := range files {
		if err := CheckName(f.Name); err != nil {
			return err
		}
		if key := strings.ToLower(f.Name); names[key] {
			return fmt.Errorf("two files have the name %q", f.Name)
		} else {
			names[key] = true
		}
		if !sha256Hex.MatchString(f.SHA256) || f.Size < 1 {
			return fmt.Errorf("the file %s has no usable SHA-256 or size", f.Name)
		}
	}
	return nil
}
