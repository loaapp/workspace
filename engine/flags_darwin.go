package engine

import "golang.org/x/sys/unix"

// clearFlags clears the file flags of path (not following a link): a
// command under Seatbelt may set the user-immutable flag on its own probe
// file, and a file that has it cannot be removed. It reports no error: what
// cannot be cleared shows when the removal fails.
func clearFlags(path string) {
	_ = unix.Chflags(path, 0)
}
