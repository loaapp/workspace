package engine_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// A process that leaves its process group: what becomes of it when the
// command that started it ends, is killed, or its workspace is closed. The
// engine ends a command by signalling the command's group, and a child that
// calls setsid (a program that daemonises itself does) is in a group, and a
// session, of its own. Under bubblewrap the child is in the command's PID
// namespace and ends with it. Elsewhere the engine looks for it by the
// marker in its environment (engine.MarkVar) and ends it with its command:
// on Linux it is found; on macOS it is found by the marker only when its
// program is not one of the system's own, and the child these tests start is
// /bin/bash, a program of the system's: so on macOS under none, and under
// Seatbelt in a build without cgo, nothing ends it, and it keeps what the
// confinement let it reach. Under Seatbelt with cgo the engine asks its
// sandbox and ends it (sandbox_look_test.go). The tests hold that, so that
// a change to it is seen.

// escapee is a child a command started that left the command's group: the
// marker its command line carries, the pid it found (inside the command's
// PID namespace, where there is one) and its host pid and group as ps sees
// them (0: no process carries the marker).
type escapee struct {
	marker   string
	inside   int
	pid      int
	pgid     int
	root     string
	strategy string
}

// escapeCommand starts, in the background of a command, a child that calls
// setsid and then runs on: it writes the pid it sees, waits for the test's
// word (the file go in the root), then tries what it can still reach (the
// proxy, the network beside it, its temporary directory, the root) and
// writes each answer into the root. Its command line carries the marker,
// which the command's own does not: the marker is split by quotes there.
func escapeCommand(marker, port string) string {
	half := len(marker) / 2
	split := marker[:half] + `"` + marker[half:] + `"`
	probe := `echo $$ > escaped.tmp; mv escaped.tmp escaped.pid; ` +
		`while [ ! -e go ]; do sleep 0.05; done; ` +
		`/usr/bin/curl -sS --max-time 5 http://registry.allowed.test:` + port + `/ > via-proxy.out 2>&1; echo $? > via-proxy.rc; ` +
		`/usr/bin/curl -sS --max-time 5 --noproxy 127.0.0.1 http://127.0.0.1:` + port + `/ > direct.out 2>&1; echo $? > direct.rc; ` +
		`(mkdir -p "$TMPDIR" && echo x > "$TMPDIR/after-close") 2> tmp.err; echo $? > tmp.rc; ` +
		`echo "$TMPDIR" > tmp.path; ` +
		`touch probed; ` +
		`while :; do sleep 1; done`
	return `/usr/bin/perl -MPOSIX -e 'POSIX::setsid() > 0 or die "setsid: $!"; exec @ARGV or die "exec: $!"' ` +
		`/bin/bash -c '` + probe + `' ` + split + ` </dev/null >/dev/null 2>&1 & ` +
		`while [ ! -e escaped.pid ]; do sleep 0.05; done; echo launched`
}

// find looks for the escaped child by its marker, as ps on the host sees
// every process.
func (x *escapee) find(t *testing.T) {
	t.Helper()
	out, err := exec.Command("ps", "-A", "-ww", "-o", "pid=", "-o", "pgid=", "-o", "args=").Output()
	require.NoError(t, err, "ps")
	x.pid, x.pgid = 0, 0
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || !strings.Contains(line, x.marker) {
			continue
		}
		// the child is bash running the probe with the marker as its $0;
		// anything else carrying it (perl, before its exec) is passing
		if !strings.HasSuffix(strings.TrimSpace(line), " "+x.marker) {
			continue
		}
		x.pid, _ = strconv.Atoi(f[0])
		x.pgid, _ = strconv.Atoi(f[1])
		return
	}
}

// alive says a process carries the marker now.
func (x *escapee) alive(t *testing.T) bool {
	t.Helper()
	x.find(t)
	return x.pid != 0 && syscall.Kill(x.pid, 0) == nil
}

// goneByMarker waits (a hang guard of 10s, never a sleep) until no process
// carries the marker.
func (x *escapee) goneByMarker(t *testing.T) {
	t.Helper()
	guard := time.After(10 * time.Second)
	for x.alive(t) {
		select {
		case <-guard:
			t.Fatalf("the escaped child %d (%s) outlived the command", x.pid, x.marker)
		default:
			runtime.Gosched()
		}
	}
}

// kill ends the child and everything in its group: what the test leaves
// running, it ends.
func (x *escapee) kill() {
	out, err := exec.Command("ps", "-A", "-ww", "-o", "pid=", "-o", "args=").Output()
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.HasSuffix(strings.TrimSpace(line), " "+x.marker) {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// read is a file the child wrote into the root, trimmed ("" when it wrote
// none).
func (x *escapee) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(x.root, name))
	return strings.TrimSpace(string(b))
}

