//go:build linux

package reaper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/internal/testenv"
)

// These tests run the test binary as the first process of a new process
// namespace, as a daemon is in a container. There it becomes the init (Main,
// from TestMain), runs itself again with the same arguments, and the copy
// below it runs the one test those arguments name, whose body is inside the
// namespace. Outside, the test starts the namespace and holds it to the
// result.

// inside says whether this run of a test is the one under the init.
func inside() bool { return os.Getenv(roleVar) == "first" }

// firstProcess is the test named name run again as the first process of a
// new process namespace: in a new user namespace too, where the machine
// lets a user make one, else under bubblewrap as its first process, as the
// runner has. It answers the command, not yet started.
func firstProcess(t *testing.T, name string) *exec.Cmd {
	t.Helper()
	args := []string{"-test.run=^" + name + "$", "-test.count=1", "-test.v"}
	env := withRole(os.Environ(), "first")
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWPID | syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	probe := exec.Command("/bin/true")
	probe.SysProcAttr = cmd.SysProcAttr
	err := probe.Run()
	if err == nil {
		return cmd
	}
	// a machine that keeps unprivileged namespaces to bubblewrap (an
	// AppArmor profile on Ubuntu) still makes them for it
	bwrap, lerr := exec.LookPath("bwrap")
	if lerr != nil {
		testenv.Skip(t, "no new process namespace can be made here (%v), and there is no bubblewrap to make one", err)
	}
	full := append([]string{"--dev-bind", "/", "/", "--unshare-user", "--unshare-pid", "--as-pid-1", "--die-with-parent", "--", os.Args[0]}, args...)
	cmd = exec.Command(bwrap, full...)
	cmd.Env = env
	if out, berr := exec.Command(bwrap, "--dev-bind", "/", "/", "--unshare-user", "--unshare-pid", "--as-pid-1", "--", "/bin/true").CombinedOutput(); berr != nil {
		testenv.Skip(t, "no new process namespace can be made here: %v; bubblewrap: %v: %s", err, berr, out)
	}
	return cmd
}

// initPID is the pid, outside the namespace, of the namespace's first
// process: cmd's own, or under bubblewrap its one child, which is the
// command as the namespace's first process (--as-pid-1).
func initPID(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	if !strings.HasSuffix(cmd.Path, "bwrap") {
		return cmd.Process.Pid
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	children, err := os.ReadFile("/proc/" + pid + "/task/" + pid + "/children")
	require.NoError(t, err)
	f := strings.Fields(string(children))
	require.Len(t, f, 1, "bubblewrap's children: %q", children)
	n, err := strconv.Atoi(f[0])
	require.NoError(t, err)
	return n
}

// passes runs the test named name as a namespace's first process and
// requires that it passed there.
func passes(t *testing.T, name string) {
	t.Helper()
	cmd := firstProcess(t, name)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	require.NoError(t, err, "inside the namespace:\n%s", out.String())
	require.Contains(t, out.String(), "--- PASS: "+name, "the test ran inside:\n%s", out.String())
}

// underTheInit requires that this run is the one below the init: its
// parent is the namespace's first process and it is not.
func underTheInit(t *testing.T) {
	t.Helper()
	require.NotEqual(t, 1, os.Getpid(), "this is not the init")
	require.Equal(t, 1, os.Getppid(), "the init is this run's parent")
}

// reaped waits until no process has the pid: a dead entry answers kill(pid,
// 0) until its parent waits for it, so the pid's going is the reap. The
// guard is against a hang, which is what a first process that reaps
// nothing gives.
func reaped(t *testing.T, pid int) {
	t.Helper()
	guard := time.After(20 * time.Second)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		select {
		case <-guard:
			// its /proc entry is not read: /proc here is the outer namespace's
			t.Fatalf("process %d ended and is still in the process table: nothing reaped it", pid)
		default:
			runtime.Gosched()
		}
	}
}

