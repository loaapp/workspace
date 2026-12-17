package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/sandbox"
)

// timers is the engine's injected timer (Config.After): every timer the
// engine arms is a channel the test fires, so a timeout is the test's, never
// the wall clock's.
type timers struct {
	mu    sync.Mutex
	asked []timer
	cond  chan struct{}
}

type timer struct {
	d  time.Duration
	ch chan time.Time
}

func newTimers() *timers { return &timers{cond: make(chan struct{}, 64)} }

func (ts *timers) after(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ts.mu.Lock()
	ts.asked = append(ts.asked, timer{d: d, ch: ch})
	ts.mu.Unlock()
	ts.cond <- struct{}{}
	return ch
}

// fire waits for a timer of d (a hang guard of 10s) and fires it.
func (ts *timers) fire(t *testing.T, d time.Duration) {
	t.Helper()
	guard := time.After(10 * time.Second)
	for {
		ts.mu.Lock()
		for i, x := range ts.asked {
			if x.d == d {
				ts.asked = append(ts.asked[:i], ts.asked[i+1:]...)
				ts.mu.Unlock()
				x.ch <- time.Time{}
				return
			}
		}
		ts.mu.Unlock()
		select {
		case <-ts.cond:
		case <-guard:
			t.Fatalf("no timer of %s was armed", d)
		}
	}
}

// withTimers gives the engines the fixture makes from here on the test's
// timers and an output ceiling small enough to pass in a test.
func (f *shellFixture) withTimers(t *testing.T, ts *timers, maxOutput int64) {
	t.Helper()
	f.Config.After, f.Config.MaxOutputBytes = ts.after, maxOutput
}

func (f *shellFixture) call(t *testing.T, actor, method string, args any) reply {
	t.Helper()
	return f.do(t, actor, "x", method, args)
}

// openShell opens a workspace of actor under strategy.
func openShell(t *testing.T, f *shellFixture, actor, strategy string) {
	t.Helper()
	f.Policy.Sandbox = strategy
	open := f.call(t, actor, "open", map[string]any{})
	require.Nil(t, open.Error, "%+v", open.Error)
}

// shell runs one command (docs/coding-tools-design.md §2.7): bash -c in the
// clone's root under the workspace's sandbox, stdout and stderr merged in
// order, the exit code stated; a cwd inside the clone moves it, one outside
// is refused. Under every strategy the machine has.
func TestShellRunsOneCommandInTheWorkspace(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			f := newShellFixture(t, nil, hosts{})
			actor := fmt.Sprintf("p.s%d", i)
			openShell(t, f, actor, strategy)
			w := f.Space(actor)

			r := f.call(t, actor, "shell", map[string]any{"command": "echo one; echo two >&2; echo three; pwd; exit 3"})
			require.Nil(t, r.Error, "%+v", r.Error)
			assert.Equal(t, 3, r.num(t, "exit"))
			out := r.str(t, "output")
			assert.Equal(t, "one\ntwo\nthree\n"+w.Root+"\n", out, "merged in order")
			assert.Contains(t, r.text(t), "exit code 3")
			assert.Equal(t, "coding.exec", r.Fact.Kind)
			assert.Equal(t, strategy, r.str(t, "sandbox"))

			require.NoError(t, os.MkdirAll(filepath.Join(w.Root, "src", "a"), 0o755))
			r = f.call(t, actor, "shell", map[string]any{"command": "pwd", "cwd": "src/a"})
			require.Nil(t, r.Error)
			assert.Equal(t, filepath.Join(w.Root, "src", "a")+"\n", r.str(t, "output"))
			for _, bad := range []string{"..", "/tmp", "calc.go", "nope"} {
				r = f.call(t, actor, "shell", map[string]any{"command": "pwd", "cwd": bad})
				require.NotNil(t, r.Error, bad)
				assert.True(t, strings.HasPrefix(r.Error.Code, "req.invalid") || strings.HasPrefix(r.Error.Code, "not_found"), "%s: %s", bad, r.Error.Code)
			}
			r = f.call(t, actor, "shell", map[string]any{"command": ""})
			require.NotNil(t, r.Error)
		})
	}
}

