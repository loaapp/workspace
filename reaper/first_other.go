//go:build !linux

package reaper

// first is false: only on Linux is a daemon its machine's first process.
func first() bool { return false }