// A process whose parent ends is given to the first process; when it ends,
// the init reaps it, and it leaves no dead entry.
func TestAsTheFirstProcessItReapsAnOrphan(t *testing.T) {
	if !inside() {
		passes(t, t.Name())
		return
	}
	underTheInit(t)
	in, feed, err := os.Pipe()
	require.NoError(t, err)
	outR, outW, err := os.Pipe()
	require.NoError(t, err)
	// the shell starts cat and ends at once: cat's parent is gone, and cat
	// is given to the init; it ends when its input does
	sh := exec.Command("/bin/sh", "-c", "cat & echo $!")
	sh.Stdin, sh.Stdout = in, outW
	require.NoError(t, sh.Start())
	in.Close()
	outW.Close()
	r := bufio.NewReader(outR)
	line, err := r.ReadString('\n')
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	require.NoError(t, err)
	require.NoError(t, sh.Wait())
	feed.Close()
	_, err = io.Copy(io.Discard, r) // to its end: cat has ended
	require.NoError(t, err)
	reaped(t, pid)
}

// A signal from outside the namespace to its first process is passed on to
// the daemon, and the init exits as the daemon did.
func TestAsTheFirstProcessItStopsAsTheDaemonDoes(t *testing.T) {
	if !inside() {
		cmd := firstProcess(t, t.Name())
		out, err := cmd.StdoutPipe()
		require.NoError(t, err)
		var errs bytes.Buffer
		cmd.Stderr = &errs
		require.NoError(t, cmd.Start())
		r := bufio.NewReader(out)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				werr := cmd.Wait() // before errs is read: the command writes it until then
				t.Fatalf("no ready line (%v): %v; stderr: %s", err, werr, errs.String())
			}
			if line == "ready\n" {
				break
			}
		}
		require.NoError(t, syscall.Kill(initPID(t, cmd), syscall.SIGTERM))
		rest, _ := io.ReadAll(r)
		require.NoError(t, cmd.Wait(), "%s%s", rest, errs.String())
		assert.Contains(t, string(rest), "--- PASS: "+t.Name())
		return
	}
	underTheInit(t)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Stdout.WriteString("ready\n")
	<-ctx.Done()
}

// shellFixture is an engine over a workspace whose commands run with the
// confinement none: in the daemon's own process namespace.
func shellFixture(t *testing.T) *engine.Engine {
	t.Helper()
	f := enginetest.NewFixture(t)
	f.Config.Sandbox = sandbox.NewNode(nil, []string{sandbox.None}, nil)
	f.Policy.Sandbox = sandbox.None
	sp, err := f.Open(t, "w1", enginetest.Open{})
	require.NoError(t, err)
	return sp.Engine
}

// shell runs command through the engine's shell and answers its output.
func shell(t *testing.T, e *engine.Engine, command string) string {
	t.Helper()
	args, _ := json.Marshal(map[string]any{"command": command})
	reply, err := e.Do(context.Background(), engine.Call{ID: "c-" + strconv.Itoa(len(command))}, engine.OpShell, args)
	require.NoError(t, err)
	require.Nil(t, reply.Error, "%+v", reply.Error)
	var res struct {
		Output string `json:"output"`
		Exit   int    `json:"exit"`
	}
	require.NoError(t, json.Unmarshal(reply.Result, &res), string(reply.Result))
	require.Equal(t, 0, res.Exit, res.Output)
	return res.Output
}

// A command run through the engine's shell with the confinement none leaves
// a process behind. When the command's first process ends, what it left is
// given to the init: the engine kills the command's process group, and the
// init reaps what the kill ended. One that left the group (setsid) lives on,
// and when it ends it is reaped too.
func TestAsTheFirstProcessItReapsWhatAShellCommandLeft(t *testing.T) {
	if !inside() {
		passes(t, t.Name())
		return
	}
	underTheInit(t)
	e := shellFixture(t)

	left, err := strconv.Atoi(strings.TrimSpace(shell(t, e, "sleep 1000 </dev/null >/dev/null 2>&1 & echo $!")))
	require.NoError(t, err)
	reaped(t, left)

	// the substitution ends when the process has left the group and let go
	// of its output, so the group's kill cannot catch it on its way out
	apart, err := strconv.Atoi(strings.TrimSpace(shell(t, e, "echo $(setsid -f sh -c 'echo $$; exec sleep 1000 </dev/null >/dev/null 2>&1')")))
	require.NoError(t, err)
	require.NoError(t, syscall.Kill(apart, 0), "a process in a session of its own outlives the command's group")
	require.NoError(t, syscall.Kill(apart, syscall.SIGKILL))
	reaped(t, apart)
}
