//go:build devqtest

// Package seam is where the tests reach into devq; see seam_off.go.
package seam

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

func Get(name string) string { return os.Getenv(name) }

func Int(name string, normal int) int {
	text := os.Getenv(name)
	if text == "" {
		return normal
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		unusable(name, err)
	}
	return n
}

func Duration(name string, normal, most time.Duration) time.Duration {
	text := os.Getenv(name)
	if text == "" {
		return normal
	}
	d, err := time.ParseDuration(text)
	if err == nil && (d <= 0 || d >= most) {
		err = fmt.Errorf("%v is not between 0 and %v", d, most)
	}
	if err != nil {
		unusable(name, err)
	}
	return d
}

// unusable ends devq: a test that went on with the normal value could meet a
// real keeper.
func unusable(name string, err error) {
	fmt.Fprintf(os.Stderr, "devq: %s: %v\n", name, err)
	os.Exit(2)
}
