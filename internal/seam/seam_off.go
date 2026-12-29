//go:build !devqtest

// Package seam is where the tests reach into devq. Only a build with the tag
// devqtest, which the tests make for themselves, reads these variables. In the
// program that machines run they do nothing, so nobody can weaken the guard, a
// lock, a lease, the watch of a run or a release with them.
package seam

import "time"

// Get returns the value that a test gives, or "".
func Get(string) string { return "" }

func Pause(string) {}

// Int returns the number that a test gives, or the normal one.
func Int(_ string, normal int) int { return normal }

// Duration returns the length that a test gives, which must be below most, or
// the normal one.
func Duration(_ string, normal, _ time.Duration) time.Duration { return normal }
