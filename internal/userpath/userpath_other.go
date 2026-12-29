//go:build !windows

// Package userpath puts a folder on the user's PATH where a program can do so.
package userpath

// Add does nothing: each shell and each service has a PATH of its own here.
func Add(string) (added bool, err error) { return false, nil }

// Remove does nothing.
func Remove(string) error { return nil }

// Has says whether the folder is on the PATH the user's programs start with,
// where that can be known.
func Has(string) (has, known bool, err error) { return false, false, nil }