// Output past coding.shell.output_chars comes back as its head and its tail
// with the count elided between, and the whole output is kept in the
// workspace's state: its reference reads back with the read operation.
func TestShellOutputIsCappedAndSpilled(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	f.withTimers(t, newTimers(), 0)
	f.Policy.Shell = &engine.Shell{OutputChars: 200}
	openShell(t, f, "p.o", sandbox.None)
	r := f.call(t, "p.o", "shell", map[string]any{"command": "seq 1 2000"})
	require.Nil(t, r.Error, "%+v", r.Error)
	out := r.str(t, "output")
	assert.True(t, strings.HasPrefix(out, "1\n2\n3\n"), out)
	assert.True(t, strings.HasSuffix(out, "1999\n2000\n"), out)
	assert.Contains(t, out, "characters elided")
	assert.Less(t, len(out), 400)
	ref := r.str(t, "output_ref")
	require.NotEmpty(t, ref)
	assert.Contains(t, r.text(t), ref)

	back := f.call(t, "p.o", "read", map[string]any{"path": "artifact:" + ref, "offset": 1999})
	require.Nil(t, back.Error, "%+v", back.Error)
	assert.Contains(t, back.text(t), "1999: 1999")
	assert.Contains(t, back.text(t), "2000: 2000")
	miss := f.call(t, "p.o", "read", map[string]any{"path": "artifact:art_nope"})
	require.NotNil(t, miss.Error)

	small := f.call(t, "p.o", "shell", map[string]any{"command": "echo short"})
	assert.Empty(t, small.Result["output_ref"], "nothing stored when it all fit")
}

// A command that outruns its timeout has its process group killed and says
// so with the output it made (coding.shell.on_timeout: kill); a timeout
// past coding.shell.max_timeout is held to it. The timer is the engine's
// injected one.
func TestShellTimeoutKillsTheProcessGroup(t *testing.T) {
	ts := newTimers()
	f := newShellFixture(t, nil, hosts{})
	f.withTimers(t, ts, 0)
	f.Policy.Shell = &engine.Shell{Timeout: engine.Duration(7 * time.Second), MaxTimeout: engine.Duration(9 * time.Second), OnTimeout: "kill"}
	openShell(t, f, "p.t", sandbox.None)
	w := f.Space("p.t")
	ready := filepath.Join(w.Root, "ready")
	done := make(chan reply, 1)
	go func() {
		done <- f.call(t, "p.t", "shell", map[string]any{"command": "echo started; sleep 30 & echo bg=$!; touch ready; sleep 30", "timeout": 60})
	}()
	exists(t, ready)
	ts.fire(t, 9*time.Second) // asked for 60, held to the ceiling
	r := <-done
	require.Nil(t, r.Error, "%+v", r.Error)
	assert.True(t, r.Result["timed_out"] != nil && string(r.Result["timed_out"]) == "true", string(r.Result["timed_out"]))
	assert.Contains(t, r.str(t, "output"), "started")
	assert.Contains(t, r.text(t), "timed out after 9s")
	var bg int
	for _, l := range strings.Split(r.str(t, "output"), "\n") {
		if v, ok := strings.CutPrefix(l, "bg="); ok {
			bg, _ = strconv.Atoi(v)
		}
	}
	require.NotZero(t, bg)
	gone(t, bg)

	go func() { done <- f.call(t, "p.t", "shell", map[string]any{"command": "sleep 30"}) }()
	ts.fire(t, 7*time.Second) // the default
	r = <-done
	assert.Equal(t, "true", string(r.Result["timed_out"]))
}

// exists waits (a hang guard of 10s, never a sleep) until path exists: the
// command got that far.
func exists(t *testing.T, path string) {
	t.Helper()
	guard := time.After(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-guard:
			t.Fatalf("%s never appeared", path)
		default:
			runtime.Gosched()
		}
	}
}

// gone waits (a hang guard of 10s, never a sleep) until pid is no process:
// the group's kill reached what the command left running.
func gone(t *testing.T, pid int) {
	t.Helper()
	guard := time.After(10 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		select {
		case <-guard:
			t.Fatalf("process %d outlived its group's kill", pid)
		default:
			runtime.Gosched()
		}
	}
}