// probe gives the child the word and waits for what it found.
func (x *escapee) probe(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(x.root, "go"), nil, 0o644))
	exists(t, filepath.Join(x.root, "probed"))
}

// escapeFixture opens a workspace under strategy with a proxy that lets
// registry.allowed.test through to a server of the test's, and the test's
// timers.
func escapeFixture(t *testing.T, strategy, actor string) (*shellFixture, *timers, string) {
	t.Helper()
	for _, bin := range []string{"/usr/bin/perl", "/usr/bin/curl"} {
		if _, err := os.Stat(bin); err != nil {
			testenv.Skip(t, "%s is not on this machine: the test's child leaves its group with perl's setsid and probes with curl", bin)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "upstream says hi") }))
	t.Cleanup(srv.Close)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	f := newShellFixture(t, nil, hosts{"registry.allowed.test": "127.0.0.1"})
	ts := newTimers()
	f.withTimers(t, ts, 0)
	f.Policy.Allow = []string{"registry.allowed.test"}
	f.Policy.Shell = &engine.Shell{Timeout: engine.Duration(30 * time.Second), OnTimeout: engine.OnTimeoutKill}
	openShell(t, f, actor, strategy)
	return f, ts, port
}

func newEscapee(t *testing.T, f *shellFixture, actor, strategy, which string) *escapee {
	t.Helper()
	x := &escapee{marker: fmt.Sprintf("wsescaped%d%s%s", os.Getpid(), strings.ReplaceAll(strategy, "-", ""), which), root: f.Space(actor).Root, strategy: strategy}
	t.Cleanup(x.kill)
	return x
}

// launched holds that the child is running and has left the command's
// group: it leads a group of its own.
func (x *escapee) launched(t *testing.T) {
	t.Helper()
	exists(t, filepath.Join(x.root, "escaped.pid"))
	x.inside, _ = strconv.Atoi(x.read("escaped.pid"))
	guard := time.After(10 * time.Second)
	for !x.alive(t) {
		select {
		case <-guard:
			t.Fatalf("no process carries the marker %s", x.marker)
		default:
			runtime.Gosched()
		}
	}
	assert.Equal(t, x.pid, x.pgid, "the child leads a process group of its own: it left the command's")
	if x.strategy == sandbox.Bubblewrap {
		assert.NotEqual(t, x.pid, x.inside, "in the command's PID namespace the pid it sees is not the host's")
	} else {
		assert.Equal(t, x.pid, x.inside, "with no PID namespace the pid it sees is the host's")
	}
}

// survives says whether, under this confinement, the child these tests
// start (/bin/bash, which left its group) outlives what started it:
// bubblewrap's PID namespace ends it, and so does the engine's look on
// Linux; on macOS the marker cannot see a program of the system's own, and
// under Seatbelt only a build with cgo asks the sandbox (sandboxLook).
func survives(t *testing.T, strategy string) bool {
	t.Helper()
	if strategy == sandbox.Seatbelt && sandboxLook {
		return false
	}
	// where only the marker looks (macOS, under none, or under Seatbelt without
	// cgo), the child survives exactly where the kernel withholds a system
	// program's environment; where it shows it, the marker finds the child and
	// the engine ends it. The probe decides which half this run asserts.
	return strategy != sandbox.Bubblewrap && runtime.GOOS == "darwin" && !platformShowsASystemProgramsEnvironment(t)
}

// afterTheEnd holds, once the workspace has closed, what the surviving
// child still reaches: the proxy's endpoint is closed with the workspace,
// so nothing goes through it; under none it reaches the network directly
// and writes where it likes, its temporary directory too, which it makes
// again after Close removed it; under Seatbelt its profile still lets it
// write the root, but not make again the runtime directory Close removed,
// and it reaches no network but the loopback the profile allows.
func (x *escapee) afterTheEnd(t *testing.T, runtimeDir string) {
	t.Helper()
	if !survives(t, x.strategy) {
		x.goneByMarker(t)
		return
	}
	require.True(t, x.alive(t), "the child that left its group outlives the workspace under %s", x.strategy)
	x.probe(t)
	assert.NotEqual(t, "0", x.read("via-proxy.rc"), "the workspace's proxy endpoint closed with it: %s", x.read("via-proxy.out"))
	tmp := x.read("tmp.path")
	assert.True(t, strings.HasPrefix(tmp, runtimeDir) || strings.HasPrefix(tmp, "/private"+runtimeDir), "its TMPDIR %s is under the workspace's runtime directory %s", tmp, runtimeDir)
	switch x.strategy {
	case sandbox.None:
		assert.Equal(t, "0", x.read("direct.rc"), "with no confinement it reaches the network itself: %s", x.read("direct.out"))
		assert.Equal(t, "upstream says hi", x.read("direct.out"))
		assert.Equal(t, "0", x.read("tmp.rc"), "and makes its temporary directory again after Close removed it: %s", x.read("tmp.err"))
		_, err := os.Stat(filepath.Join(tmp, "after-close"))
		assert.NoError(t, err)
	case sandbox.Seatbelt:
		assert.NotEqual(t, "0", x.read("direct.rc"), "under Seatbelt it reaches no network of its own: %s", x.read("direct.out"))
		// Close removed the runtime directory whole (nothing of the
		// embedder's was in it), and the profile lets a command write only
		// under its temporary directory, not make the directory above it
		assert.NotEqual(t, "0", x.read("tmp.rc"), "its profile does not let it make the removed runtime directory again")
		assert.Contains(t, x.read("tmp.err"), "Operation not permitted")
		assert.NoDirExists(t, runtimeDir, "the runtime directory stays removed")
	}
	// what it wrote after Close it wrote into the root: the root stays
	// writable to it under both
	assert.NotEmpty(t, x.read("via-proxy.rc"), "it wrote into the root after the workspace closed")
}

