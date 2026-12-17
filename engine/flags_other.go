//go:build !darwin

package engine

// clearFlags does nothing on this system: only macOS has file flags a
// confined command could set.
func clearFlags(string) {}
