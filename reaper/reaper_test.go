package reaper

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The test binary is also every process these tests start: the init, the
// daemon under it, and a test run again inside a new process namespace. The
// role it plays is in its environment.
const (
	roleVar   = "REAPER_TEST_ROLE"   // init: Run over the daemon; first: Main, then the tests
	daemonVar = "REAPER_TEST_DAEMON" // what the daemon under the init does
)

func TestMain(m *testing.M) {
	switch os.Getenv(roleVar) {
	case "init":
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		env := withRole(os.Environ(), "daemon")
		code, err := Run(exe, os.Args, env)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error: "+err.Error())
		}
		os.Exit(code)
	case "daemon":
		os.Exit(daemon(os.Getenv(daemonVar)))
	case "first":
		// what main does: as the first process this binary becomes the init
		// and runs itself again, with the same arguments and environment, and
		// the copy below it runs the test the arguments name
		if code, ok := Main(os.Stderr); ok {
			os.Exit(code)
		}
	}
	os.Exit(m.Run())
}

// withRole is env with the role in place of the one it had: the first of
// two settings of one variable is the one a process reads.
func withRole(env []string, role string) []string {
	out := []string{roleVar + "=" + role}
	for _, kv := range env {
		if !strings.HasPrefix(kv, roleVar+"=") {
			out = append(out, kv)
		}
	}
	return out
}

// daemon is what the process under the init does, as the daemon would.
func daemon(what string) int {
	switch what {
	case "streams":
		// stdin to stdout, a line on stderr, and its own code
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		fmt.Print(line)
		fmt.Fprintln(os.Stderr, "on stderr")
		return 3
	case "stop":
		// as serve stops: on the signals main listens for
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		fmt.Printf("ready %d\n", os.Getpid())
		<-ctx.Done()
		fmt.Println("stopping")
		return 0
	case "killed":
		fmt.Printf("ready %d\n", os.Getpid())
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		return 1 // not reached: the kill ends it
	}
	fmt.Fprintf(os.Stderr, "no such daemon %q\n", what)
	return 1
}

// initOf is the init over a daemon that does what.
func initOf(t *testing.T, what string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(withRole(os.Environ(), "init"), daemonVar+"="+what)
	return cmd
}

// ready starts cmd and waits for the daemon under it to say it is ready,
// answering the daemon's pid and the rest of its output.
func ready(t *testing.T, cmd *exec.Cmd) (int, *bufio.Reader) {
	t.Helper()
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	r := bufio.NewReader(out)
	line, err := r.ReadString('\n')
	require.NoError(t, err)
	f := strings.Fields(line)
	require.Len(t, f, 2, line)
	require.Equal(t, "ready", f[0], line)
	pid, err := strconv.Atoi(f[1])
	require.NoError(t, err)
	return pid, r
}

// gone says whether no process has the pid, the daemon's after the init
// has ended: the init ends only once it has waited for the daemon, so no
// second copy is left running.
func gone(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

// The init passes its standard input, output and error to the daemon, and
// exits with the daemon's own code.
func TestTheInitPassesTheStreamsAndTheDaemonsCode(t *testing.T) {
	cmd := initOf(t, "streams")
	var out, errs bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader("hello\n"), &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 3, exit.ExitCode())
	assert.Equal(t, "hello\n", out.String())
	assert.Equal(t, "on stderr\n", errs.String())
}

// A signal the daemon is stopped with is passed on to it, and the init exits
// as the daemon did, once the daemon has.
func TestTheInitPassesOnTheStopAndExitsAsTheDaemonDid(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			cmd := initOf(t, "stop")
			pid, rest := ready(t, cmd)
			require.NoError(t, cmd.Process.Signal(sig))
			after, err := io.ReadAll(rest)
			require.NoError(t, err)
			assert.Equal(t, "stopping\n", string(after))
			require.NoError(t, cmd.Wait(), "the daemon's code, 0")
			assert.True(t, gone(pid), "the daemon is not left running")
		})
	}
}

// A daemon killed by a signal is exit code 128 plus the signal's number.
func TestADaemonKilledBySignalIs128PlusItsNumber(t *testing.T) {
	cmd := initOf(t, "killed")
	pid, rest := ready(t, cmd)
	_, _ = io.ReadAll(rest)
	err := cmd.Wait()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 128+int(syscall.SIGKILL), exit.ExitCode())
	assert.True(t, gone(pid))
}

// script is a wait that answers what it is given, in order, and says
// "none has ended" when it has nothing left for this wake.
type script struct {
	t     *testing.T
	wakes [][]waited // what each wake's waits answer
	at    int
	n     int
}

type waited struct {
	pid int
	ws  syscall.WaitStatus
	err error
}

