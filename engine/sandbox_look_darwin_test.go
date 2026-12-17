package engine_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/internal/testenv"
)

// A program of the system's own (/bin/sleep, a platform binary) that a
// command detached with setsid: its environment is not readable, so the
// marker never finds it. Under Seatbelt, in a build with cgo, the engine
// asks its sandbox (detach_darwin_cgo.go) and ends it with its command and
// with the workspace; in a build without cgo it outlives both, which the
// test holds so that a change to it is seen.

// sleepSeed makes a sleep's duration unique to the test, so that ps names
// it.
func sleepSeed(t *testing.T, which string) string {
	t.Helper()
	return fmt.Sprintf("3%05d.%d", os.Getpid()%100000, len(which))
}

// detachSleep is a command that detaches /bin/sleep with perl's setsid, which
// writes its pid before it executes the sleep, waits for the pid file, and
// then (hold) for the file release.
func detachSleep(dur string, hold bool) string {
	cmd := `/usr/bin/perl -MPOSIX -e 'POSIX::setsid() > 0 or die "setsid: $!"; open(F, ">", "sleep.tmp") or die; print F $$; close F; rename("sleep.tmp", "sleep.pid"); exec("/bin/sleep", $ARGV[0]) or die "exec: $!"' ` + dur +
		` </dev/null >/dev/null 2>&1 & while [ ! -e sleep.pid ]; do sleep 0.05; done`
	if hold {
		cmd += `; while [ ! -e release ]; do sleep 0.05; done`
	}
	return cmd
}

// isSleeping waits (a hang guard of 10s, never a sleep) until the pid the
// command wrote runs /bin/sleep with the duration dur, and answers it.
func isSleeping(t *testing.T, root, dur string) int {
	t.Helper()
	exists(t, filepath.Join(root, "sleep.pid"))
	b, err := os.ReadFile(filepath.Join(root, "sleep.pid"))
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)
	guard := time.After(10 * time.Second)
	for {
		out, _ := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "args=").Output()
		if strings.Contains(string(out), "/bin/sleep "+dur) {
			return pid
		}
		select {
		case <-guard:
			t.Fatalf("pid %d never ran /bin/sleep %s", pid, dur)
		default:
			runtime.Gosched()
		}
	}
}

// stopped waits (a hang guard of 10s) until pid is gone.
func pidGone(t *testing.T, pid int) {
	t.Helper()
	guard := time.After(10 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		select {
		case <-guard:
			t.Fatalf("pid %d outlived what ended it", pid)
		default:
			runtime.Gosched()
		}
	}
}

// outcome holds what the build does with a platform binary a command
// detached under Seatbelt: it is ended, or (no cgo) it outlives.
func outcome(t *testing.T, pid int) {
	t.Helper()
	if sandboxLook {
		pidGone(t, pid)
		return
	}
	require.NoError(t, syscall.Kill(pid, 0), "without cgo a platform binary a command detached outlives it")
	_ = syscall.Kill(pid, syscall.SIGKILL)
	pidGone(t, pid)
}

func seatbeltOnly(t *testing.T) {
	t.Helper()
	for _, s := range strategies(t) {
		if s == sandbox.Seatbelt {
			return
		}
	}
	testenv.Skip(t, "Seatbelt is not available on this machine")
}

// A /bin/sleep a command detached ends with the command.
func TestAPlatformProgramDetachedUnderSeatbeltEndsWithItsCommand(t *testing.T) {
	seatbeltOnly(t)
	const actor = "p.sleep-end"
	f, _, _ := escapeFixture(t, sandbox.Seatbelt, actor)
	root := f.Space(actor).Root
	dur := sleepSeed(t, "end")
	done := make(chan reply, 1)
	go func() { done <- f.call(t, actor, "shell", map[string]any{"command": detachSleep(dur, true)}) }()
	pid := isSleeping(t, root, dur)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	require.NoError(t, os.WriteFile(filepath.Join(root, "release"), nil, 0o644))
	r := <-done
	require.Nil(t, r.Error, "%+v", r.Error)
	outcome(t, pid)
	if sandboxLook {
		assert.Contains(t, r.text(t), "1 program it detached from itself was ended with it (sleep)", "the result says what its end ended")
	}
}

