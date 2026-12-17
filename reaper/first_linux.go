//go:build linux

package reaper

import "os"

// first says whether this process is the first process of its process
// namespace: the one that a process whose parent ends is given to.
func first() bool { return os.Getpid() == 1 }