// A command that prints past the output ceiling (64 MiB on a node; the
// test's is smaller) is killed and the result says so.
func TestShellKillsAFlood(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	f.withTimers(t, newTimers(), 1<<20)
	openShell(t, f, "p.f", sandbox.None)
	r := f.call(t, "p.f", "shell", map[string]any{"command": "yes flood"})
	require.Nil(t, r.Error, "%+v", r.Error)
	assert.Equal(t, "true", string(r.Result["output_killed"]))
	assert.Contains(t, r.text(t), "killed")
	assert.NotEmpty(t, r.str(t, "output_ref"))
}

// What a command prints of a coding.env reference's value is redacted: the
// output names the variable, never the value.
func TestShellRedactsTheReferencesValues(t *testing.T) {
	f := newShellFixture(t, secretsMap{"npm": "tok-very-secret"}, hosts{})
	f.withTimers(t, newTimers(), 0)
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm", "PLAIN": "visible"}
	openShell(t, f, "p.r", sandbox.None)
	r := f.call(t, "p.r", "shell", map[string]any{"command": "echo $NPM_TOKEN $PLAIN"})
	require.Nil(t, r.Error)
	assert.Equal(t, "[NPM_TOKEN] visible\n", r.str(t, "output"))
	raw, _ := json.Marshal(r)
	assert.NotContains(t, string(raw), "tok-very-secret")
}

// What stands for a secret's value is the embedder's to say: an embedder
// whose configuration names the variable in its own way has the output name
// it that way.
func TestTheTextThatStandsForASecretIsTheEmbedders(t *testing.T) {
	f := newShellFixture(t, secretsMap{"npm": "tok-very-secret"}, hosts{})
	f.withTimers(t, newTimers(), 0)
	f.Config.SecretLabel = func(name string) string { return "<env:" + name + ">" }
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
	openShell(t, f, "p.r", sandbox.None)
	r := f.call(t, "p.r", "shell", map[string]any{"command": "echo $NPM_TOKEN"})
	require.Nil(t, r.Error)
	assert.Equal(t, "<env:NPM_TOKEN>\n", r.str(t, "output"))

	secrets := map[string]string{"A": "value-of-a", "B": "abc"}
	assert.Equal(t, "[A] abc", engine.Redact("value-of-a abc", secrets), "a value under four characters is not replaced")
	assert.Equal(t, "{A}", engine.RedactAs("value-of-a", secrets, func(n string) string { return "{" + n + "}" }))
}

// A command that printed a file whole (cat, head, tail or sed -n of one
// file, no pipe) showed it: the workspace may edit it after (the
// read-before-write rule, docs/coding-tools-design.md §2.3).
func TestShellShowsAFilePrintedWhole(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	f.withTimers(t, newTimers(), 0)
	openShell(t, f, "p.c", sandbox.None)
	r := f.call(t, "p.c", "shell", map[string]any{"command": "cat calc.go"})
	require.Nil(t, r.Error)
	require.Contains(t, r.State.Shown, "calc.go")
	edit := f.call(t, "p.c", "edit", map[string]any{"path": "calc.go", "old_string": "a - b", "new_string": "a + b", "shown": r.State.Shown["calc.go"]})
	require.Nil(t, edit.Error, "%+v", edit.Error)

	for _, cmd := range []string{"cat calc.go | head -1", "head -1 calc.go", "cat calc.go nope.go"} {
		r := f.call(t, "p.c", "shell", map[string]any{"command": cmd})
		assert.NotContains(t, r.State.Shown, "calc.go", cmd)
	}
	dirty := f.call(t, "p.c", "shell", map[string]any{"command": "echo x > new.txt"})
	require.NotNil(t, dirty.State.Dirty)
	assert.True(t, *dirty.State.Dirty, "the shell's changes are the tree's")
}

// Without the sandbox the environment asks for, nothing runs: the command
// is refused with unavailable.sandbox and its reason.
func TestShellWithoutTheSandboxRunsNothing(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	f.Config.Sandbox = sandbox.NewNode([]sandbox.Probe{{Name: sandbox.Seatbelt, Reason: "sandbox-exec is not on this node's PATH"}, {Name: sandbox.Bubblewrap, Reason: "no bwrap"}},
		[]string{sandbox.Seatbelt, sandbox.Bubblewrap}, nil)
	openShell(t, f, "p.u", sandbox.Auto)
	w := f.Space("p.u")
	r := f.call(t, "p.u", "shell", map[string]any{"command": "touch ran"})
	require.NotNil(t, r.Error)
	assert.Equal(t, sandbox.CodeUnavailable, r.Error.Code)
	assert.Contains(t, r.Error.Reason, "sandbox-exec")
	_, err := os.Stat(filepath.Join(w.Root, "ran"))
	assert.True(t, os.IsNotExist(err))
}