// A /bin/sleep a command detached ends with the workspace's Close, while the
// command runs.
func TestAPlatformProgramDetachedUnderSeatbeltEndsWithItsWorkspace(t *testing.T) {
	seatbeltOnly(t)
	const actor = "p.sleep-close"
	f, _, _ := escapeFixture(t, sandbox.Seatbelt, actor)
	root := f.Space(actor).Root
	dur := sleepSeed(t, "close")
	done := make(chan reply, 1)
	go func() { done <- f.call(t, actor, "shell", map[string]any{"command": detachSleep(dur, true)}) }()
	pid := isSleeping(t, root, dur)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	require.NoError(t, f.eng(t, actor).Close(context.Background(), "the test closed it"))
	<-done
	outcome(t, pid)
}

// What the workspace did not start is never ended: a program of the test's
// own, under no sandbox, and one under a sandbox of another profile (one
// that allows everything, and one that denies by default), all of the same
// user, live through a command's end and the workspace's Close.
func TestWhatTheWorkspaceDidNotStartIsNotEnded(t *testing.T) {
	seatbeltOnly(t)
	const actor = "p.sleep-alien"
	f, _, _ := escapeFixture(t, sandbox.Seatbelt, actor)
	root := f.Space(actor).Root
	start := func(args ...string) *exec.Cmd {
		c := exec.Command(args[0], args[1:]...)
		require.NoError(t, c.Start())
		t.Cleanup(func() { _ = c.Process.Kill(); _, _ = c.Process.Wait() })
		return c
	}
	plain := start("/bin/sleep", "4001.5")
	allowAll := start("/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)", "/bin/sleep", "4002.5")
	denying := start("/usr/bin/sandbox-exec", "-p", "(version 1)(deny default)(allow process-exec)(allow process-fork)(allow file-read*)", "/bin/sleep", "4003.5")
	dur := sleepSeed(t, "alien")
	done := make(chan reply, 1)
	go func() { done <- f.call(t, actor, "shell", map[string]any{"command": detachSleep(dur, true)}) }()
	pid := isSleeping(t, root, dur)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	// the aliens run: sandbox-exec has executed its program
	for _, c := range []*exec.Cmd{plain, allowAll, denying} {
		require.NoError(t, syscall.Kill(c.Process.Pid, 0))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "release"), nil, 0o644))
	r := <-done
	require.Nil(t, r.Error, "%+v", r.Error)
	outcome(t, pid)
	require.NoError(t, f.eng(t, actor).Close(context.Background(), "the test closed it"))
	for name, c := range map[string]*exec.Cmd{"unsandboxed": plain, "allow-all profile": allowAll, "another deny profile": denying} {
		assert.NoError(t, syscall.Kill(c.Process.Pid, 0), "the %s process of the same user was not the workspace's and still runs", name)
	}
}

// A command under Seatbelt may set the user-immutable flag on its own probe
// file, which the profile lets it change the flags of. The engine clears
// the flags before it removes the file, and before it removes the probes
// directory, so that neither the command's end nor Close leaves the runtime
// directory behind.
func TestAProbeFileACommandMadeImmutableIsRemovedAtItsEndAndAtClose(t *testing.T) {
	seatbeltOnly(t)
	const actor = "p.immutable"
	f, _, _ := escapeFixture(t, sandbox.Seatbelt, actor)
	runtimeDir := f.Space(actor).Config.Runtime
	probes := filepath.Join(runtimeDir, "probes")
	realRuntime, err := filepath.EvalSymlinks(runtimeDir)
	require.NoError(t, err)
	real := filepath.Join(realRuntime, "probes")
	// the command names its own probe file by its marker (the directory
	// cannot be listed to it), and only that file takes the flag
	// (chflags(1) looks at the file first, which the profile does not allow;
	// perl's syscall asks for the flags directly: chflags is number 34,
	// UF_IMMUTABLE is 2)
	cmd := `/usr/bin/perl -e 'syscall(34, $ARGV[0], 2) == 0 or die "chflags: $!\n"' '` + real + `'/"$` + engine.MarkVar + `" 2>err && echo ok > flagged`
	r := f.call(t, actor, "shell", map[string]any{"command": cmd})
	require.Nil(t, r.Error, "%+v", r.Error)
	eb, _ := os.ReadFile(filepath.Join(f.Space(actor).Root, "err"))
	flagged, err := os.ReadFile(filepath.Join(f.Space(actor).Root, "flagged"))
	require.NoError(t, err)
	require.Equal(t, "ok", strings.TrimSpace(string(flagged)), "the command flagged its own probe file: %s", eb)
	left, err := os.ReadDir(probes)
	require.NoError(t, err)
	require.Len(t, left, 1, "after the command only the workspace's probe file is left")
	require.NoError(t, f.eng(t, actor).Close(context.Background(), "the test closed it"))
	assert.NoDirExists(t, probes)
	assert.NoDirExists(t, runtimeDir)
}
