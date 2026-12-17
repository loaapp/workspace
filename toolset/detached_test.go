package toolset_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/internal/testenv"
	"github.com/loaapp/workspace/mcp"
)

// holdArg makes the test binary a program that writes its pid to the file
// it is given and runs until it is killed: a program that is not one of
// the system's own, which the engine finds on macOS too when it detaches.
const holdArg = "workspace-test-hold"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == holdArg {
		_ = os.WriteFile(os.Args[2]+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o644)
		_ = os.Rename(os.Args[2]+".tmp", os.Args[2])
		for {
			<-time.After(time.Hour)
		}
	}
	os.Exit(m.Run())
}

// detaching is a command line that starts the test binary detached from
// the command's group (perl's setsid), writing its pid to file, and waits
// until it runs.
func detaching(t *testing.T, file string) string {
	t.Helper()
	if _, err := os.Stat("/usr/bin/perl"); err != nil {
		testenv.Skip(t, "/usr/bin/perl is not on this machine: the test's program leaves its group with perl's setsid")
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	return `/usr/bin/perl -MPOSIX -e 'POSIX::setsid() > 0 or die "setsid: $!"; exec @ARGV or die "exec: $!"' ` +
		exe + ` ` + holdArg + ` ` + file + ` </dev/null >/dev/null 2>&1 & while [ ! -e ` + file + ` ]; do sleep 0.05; done`
}

func pidOf(t *testing.T, path string) int {
	t.Helper()
	guard := time.After(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		select {
		case <-guard:
			t.Fatalf("%s never appeared", path)
		default:
			runtime.Gosched()
		}
	}
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	pid, err := strconv.Atoi(string(b))
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL); _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

// A program a command detached from itself ends with the command, and the
// command's result says so in `detached`; a background process's detached
// program is listed with it while it runs, and ended by its kill, whose
// result says so.
func TestADetachedProgramIsSaidAndEndsWithItsCommand(t *testing.T) {
	f, ts := cmdFixture(t, nil)
	r := f.ok(t, "shell", map[string]any{"command": detaching(t, "held.pid")})
	pid := pidOf(t, filepath.Join(f.sp.Root, "held.pid"))
	assert.Equal(t, "exited", r["state"])
	d, _ := r["detached"].(map[string]any)
	require.NotNil(t, d, "the command's result says what its end ended: %v", r)
	assert.Equal(t, float64(1), d["ended"])
	require.Len(t, d["names"], 1)
	assert.Contains(t, filepath.Base(mustExe(t)), d["names"].([]any)[0], "named by its program")
	assert.True(t, gone(pid), "the detached program ended with its command")

	call := f.async(t, context.Background(), "shell", map[string]any{"command": detaching(t, "bg.pid") + "; sleep 60", "background": true})
	f.running(t, 1)
	ts.fire(t, "shell p2 bound")
	b := got(t, call)
	require.Nil(t, b.ref, "%+v", b.ref)
	bg := pidOf(t, filepath.Join(f.sp.Root, "bg.pid"))
	list := f.ok(t, "process_list", map[string]any{})
	procs := list["processes"].([]any)
	require.Len(t, procs, 1)
	det, _ := procs[0].(map[string]any)["detached"].(map[string]any)
	require.NotNil(t, det, "a running process's detached program is listed with it: %v", procs[0])
	assert.Equal(t, float64(1), det["running"])

	k := f.ok(t, "process_kill", map[string]any{"process": "p2"})
	assert.Equal(t, "killed", k["state"])
	kd, _ := k["detached"].(map[string]any)
	require.NotNil(t, kd, "the kill's result says what it ended beyond the group: %v", k)
	assert.Equal(t, float64(1), kd["ended"])
	assert.True(t, gone(bg), "the kill ended the detached program with the process")
}

func mustExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return exe
}

// gone says pid is no process that is alive (signal 0 reaches a zombie, and
// init reaps an orphan it is given at once).
func gone(pid int) bool {
	guard := time.After(10 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		select {
		case <-guard:
			return false
		default:
			runtime.Gosched()
		}
	}
	return true
}

