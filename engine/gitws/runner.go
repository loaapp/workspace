// Package gitws is the coding module's git, run on the node's side of the
// sandbox (docs/coding-tools-design.md §4): one bare mirror per remote
// under the module's home, fetched on every open so a second workspace of
// one repository is cheap, and a work tree per workspace (a git worktree of
// the mirror, or of the local clone a dev node names) on a branch of its
// own. Every git it runs is a subprocess with an environment built from
// scratch (never the node's), the person's configuration ignored (no
// system or global file, HOME the module's own), hooks pointed at an empty
// directory, and its identity and dates given per call, so a commit is the
// session's and its hash is the same for the same work at the same time.
// A credential reaches only the one git call that needs it, and only when
// git asks for it: over a pipe, to a credential helper scoped to the one
// remote (gated.go). Never the clone's configuration, never an argument,
// never an environment, never a recorded call.
//
// It imports domain only.
package gitws

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// Cmd is one git invocation: its arguments (after the git binary), the
// directory it runs in, its whole environment, and its input.
type Cmd struct {
	Dir   string
	Args  []string
	Env   []string
	Stdin []byte
	// Ask, when set, is what git's credential helper is answered with when
	// it asks, and only then: the helper asks on the process's descriptor 4
	// and reads the answer from its descriptor 3 (gated.go). It is called
	// at most once. Nothing is in either pipe until the helper asks, so a
	// git that is never asked for a credential carries none.
	Ask func() []byte
}

// pipeWait is how long a run waits, once its context has ended, for the pipes
// of what git started to close.
const pipeWait = 3 * time.Second

// Result is what a git invocation printed and how it exited.
type Result struct {
	Stdout []byte
	Stderr []byte
	Exit   int
}

// Runner runs git. Exec is the one over the node's binary; a test may wrap
// it to see what was run.
type Runner interface {
	Run(ctx context.Context, c Cmd) (Result, error)
}

// Exec runs the git binary at Path. Run's error is for a git that could not
// be run (or a done context); a git that ran and failed answers its exit
// code in the Result.
type Exec struct {
	Path string
}

// Run implements Runner.
func (e Exec) Run(ctx context.Context, c Cmd) (Result, error) {
	cmd := exec.CommandContext(ctx, e.Path, c.Args...)
	cmd.Dir = c.Dir
	// a git whose context ended is killed, and what it started (git's
	// remote helper, held by a server that does not answer) may still hold its
	// pipes: the run does not wait on them past this
	cmd.WaitDelay = pipeWait
	// never nil: a nil Env would inherit the node's
	cmd.Env = append([]string{}, c.Env...)
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	var err error
	if c.Ask != nil {
		err = runAsked(ctx, cmd, c.Ask)
	} else {
		err = cmd.Run()
	}
	res := Result{Stdout: out.Bytes(), Stderr: errb.Bytes()}
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		res.Exit = exit.ExitCode()
		return res, nil
	}
	if err != nil {
		res.Exit = -1
		return res, err
	}
	return res, nil
}

// runAsked runs cmd with the two pipes of a credential that is given only
// when asked for: the child's descriptor 3 is where the answer is read, its
// descriptor 4 where the asking is written. One asking is answered; the
// answer's pipe is then closed, so a second asking reads nothing. When ctx
// ends the pipes are closed, so nothing that waits on them holds the run.
func runAsked(ctx context.Context, cmd *exec.Cmd, ask func() []byte) error {
	answerR, answerW, err := os.Pipe()
	if err != nil {
		return err
	}
	askR, askW, err := os.Pipe()
	if err != nil {
		answerR.Close()
		answerW.Close()
		return err
	}
	cmd.ExtraFiles = []*os.File{answerR, askW} // descriptors 3 and 4
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{answerR, answerW, askR, askW} {
			f.Close()
		}
		return err
	}
	// the child holds its own ends
	answerR.Close()
	askW.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer answerW.Close()
		buf := make([]byte, 16)
		n, _ := askR.Read(buf) // the asking, or the end when nobody asks
		if n > 0 && bytes.HasPrefix(buf[:n], []byte("get")) {
			_, _ = answerW.Write(ask())
		}
	}()
	waited := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			askR.Close()
		case <-waited:
		}
	}()
	err = cmd.Wait()
	close(waited)
	// whatever git started that still holds a descriptor does not hold the
	// run open: the asking's pipe is closed here, which ends the goroutine
	askR.Close()
	<-done
	return err
}
