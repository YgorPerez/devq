//go:build !windows

package guard

func busy(error) bool { return false }