// The sentence a model reads when a command's end ended what it had
// detached: which programs, why (a program a command starts ends with the
// command), and the call that keeps one running. It is in the result only
// when something was ended: on shell's text form, on process_kill, and on a
// process_wait that saw the process end.
func TestTheDetachedSentenceIsSaidWhenItHappensAndOnlyThen(t *testing.T) {
	f, ts := cmdFixture(t, nil)
	srv := httptest.NewServer(mcp.Handler(f.reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	ctx := context.Background()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	require.NoError(t, err)
	defer session.Close()
	shellText := func(command string) string {
		t.Helper()
		res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{"command": command}})
		require.NoError(t, err)
		require.False(t, res.IsError)
		header, _, _ := strings.Cut(res.Content[0].(*sdk.TextContent).Text, "\n---\n")
		return header
	}
	name := filepath.Base(mustExe(t))
	name = name[:min(len(name), 15)]
	says := func(t *testing.T, text string) {
		t.Helper()
		text = strings.ReplaceAll(text, `\"`, `"`) // as the text form's header quotes it
		assert.Contains(t, text, name, "which program was ended")
		assert.Contains(t, text, "a program a command starts ends with the command", "why")
		assert.Contains(t, text, `start it with shell {"command": "…", "background": true}`, "the call that keeps one running")
	}

	header := shellText(detaching(t, "fg.pid"))
	pidOf(t, filepath.Join(f.sp.Root, "fg.pid"))
	says(t, header)
	assert.NotContains(t, shellText("echo plain"), "detached", "a command that detached nothing says nothing of it")

	// process_kill of a background process that detached a program
	call := f.async(t, ctx, "shell", map[string]any{"command": detaching(t, "k.pid") + "; sleep 60", "background": true})
	f.running(t, 1)
	ts.fire(t, "shell p3 bound")
	require.Nil(t, got(t, call).ref)
	pidOf(t, filepath.Join(f.sp.Root, "k.pid"))
	k := f.ok(t, "process_kill", map[string]any{"process": "p3"})
	kd, _ := k["detached"].(map[string]any)
	require.NotNil(t, kd, "%v", k)
	says(t, fmt.Sprint(kd["note"]))

	plain := f.async(t, ctx, "shell", map[string]any{"command": "sleep 60", "background": true})
	f.running(t, 1)
	ts.fire(t, "shell p4 bound")
	require.Nil(t, got(t, plain).ref)
	k = f.ok(t, "process_kill", map[string]any{"process": "p4"})
	assert.NotContains(t, k, "detached", "a kill that ended nothing beyond the group says nothing of it")

	// process_wait that sees a background process end
	call = f.async(t, ctx, "shell", map[string]any{"command": detaching(t, "w.pid") + "; while [ ! -e end ]; do sleep 0.05; done", "background": true})
	f.running(t, 1)
	ts.fire(t, "shell p5 bound")
	require.Nil(t, got(t, call).ref)
	pidOf(t, filepath.Join(f.sp.Root, "w.pid"))
	wait := f.async(t, ctx, "process_wait", map[string]any{"process": "p5", "until": "exit"})
	f.touch(t, "end")
	w := got(t, wait)
	require.Nil(t, w.ref, "%+v", w.ref)
	assert.Equal(t, "exited", w.result["state"])
	wd, _ := w.result["detached"].(map[string]any)
	require.NotNil(t, wd, "%v", w.result)
	says(t, fmt.Sprint(wd["note"]))

	call = f.async(t, ctx, "shell", map[string]any{"command": "while [ ! -e end2 ]; do sleep 0.05; done", "background": true})
	f.running(t, 1)
	ts.fire(t, "shell p6 bound")
	require.Nil(t, got(t, call).ref)
	wait = f.async(t, ctx, "process_wait", map[string]any{"process": "p6", "until": "exit"})
	f.touch(t, "end2")
	w = got(t, wait)
	require.Nil(t, w.ref, "%+v", w.ref)
	assert.NotContains(t, w.result, "detached", "a wait on a process that detached nothing says nothing of it")
}
