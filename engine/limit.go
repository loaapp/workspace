package engine

import (
	"bytes"
	"io"
	"os"
)

// KilledForProcessLimit is a process's Reason (it begins with it) when the
// workspace's limit on processes, a container's pids limit or the user's, was
// reached and the command could go no further: the sandbox's helper, a Go
// program in the command's own group, could not start a thread and died, and
// with it the command. The caller is told that, in place of the runtime's
// stack, which is all the helper had to say.
const KilledForProcessLimit = "the workspace's process limit was reached"

// threadRefused is the first line the Go runtime prints when the kernel
// refuses it a thread (errno 11, EAGAIN: the limit on processes), before the
// fatal error and a stack of the helper's own, and exits with 2.
var threadRefused = []byte("runtime: failed to create new OS thread")

// helperFrame is the frame only the sandbox helper's own stack has: its entry
// function, as the runtime prints it (read from a real run under a pids
// limit). It is required after the runtime's line because a command the
// caller ran that is itself a Go program (go test, a binary it built) can
// die of the same limit, print the same line and exit 2; its stack is the
// caller's evidence about their program and is never cut or relabelled.
var helperFrame = []byte("github.com/loaapp/workspace/engine/sandbox.HelperMain(")

// limitScan is how much of the end of a command's output is looked at: the
// runtime's text is the last thing a dead helper wrote.
const limitScan = 64 << 10

// refusedThreads says a command that ended with exit code 2 ended as a Go
// program that could not start a thread, by the runtime's own first line at
// the start of a line near the end of its output, followed by the helper's frame (the file the output spilled
// into), and where that line begins. A command of any other exit code, or
// whose output has no such line, is its own.
func refusedThreads(spill string, exit int) (at int64, ok bool) {
	if exit != 2 {
		return 0, false
	}
	f, err := os.Open(spill)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, false
	}
	from := max(0, size-limitScan)
	buf := make([]byte, size-from)
	if _, err := f.ReadAt(buf, from); err != nil && err != io.EOF {
		return 0, false
	}
	i := bytes.LastIndex(buf, threadRefused)
	for i > 0 && buf[i-1] != '\n' {
		i = bytes.LastIndex(buf[:i], threadRefused)
	}
	if i < 0 || !bytes.Contains(buf[i:], helperFrame) {
		return 0, false
	}
	return from + int64(i), true
}

// cutAt keeps the first n bytes of the file, which is what the command
// printed before the runtime's text.
func cutAt(spill string, n int64) error { return os.Truncate(spill, n) }