// The command ends normally, leaving its escaped child: the child outlives
// the command's end (unless a PID namespace ends it) and then the
// workspace's Close.
func TestAnEscapedChildWhenItsCommandEnds(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			actor := fmt.Sprintf("p.esc-end%d", i)
			f, _, port := escapeFixture(t, strategy, actor)
			x := newEscapee(t, f, actor, strategy, "end")
			done := make(chan reply, 1)
			go func() {
				done <- f.call(t, actor, "shell", map[string]any{"command": escapeCommand(x.marker, port) + "; while [ ! -e release ]; do sleep 0.05; done"})
			}()
			x.launched(t)
			require.NoError(t, os.WriteFile(filepath.Join(x.root, "release"), nil, 0o644))
			r := <-done
			require.Nil(t, r.Error, "%+v", r.Error)
			assert.Equal(t, 0, r.num(t, "exit"), r.text(t))
			if !survives(t, strategy) {
				x.goneByMarker(t)
				return
			}
			require.True(t, x.alive(t), "the child that left its group outlives its command's end under %s", strategy)
			assert.Equal(t, x.pid, x.pgid, "it leads a group of its own")
			require.NoError(t, f.eng(t, actor).Close(context.Background(), "the test closed it"))
			x.afterTheEnd(t, f.Space(actor).Config.Runtime)
		})
	}
}

// The command is killed at its timeout (on_timeout kill, the test's timer):
// the engine kills the command's group, and the escaped child is not in it.
func TestAnEscapedChildWhenItsCommandIsKilled(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			actor := fmt.Sprintf("p.esc-kill%d", i)
			f, ts, port := escapeFixture(t, strategy, actor)
			x := newEscapee(t, f, actor, strategy, "kill")
			done := make(chan reply, 1)
			go func() {
				done <- f.call(t, actor, "shell", map[string]any{"command": escapeCommand(x.marker, port) + "; sleep 60"})
			}()
			x.launched(t)
			ts.fire(t, 30*time.Second)
			r := <-done
			require.Nil(t, r.Error, "%+v", r.Error)
			assert.Contains(t, r.text(t), "timed out")
			if !survives(t, strategy) {
				x.goneByMarker(t)
				return
			}
			require.True(t, x.alive(t), "the child that left its group outlives its command's kill under %s", strategy)
			require.NoError(t, f.eng(t, actor).Close(context.Background(), "the test closed it"))
			x.afterTheEnd(t, f.Space(actor).Config.Runtime)
		})
	}
}

// The workspace is closed while the command runs: Close kills the
// command's group, and the escaped child is not in it.
func TestAnEscapedChildWhenItsWorkspaceIsClosed(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			actor := fmt.Sprintf("p.esc-close%d", i)
			f, _, port := escapeFixture(t, strategy, actor)
			x := newEscapee(t, f, actor, strategy, "close")
			done := make(chan reply, 1)
			go func() {
				done <- f.call(t, actor, "shell", map[string]any{"command": escapeCommand(x.marker, port) + "; sleep 60"})
			}()
			x.launched(t)
			require.NoError(t, f.eng(t, actor).Close(context.Background(), "the test closed it"))
			select {
			case r := <-done:
				if r.Error != nil {
					assert.Equal(t, engine.CodeClosed, r.Error.Code)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the call that waited on the command was never answered")
			}
			x.afterTheEnd(t, f.Space(actor).Config.Runtime)
		})
	}
}

// holdArg makes the test binary a program that writes its pid to the file
// it is given and runs until it is killed: a program that is not one of the
// system's own, which the engine's look finds on macOS too.
const holdArg = "workspace-test-hold"