// The check gate runs coding.check.<language> through the shell: under the
// workspace's sandbox, the candidate's path as its argument; a non-zero
// exit rejects the edit and keeps the file.
func TestTheCheckGateRunsThroughTheShell(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	f.withTimers(t, newTimers(), 0)
	f.Policy.Check = map[string]string{"go": "grep -q 'a + b'"}
	openShell(t, f, "p.k", sandbox.None)
	shown := f.call(t, "p.k", "read", map[string]any{"path": "calc.go"}).State.Shown["calc.go"]
	bad := f.call(t, "p.k", "edit", map[string]any{"path": "calc.go", "old_string": "a - b", "new_string": "a * b", "shown": shown})
	require.NotNil(t, bad.Error)
	assert.Equal(t, "conflict.check_failed", bad.Error.Code)
	require.Contains(t, bad.Error.Details, fault.Detail{Code: engine.DetailCheckApplied, Value: "no"}, "the gate ran before anything was written")
	good := f.call(t, "p.k", "edit", map[string]any{"path": "calc.go", "old_string": "a - b", "new_string": "a + b", "shown": shown})
	require.Nil(t, good.Error, "%+v", good.Error)
}

// git works in a workspace's commands though its repository is elsewhere: a
// placed tree is a work tree of a mirror, or of a clone a person has, both
// outside the root and under what the sandbox hides. The engine asks git
// where the tree's repository is and lets a command reach it, without the
// embedder naming a mirror. Under every strategy the machine has.
func TestGitWorksInACommandThoughTheRepositoryIsElsewhere(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			f := newShellFixture(t, nil, hosts{})
			f.local = filepath.Join(f.Roots, "mine")
			enginetest.Git(t, f.Roots, "clone", f.Remote, f.local)
			f.Config.Hidden = []string{f.Home, f.Roots}
			f.Policy.Sandbox = strategy
			for _, name := range []string{fmt.Sprintf("p.g%d", i), fmt.Sprintf("p.gl%d", i)} {
				sp, err := f.open(t, name, openInput{Local: strings.Contains(name, "gl")})
				require.NoError(t, err)
				r := f.call(t, name, "shell", map[string]any{"command": "git rev-parse HEAD && git status --short"})
				require.Nil(t, r.Error, "%+v", r.Error)
				assert.Equal(t, 0, r.num(t, "exit"), r.str(t, "output"))
				// macOS's git is a shim that also complains of a cache it keeps
				// outside every sandbox, so the head is looked for among the lines
				assert.Contains(t, strings.Split(r.str(t, "output"), "\n"), sp.Placed.Head)
			}
		})
	}
}

// A diff too long to carry inline is cut in the reply, and the whole of it
// is kept in the workspace's state under a reference that reads back.
func TestALongDiffIsKeptInTheState(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	openShell(t, f, "p.d", sandbox.None)
	w := f.Space("p.d")
	var big strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&big, "line %d of a long file\n", i)
	}
	require.NoError(t, os.WriteFile(filepath.Join(w.Root, "calc.go"), []byte(big.String()), 0o644))
	d := f.call(t, "p.d", "diff", nil)
	require.Nil(t, d.Error, "%+v", d.Error)
	assert.Equal(t, "true", string(d.Result["diff_truncated"]))
	ref := d.str(t, "diff_ref")
	require.NotEmpty(t, ref)
	whole, err := w.State.GetBlob(context.Background(), ref)
	require.NoError(t, err)
	assert.Greater(t, len(whole), engine.MaxInlineDiff)
	assert.Contains(t, string(whole), "+line 19999 of a long file")
	back := f.call(t, "p.d", "read", map[string]any{"path": "artifact:" + ref, "limit": 3})
	require.Nil(t, back.Error, "%+v", back.Error)
	assert.Contains(t, back.text(t), "diff --git")
}
