// Package reaper is what a binary does when it is its machine's first
// process, as the Workspace daemon is in a container: it becomes a small
// init, and reaps what it did not start.
//
// On Linux a process whose parent ends is given to the first process of its
// process namespace, and when it ends it stays in the process table, a dead
// entry, until that process waits for it. The engine waits only for the
// processes it started, and must: a wait for any child, in the process that
// runs the engine, takes the exit status of a command the engine is waiting
// for, and the command's code is lost. So the waiting for every child is
// done by another process, which runs no engine: the binary, as the first
// process, runs itself again as its one child, passes on to it the signals
// it is stopped with, waits for every child it has, its own and those given
// to it, and ends as that child ended.
//
// The package holds no engine and imports nothing of this repository: an
// embedder whose own daemon may be a machine's first process calls Main at
// the top of its main.
package reaper

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// forwarded is every signal that the init passes on to the daemon: those it
// is stopped with (SIGTERM, SIGINT) and the others a process is told
// something with, so that the daemon meets each as it would with no init
// over it.
var forwarded = []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2}

// Main is what a binary calls first in its main. Where this process is not
// its machine's first process, which is always on a machine other than
// Linux, it does nothing and answers false. Where it is, it runs this
// binary again, with the same arguments and the same environment, as its
// one child (which is not the first process, so goes on as the binary
// does), and answers the child's exit code and true once the child has
// ended: the caller exits with that code and does nothing else. The child's
// standard input, output and error are this process's.
//
// A first process that cannot find its own binary says so on stderr and
// answers false: the binary then runs as it would have, and reaps nothing.
func Main(stderr io.Writer) (code int, ran bool) {
	if !first() {
		return 0, false
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "as its machine's first process this binary reaps the processes given to it, and it cannot: its own path is not known (%v)\n", err)
		return 0, false
	}
	code, err = Run(exe, os.Args, os.Environ())
	if err != nil {
		fmt.Fprintln(stderr, "error: "+err.Error())
	}
	return code, true
}

// Run runs path, with argv and env, as this process's child, passes on to
// it every signal of forwarded this process is sent, waits for every child
// this process has, and answers the child's exit code when the child has
// ended: its own code, or 128 and the number of the signal that ended it.
// An error is a child that could not start, or a wait that failed, and the
// code is then 1.
//
// Run is for a process that starts no other child: every child it has is
// waited for here, and a wait anywhere else in the process would find its
// child gone.
func Run(path string, argv, env []string) (int, error) {
	// before the child starts, so that neither its end nor a stop is missed
	chld := make(chan os.Signal, 1)
	fwd := make(chan os.Signal, 2*len(forwarded))
	signal.Notify(chld, syscall.SIGCHLD)
	signal.Notify(fwd, forwarded...)
	defer signal.Stop(chld)
	defer signal.Stop(fwd)
	pid, err := syscall.ForkExec(path, argv, &syscall.ProcAttr{Env: env, Files: []uintptr{0, 1, 2}})
	if err != nil {
		return 1, fmt.Errorf("the daemon could not be started under its init: %w", err)
	}
	return supervise(pid, chld, fwd, sys{wait: waitAny, kill: syscall.Kill})
}

// sys is what the loop asks of the system: a wait for any child that has
// ended, which answers a pid of 0 when none has, and a signal to a process.
type sys struct {
	wait func() (int, syscall.WaitStatus, error)
	kill func(int, syscall.Signal) error
}

// waitAny waits for any child that has ended, without blocking.
func waitAny() (int, syscall.WaitStatus, error) {
	var ws syscall.WaitStatus
	pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
	return pid, ws, err
}

// supervise is the init's loop, over the daemon child. A SIGCHLD wakes it
// to wait for every child that has ended (signals of one kind are merged,
// so one wake may be for many); a signal of forwarded is sent to the child.
// Both are done here, one after the other, so a signal is never sent to the
// child's pid once the child has been waited for, when the pid may be
// another process's. It ends when the child has.
func supervise(child int, chld, fwd <-chan os.Signal, s sys) (int, error) {
	for {
		select {
		case <-chld:
			if code, done, err := reap(child, s.wait); done {
				return code, err
			}
		case sig := <-fwd:
			if n, ok := sig.(syscall.Signal); ok {
				_ = s.kill(child, n) // a child that has just ended is waited for at the next wake
			}
		}
	}
}

// reap waits for every child that has ended, and says whether the daemon
// child was among them, with its code.
func reap(child int, wait func() (int, syscall.WaitStatus, error)) (code int, done bool, err error) {
	for {
		pid, ws, err := wait()
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case err != nil:
			// no child is left, or the wait itself failed, with the daemon
			// not seen to end: its status cannot be had
			return 1, true, fmt.Errorf("the init could not wait for the daemon: %w", err)
		case pid <= 0:
			return 0, false, nil
		case pid == child:
			return exitCode(ws), true, nil
		}
	}
}

// exitCode is a child's status as the code a shell gives it: its own code,
// or 128 and the number of the signal that ended it.
func exitCode(ws syscall.WaitStatus) int {
	switch {
	case ws.Exited():
		return ws.ExitStatus()
	case ws.Signaled():
		return 128 + int(ws.Signal())
	}
	return 1
}