// holdMain is the test binary as holdArg makes it.
func holdMain(args []string) {
	if len(args) > 0 {
		_ = os.WriteFile(args[0]+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o644)
		_ = os.Rename(args[0]+".tmp", args[0])
	}
	for {
		<-time.After(time.Hour)
	}
}

// heldCommand starts the test binary, detached from the command's group by
// setsid, holding the marker as its last argument, and waits until it
// runs; then it waits for the file release before it ends, when hold is
// set.
func heldCommand(t *testing.T, marker string, hold bool) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	half := len(marker) / 2
	split := marker[:half] + `"` + marker[half:] + `"`
	cmd := `/usr/bin/perl -MPOSIX -e 'POSIX::setsid() > 0 or die "setsid: $!"; exec @ARGV or die "exec: $!"' ` +
		exe + ` ` + holdArg + ` held.pid ` + split + ` </dev/null >/dev/null 2>&1 & ` +
		`while [ ! -e held.pid ]; do sleep 0.05; done`
	if hold {
		cmd += `; while [ ! -e release ]; do sleep 0.05; done`
	}
	return cmd
}

// A program a command detached from its group, that is not one of the
// system's own, ends with the command where the engine looks (none and
// Seatbelt on macOS, none on Linux), and the command's result says so with
// what to do instead; under bubblewrap the command's PID namespace ends it,
// and the result says nothing, since the engine cannot tell.
func TestADetachedProgramEndsWithItsCommand(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			actor := fmt.Sprintf("p.det%d", i)
			f, _, _ := escapeFixture(t, strategy, actor)
			x := newEscapee(t, f, actor, strategy, "held")
			done := make(chan reply, 1)
			go func() { done <- f.call(t, actor, "shell", map[string]any{"command": heldCommand(t, x.marker, true)}) }()
			// the pid file is written by the program itself, after perl's
			// setsid and exec: perl, before them, carries the marker too
			exists(t, filepath.Join(x.root, "held.pid"))
			guard := time.After(10 * time.Second)
			for !x.alive(t) {
				select {
				case <-guard:
					t.Fatalf("no process carries the marker %s", x.marker)
				default:
					runtime.Gosched()
				}
			}
			assert.Equal(t, x.pid, x.pgid, "it leads a group of its own: it left the command's")
			require.NoError(t, os.WriteFile(filepath.Join(x.root, "release"), nil, 0o644))
			r := <-done
			require.Nil(t, r.Error, "%+v", r.Error)
			x.goneByMarker(t)
			if strategy == sandbox.Bubblewrap {
				assert.NotContains(t, r.text(t), "detached")
				return
			}
			assert.Contains(t, r.text(t), "1 program it detached from itself was ended with it (", "the result says what its end ended")
			assert.Contains(t, r.text(t), "a program a command starts ends with the command", "why")
			assert.Contains(t, r.text(t), `start it with shell {"command": "…", "background": true}`, "and the call that keeps one running")
		})
	}
}

// While a background process runs, what it detached is listed with it
// (Engine.Detached), and its kill ends it too, which its entry then says.
func TestABackgroundProcessesDetachedProgramIsListedAndKilledWithIt(t *testing.T) {
	for i, strategy := range strategies(t) {
		if strategy == sandbox.Bubblewrap {
			continue // the engine does not look there: the namespace ends it
		}
		t.Run(strategy, func(t *testing.T) {
			actor := fmt.Sprintf("p.detbg%d", i)
			f := newProcFixture(t)
			openShell(t, f.shellFixture, actor, strategy)
			x := newEscapee(t, f.shellFixture, actor, strategy, "bg")
			e := f.eng(t, actor)
			done := make(chan reply, 1)
			go func() {
				done <- f.do(t, actor, "x", "shell", map[string]any{"command": heldCommand(t, x.marker, false) + "; sleep 60", "background": true})
			}()
			f.ts.fire(t, time.Second)
			r := <-done
			require.Nil(t, r.Error, "%+v", r.Error)
			id := r.str(t, "process")
			exists(t, filepath.Join(x.root, "held.pid"))
			require.True(t, x.alive(t))
			got := e.Detached(id)
			require.Len(t, got.Running, 1, "the detached program is listed with the process that started it")
			pid := x.pid
			assert.Equal(t, pid, got.Running[0].PID)

			kill := f.do(t, actor, "x2", "process", map[string]any{"action": "kill", "id": id})
			require.Nil(t, kill.Error, "%+v", kill.Error)
			x.goneByMarker(t)
			guard := time.After(10 * time.Second)
			for e.Detached(id).EndedTotal == 0 {
				select {
				case <-guard:
					t.Fatal("the process's end never said what it ended")
				default:
					runtime.Gosched()
				}
			}
			got = e.Detached(id)
			assert.Empty(t, got.Running)
			require.Len(t, got.Ended, 1)
			assert.Equal(t, pid, got.Ended[0].PID, "%+v", got)
		})
	}
}