func (s *script) wait() (int, syscall.WaitStatus, error) {
	if s.at >= len(s.wakes) {
		s.t.Fatalf("a wait after the script's end")
	}
	w := s.wakes[s.at]
	if s.n == len(w) {
		s.at, s.n = s.at+1, 0
		return 0, 0, nil
	}
	s.n++
	return w[s.n-1].pid, w[s.n-1].ws, w[s.n-1].err
}

func exited(code int) syscall.WaitStatus              { return syscall.WaitStatus(code << 8) }
func signalled(sig syscall.Signal) syscall.WaitStatus { return syscall.WaitStatus(sig) }

type kills struct{ sent []string }

func (k *kills) kill(pid int, sig syscall.Signal) error {
	k.sent = append(k.sent, fmt.Sprintf("%d %s", pid, sig))
	return nil
}

// A wake reaps every child that has ended, the daemon's and those given to
// the init, and the init ends with the daemon's status when the daemon's is
// among them.
func TestEveryEndedChildIsReapedAndTheDaemonsStatusIsTheCode(t *testing.T) {
	const daemonPID = 2
	s := &script{t: t, wakes: [][]waited{
		{{pid: 7, ws: exited(0)}, {pid: 9, ws: signalled(syscall.SIGKILL)}},
		{{pid: 11, ws: exited(1)}, {pid: daemonPID, ws: exited(4)}},
	}}
	chld, fwd := make(chan os.Signal, 2), make(chan os.Signal)
	chld <- syscall.SIGCHLD
	chld <- syscall.SIGCHLD
	k := &kills{}
	code, err := supervise(daemonPID, chld, fwd, sys{wait: s.wait, kill: k.kill})
	require.NoError(t, err)
	assert.Equal(t, 4, code)
	assert.Equal(t, 1, s.at, "the second wake stopped at the daemon")
	assert.Empty(t, k.sent)
}

// The daemon's status is its exit code, or 128 plus the signal that killed it.
func TestTheDaemonsStatusAsACode(t *testing.T) {
	for _, c := range []struct {
		ws   syscall.WaitStatus
		code int
	}{
		{exited(0), 0}, {exited(3), 3}, {exited(255), 255},
		{signalled(syscall.SIGTERM), 143}, {signalled(syscall.SIGKILL), 137}, {signalled(syscall.SIGINT), 130},
	} {
		assert.Equal(t, c.code, exitCode(c.ws), "%#x", uint32(c.ws))
	}
}

// Each signal the daemon is stopped or told something with goes to the
// daemon, never to anything else, and nothing is sent once it is reaped
// (the loop has ended by then: no pid that may be another's is signalled).
func TestSignalsGoToTheDaemon(t *testing.T) {
	const daemonPID = 2
	chld, fwd := make(chan os.Signal, 1), make(chan os.Signal, len(forwarded))
	for _, sig := range forwarded {
		fwd <- sig
	}
	k := &kills{}
	s := &script{t: t, wakes: [][]waited{{{pid: daemonPID, ws: exited(0)}}}}
	done := make(chan struct{})
	var code int
	var err error
	go func() {
		defer close(done)
		code, err = supervise(daemonPID, chld, fwd, sys{wait: s.wait, kill: func(pid int, sig syscall.Signal) error {
			_ = k.kill(pid, sig)
			if len(k.sent) == len(forwarded) {
				chld <- syscall.SIGCHLD // the daemon ends once it has had them all
			}
			return nil
		}})
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the loop did not end at the daemon's end") // the guard is against a hang
	}
	require.NoError(t, err)
	assert.Equal(t, 0, code)
	var want []string
	for _, sig := range forwarded {
		want = append(want, fmt.Sprintf("%d %s", daemonPID, sig))
	}
	assert.Equal(t, want, k.sent)
	assert.Contains(t, forwarded, os.Signal(syscall.SIGTERM))
	assert.Contains(t, forwarded, os.Signal(syscall.SIGINT))
}

// An interrupted wait is made again; a wait that fails otherwise ends the
// init as a failure that says so, since the daemon's status cannot be had.
func TestAWaitThatFails(t *testing.T) {
	const daemonPID = 2
	s := &script{t: t, wakes: [][]waited{{{err: syscall.EINTR}, {pid: daemonPID, ws: exited(5)}}}}
	chld := make(chan os.Signal, 1)
	chld <- syscall.SIGCHLD
	code, err := supervise(daemonPID, chld, nil, sys{wait: s.wait, kill: (&kills{}).kill})
	require.NoError(t, err)
	assert.Equal(t, 5, code)

	s = &script{t: t, wakes: [][]waited{{{err: syscall.ECHILD}}}}
	chld <- syscall.SIGCHLD
	code, err = supervise(daemonPID, chld, nil, sys{wait: s.wait, kill: (&kills{}).kill})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "daemon")
	assert.Equal(t, 1, code)
}
