package toolset_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/egress"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/proxy"
	"github.com/loaapp/workspace/internal/testenv"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// timers are the timers in the test's hands: a timer fires when the test
// fires it, so a bound passes when the test says and nothing sleeps. A
// timer a held call arms has a name that says which call armed it and for
// what, and the test fires it by that name: two timers of one length are
// never taken for each other. A timer of the engine's own has only its
// length.
type timers struct {
	mu    sync.Mutex
	asked []asked
	armed chan struct{}
	// seq numbers the timers as they are armed; floor is the number below
	// which a timer is one an earlier call left behind and is not fired.
	seq, floor int
}

type asked struct {
	name string
	d    time.Duration
	ch   chan time.Time
	seq  int
}

// mark says the timers armed so far are behind the test: the next fire is
// of one armed from here on. For a test that makes the same call twice.
func (ts *timers) mark() {
	ts.mu.Lock()
	ts.floor = ts.seq
	ts.mu.Unlock()
}

func newTimers() *timers { return &timers{armed: make(chan struct{}, 256)} }

func (ts *timers) arm(name string, d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ts.mu.Lock()
	ts.seq++
	ts.asked = append(ts.asked, asked{name: name, d: d, ch: ch, seq: ts.seq})
	ts.mu.Unlock()
	select {
	case ts.armed <- struct{}{}:
	default:
	}
	return ch
}

// timer is the tools' named timer; after the engine's, which has no name.
func (ts *timers) timer(name string, d time.Duration) <-chan time.Time { return ts.arm(name, d) }
func (ts *timers) after(d time.Duration) <-chan time.Time              { return ts.arm("", d) }

// fire waits for the timer of that name to be armed and fires it. The guard
// is against a hang.
func (ts *timers) fire(t *testing.T, name string) {
	t.Helper()
	ts.fireWhere(t, "named "+name, func(x asked) bool { return x.name == name })
}

// fireAfter fires a timer of the engine's own, which is known by its length.
func (ts *timers) fireAfter(t *testing.T, d time.Duration) {
	t.Helper()
	ts.fireWhere(t, "of the engine's, of "+d.String(), func(x asked) bool { return x.name == "" && x.d == d })
}

func (ts *timers) fireWhere(t *testing.T, what string, is func(asked) bool) {
	t.Helper()
	guard := time.After(20 * time.Second)
	for {
		ts.mu.Lock()
		for i, x := range ts.asked {
			if is(x) && x.seq > ts.floor {
				ts.asked = append(ts.asked[:i], ts.asked[i+1:]...)
				ts.mu.Unlock()
				x.ch <- time.Time{}
				return
			}
		}
		var have []string
		for _, x := range ts.asked {
			have = append(have, fmt.Sprintf("%q (%s)", x.name, x.d))
		}
		ts.mu.Unlock()
		select {
		case <-ts.armed:
		case <-guard:
			t.Fatalf("no timer %s was armed; armed and not fired: %v", what, have)
		default:
			runtime.Gosched()
		}
	}
}

// cmdFixture is the tools over an engine whose timers the test holds.
func cmdFixture(t *testing.T, change func(*enginetest.Fixture)) (*fixture, *timers) {
	t.Helper()
	ts := newTimers()
	f := newFixtureWith(t, toolset.Config{Timer: ts.timer}, func(f *enginetest.Fixture) {
		f.Config.After = ts.after
		if change != nil {
			change(f)
		}
	})
	return f, ts
}

// async calls a tool on another goroutine, for a call the test lets go of
// by firing a timer or making a file.
func (f *fixture) async(t *testing.T, ctx context.Context, name string, args map[string]any) <-chan answer {
	t.Helper()
	done := make(chan answer, 1)
	raw, _ := json.Marshal(args)
	go func() {
		out, ref := f.reg.Call(ctx, name, raw)
		var m map[string]any
		if ref == nil {
			_ = json.Unmarshal(out, &m)
		}
		done <- answer{m, ref}
	}()
	return done
}

type answer struct {
	result map[string]any
	ref    *tool.Refusal
}

func got(t *testing.T, done <-chan answer) answer {
	t.Helper()
	select {
	case a := <-done:
		return a
	case <-time.After(20 * time.Second):
		t.Fatal("the call never answered")
		return answer{}
	}
}

func (f *fixture) touch(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(f.sp.Root, name), nil, 0o644))
}

// running waits until n of the workspace's processes are running.
func (f *fixture) running(t *testing.T, n int) {
	t.Helper()
	guard := time.After(20 * time.Second)
	for {
		rows, err := f.sp.Engine.ProcessRows(context.Background())
		require.NoError(t, err)
		live := 0
		for _, r := range rows {
			if !r.Ended() {
				live++
			}
		}
		if live == n {
			return
		}
		select {
		case <-guard:
			var said []string
			for _, r := range rows {
				out, _ := f.sp.Engine.Output(context.Background(), r.ID, -1, 300)
				said = append(said, fmt.Sprintf("%s %q %s exit %d %q: %q", r.ID, r.Command, r.State, r.Exit, r.Reason, out.Bytes))
			}
			t.Fatalf("%d processes are running, not %d:\n%s\n%s", live, n, strings.Join(said, "\n"), processTable())
		default:
			runtime.Gosched()
		}
	}
}

// `shell` runs one command and answers its facts and its output: the
// process it was, how it ended, and that this workspace cannot say what it
// changed.
func TestShellRunsACommandAndAnswersItsFacts(t *testing.T) {
	f, _ := cmdFixture(t, nil)
	r := f.ok(t, "shell", map[string]any{"command": "echo one; echo two >&2; exit 3"})
	elapsed := r["elapsed_seconds"]
	delete(r, "elapsed_seconds")
	assert.Equal(t, map[string]any{"process": "p1", "state": "exited", "exit": float64(3), "changed": contract.ChangedUnknown,
		"output_bytes": float64(8), "cut": false, "output": "one\ntwo\n"}, r, "standard output and error together, in order")
	assert.GreaterOrEqual(t, elapsed, float64(0))

	require.NoError(t, os.Mkdir(filepath.Join(f.sp.Root, "sub"), 0o755))
	r = f.ok(t, "shell", map[string]any{"command": "pwd; cd /; export X=1", "cwd": "sub"})
	assert.Equal(t, filepath.Join(f.sp.Root, "sub")+"\n", r["output"])
	assert.Equal(t, "p2", r["process"], "every command is a process with an id")
	r = f.ok(t, "shell", map[string]any{"command": "pwd; echo x=$X"})
	assert.Equal(t, f.sp.Root+"\nx=\n", r["output"], "a cd or an export in one call means nothing to the next")

	f.refused(t, "shell", map[string]any{"command": "  "}, "req.invalid.params")
	f.refused(t, "shell", map[string]any{}, "req.invalid.params")
	f.refused(t, "shell", map[string]any{"command": "true", "cwd": "../.."}, "req.invalid.path")
	f.refused(t, "shell", map[string]any{"command": "true", "cwd": "nowhere"}, "not_found.file")
	ref := f.refused(t, "shell", map[string]any{"command": "true", "timeout": 601}, "req.invalid.params")
	assert.Equal(t, "timeout", ref.Details["field"])
	f.refused(t, "shell", map[string]any{"command": "true", "watch": []any{
		map[string]any{"name": "a", "pattern": "a"}, map[string]any{"name": "b", "pattern": "b"}, map[string]any{"name": "c", "pattern": "c"},
		map[string]any{"name": "d", "pattern": "d"}, map[string]any{"name": "e", "pattern": "e"}}}, "req.invalid.params")
}

// Over MCP `shell` is text alone: a header of its facts in the contract's
// order, a line of three dashes, then the output as it came.
func TestShellOverMCPIsTheTextForm(t *testing.T) {
	f := newFixture(t, nil)
	srv := httptest.NewServer(mcp.Handler(f.reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	ctx := context.Background()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	require.NoError(t, err)
	defer session.Close()
	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{"command": "printf 'state: fake\\n---\\nok\\n'"}})
	require.NoError(t, err)
	require.False(t, res.IsError)
	assert.Nil(t, res.StructuredContent)
	text := res.Content[0].(*sdk.TextContent).Text
	header, body, found := strings.Cut(text, "\n---\n")
	require.True(t, found)
	assert.Regexp(t, `^process: p1\nstate: exited\nexit: 0\nchanged: unknown \(stat a file before you edit it\)\noutput_bytes: 19\nelapsed_seconds: \d+\ncut: false$`, header)
	assert.Equal(t, "state: fake\n---\nok\n", body, "the output is as it came, whatever it looks like: the header ends at the first separator")
}

// A call answers when the command ends or at the call bound, whichever is
// first. A command still running at the bound runs on as a process, and the
// result says how to wait for it. process_wait is that wait, and what it
// returns is only what was printed since.
func TestACommandPastTheCallBoundRunsOnAndIsWaitedFor(t *testing.T) {
	f, ts := cmdFixture(t, nil)
	ctx := context.Background()
	call := f.async(t, ctx, "shell", map[string]any{"command": "echo started; while [ ! -e go ]; do sleep 0.05; done; echo done; exit 4"})
	f.running(t, 1)
	assert.Equal(t, true, f.ok(t, "process_wait", map[string]any{"process": "p1", "until": "output", "pattern": "^started$"})["met"], "it has printed its first line")
	ts.fire(t, "shell p1 bound")
	r := got(t, call)
	require.Nil(t, r.ref, "%+v", r.ref)
	assert.Equal(t, "running", r.result["state"])
	assert.Equal(t, "started\n", r.result["output"])
	assert.NotContains(t, r.result, "exit")
	ts.mark()
	assert.Contains(t, r.result["next"], `process_wait {"process": "p1", "until": "exit"}`)
	assert.Contains(t, r.result["next"], "do not run the command again")

	// the bound passes again while it runs: a result that says so, and the call that goes on
	wait := f.async(t, ctx, "process_wait", map[string]any{"process": "p1", "until": "exit"})
	ts.fire(t, "process_wait p1 exit bound")
	w := got(t, wait)
	require.Nil(t, w.ref, "%+v", w.ref)
	assert.Equal(t, false, w.result["met"])
	assert.Equal(t, true, w.result["timed_out"])
	assert.Equal(t, "running", w.result["state"])
	offset := w.result["next_offset"].(float64)
	assert.Contains(t, w.result["next"], fmt.Sprintf(`process_wait {"offset":%d,"process":"p1","until":"exit"}`, int(offset)))

	wait = f.async(t, ctx, "process_wait", map[string]any{"process": "p1", "until": "exit", "offset": offset})
	f.touch(t, "go")
	w = got(t, wait)
	require.Nil(t, w.ref, "%+v", w.ref)
	assert.Equal(t, true, w.result["met"])
	assert.Equal(t, false, w.result["timed_out"])
	assert.Equal(t, "exited", w.result["state"])
	assert.Equal(t, float64(4), w.result["exit"])
	assert.Equal(t, "done\n", w.result["output"], "only what was printed since the offset")
	assert.NotContains(t, w.result, "next")

	// what can no longer hold says so: neither met nor timed out
	never := f.ok(t, "process_wait", map[string]any{"process": "p1", "until": "listening"})
	assert.Equal(t, false, never["met"])
	assert.Equal(t, false, never["timed_out"])
	assert.Equal(t, "exited", never["state"])

	f.refused(t, "process_wait", map[string]any{"process": "p9", "until": "exit"}, "not_found.process")
	f.refused(t, "process_wait", map[string]any{"process": "p1", "until": "watch"}, "req.invalid.params")
	f.refused(t, "process_wait", map[string]any{"process": "p1", "until": "output"}, "req.invalid.params")
	f.refused(t, "process_wait", map[string]any{"process": "p1", "until": "output", "pattern": "("}, "req.invalid.params")
	f.refused(t, "process_wait", map[string]any{"process": "p1", "until": "soon"}, "req.invalid.params")
}

// `background` answers at once with the process and what it printed first.
// A watch declared at the start is what process_wait waits on by name; a
// pattern nobody declared is looked for in what the process prints.
func TestABackgroundCommandItsWatchesAndAWaitForALine(t *testing.T) {
	f, ts := cmdFixture(t, nil)
	ctx := context.Background()
	call := f.async(t, ctx, "shell", map[string]any{"command": "echo booting; while [ ! -e go ]; do sleep 0.05; done; echo ready on 5173; echo compiled ok; sleep 60",
		"background": true, "watch": []any{map[string]any{"name": "ready", "pattern": `^ready on \d+`}}})
	f.running(t, 1)
	ts.fire(t, "shell p1 bound")
	r := got(t, call)
	require.Nil(t, r.ref, "%+v", r.ref)
	assert.Equal(t, "running", r.result["state"])
	assert.Contains(t, r.result["next"], `process_wait {"process": "p1", "until": "listening"}`, "a background start is most often a server")
	assert.Contains(t, r.result["next"], `process_wait {"process": "p1", "until": "watch", "name": "ready"}`, "and its own watch is offered by name")
	assert.NotContains(t, r.result["next"], `"until": "exit"}`, "a wait for its exit is not what is offered")

	byName := f.async(t, ctx, "process_wait", map[string]any{"process": "p1", "until": "watch", "name": "ready"})
	byPattern := f.async(t, ctx, "process_wait", map[string]any{"process": "p1", "until": "output", "pattern": "^compiled"})
	f.touch(t, "go")
	w := got(t, byName)
	require.Nil(t, w.ref, "%+v", w.ref)
	assert.Equal(t, true, w.result["met"])
	assert.Equal(t, "ready on 5173", w.result["line"])
	assert.Equal(t, float64(len("booting\n")), w.result["line_offset"])
	assert.Equal(t, "running", w.result["state"])
	p := got(t, byPattern)
	require.Nil(t, p.ref, "%+v", p.ref)
	assert.Equal(t, true, p.result["met"])
	assert.Equal(t, "compiled ok", p.result["line"])
	assert.Equal(t, float64(len("booting\nready on 5173\n")), p.result["line_offset"])

	// a pattern is looked for from the offset given: what came before it is passed over
	ts.mark()
	after := f.async(t, ctx, "process_wait", map[string]any{"process": "p1", "until": "output", "pattern": "ready", "offset": p.result["next_offset"]})
	ts.fire(t, "process_wait p1 output ready bound")
	a := got(t, after)
	require.Nil(t, a.ref, "%+v", a.ref)
	assert.Equal(t, false, a.result["met"], "the line that says ready is before the offset")
	assert.Equal(t, true, a.result["timed_out"])

	f.refused(t, "process_wait", map[string]any{"process": "p1", "until": "watch", "name": "nope"}, "req.invalid.params")

	k := f.ok(t, "process_kill", map[string]any{"process": "p1"})
	assert.Equal(t, "killed", k["state"])
	assert.Equal(t, "killed by request", k["reason"])
	assert.Equal(t, float64(len("booting\nready on 5173\ncompiled ok\n")), k["output_bytes"], "what it printed is kept")
	again := f.ok(t, "process_kill", map[string]any{"process": "p1"})
	assert.Equal(t, k["state"], again["state"], "killing one that has ended answers its state")
	f.refused(t, "process_kill", map[string]any{"process": "p7"}, "not_found.process")
}

// A command is killed for running long only when the caller names a
// timeout; then its result says it was killed and why.
func TestATimeoutKillsTheCommand(t *testing.T) {
	f, ts := cmdFixture(t, nil)
	call := f.async(t, context.Background(), "shell", map[string]any{"command": "echo before; sleep 60", "timeout": 5})
	f.running(t, 1)
	assert.Equal(t, true, f.ok(t, "process_wait", map[string]any{"process": "p1", "until": "output", "pattern": "^before$"})["met"])
	ts.fireAfter(t, 5*time.Second)
	r := got(t, call)
	require.Nil(t, r.ref, "%+v", r.ref)
	assert.Equal(t, "killed", r.result["state"])
	assert.Contains(t, r.result["reason"], "timeout of 5s")
	assert.Equal(t, "before\n", r.result["output"], "what it printed first is in the result")
	assert.NotContains(t, r.result, "next")
}

// A call sent twice with one id runs the command once: the second is
// answered from the process the first made, and says it is a repeat. A kill
// sent twice with one id is answered from memory.
func TestACallSentTwiceRunsTheCommandOnce(t *testing.T) {
	f, _ := cmdFixture(t, nil)
	args, _ := json.Marshal(map[string]any{"command": "echo ran >> runs.txt; echo done"})
	first := &tool.Call{ID: "call-7"}
	out, ref := f.reg.Call(tool.WithCall(context.Background(), first), "shell", args)
	require.Nil(t, ref, "%+v", ref)
	assert.False(t, first.Repeated())
	second := &tool.Call{ID: "call-7"}
	again, ref := f.reg.Call(tool.WithCall(context.Background(), second), "shell", args)
	require.Nil(t, ref, "%+v", ref)
	assert.True(t, second.Repeated(), "the answer is marked as a repeat")
	var a, b map[string]any
	require.NoError(t, json.Unmarshal(out, &a))
	require.NoError(t, json.Unmarshal(again, &b))
	assert.Equal(t, a["process"], b["process"])
	assert.Equal(t, a["output"], b["output"], "the first call's answer")
	assert.Equal(t, "ran\n", f.onDisk(t, "runs.txt"), "and nothing ran twice")

	other, ref := f.reg.Call(context.Background(), "shell", args)
	require.Nil(t, ref)
	var c map[string]any
	require.NoError(t, json.Unmarshal(other, &c))
	assert.NotEqual(t, a["process"], c["process"], "without an id every call is new")

	kill, _ := json.Marshal(map[string]any{"process": a["process"]})
	k1 := &tool.Call{ID: "kill-1"}
	_, ref = f.reg.Call(tool.WithCall(context.Background(), k1), "process_kill", kill)
	require.Nil(t, ref)
	assert.False(t, k1.Repeated())
	k2 := &tool.Call{ID: "kill-1"}
	_, ref = f.reg.Call(tool.WithCall(context.Background(), k2), "process_kill", kill)
	require.Nil(t, ref)
	assert.True(t, k2.Repeated())
}

// At most eight processes run at once and at most four commands are waited
// on. The refusal does the tidying: it lists what runs, with how long each
// has run and been silent, and names the one to kill.
func TestTooManyProcessesAreRefusedWithWhatRuns(t *testing.T) {
	f, ts := cmdFixture(t, nil)
	ctx := context.Background()
	var waited []<-chan answer
	for range 4 {
		waited = append(waited, f.async(t, ctx, "shell", map[string]any{"command": "while [ ! -e go ]; do sleep 0.05; done"}))
	}
	f.running(t, 4)
	ref := f.refused(t, "shell", map[string]any{"command": "true"}, "limit.processes")
	assert.Contains(t, ref.Reason, "4 commands are being waited on")
	assert.Contains(t, ref.Now, "running: p1 `while [ ! -e go ]; do sleep 0.05; done` running ")
	assert.Contains(t, ref.Next, `process_kill {"process": "p`)

	// a background command is not waited on, and counts as a process
	for i := range 4 {
		bg := f.async(t, ctx, "shell", map[string]any{"command": "sleep 60", "background": true})
		f.running(t, 5+i)
		ts.fire(t, fmt.Sprintf("shell p%d bound", 5+i))
		require.Nil(t, got(t, bg).ref)
	}
	ref = f.refused(t, "shell", map[string]any{"command": "sleep 60", "background": true}, "limit.processes")
	assert.Contains(t, ref.Reason, "8 processes are running")
	assert.Contains(t, ref.Now, "p8 `sleep 60`")
	assert.Equal(t, "no", ref.Retry)

	f.touch(t, "go")
	for _, w := range waited {
		a := got(t, w)
		require.Nil(t, a.ref, "%+v", a.ref)
		assert.Equal(t, "exited", a.result["state"])
	}
	f.running(t, 4)
	assert.Equal(t, "exited", f.ok(t, "shell", map[string]any{"command": "true"})["state"], "a place came free")

	// what is running, unless the ended are asked for
	alive := f.ok(t, "process_list", nil)
	assert.Equal(t, float64(4), alive["total"])
	assert.Equal(t, float64(5), alive["ended"], "how many have ended is said, though they are left out")
	for _, p := range alive["processes"].([]any) {
		assert.Equal(t, "running", p.(map[string]any)["state"])
	}
	list := f.ok(t, "process_list", map[string]any{"ended": true})
	assert.Equal(t, float64(9), list["total"])
	assert.Equal(t, float64(5), list["ended"])
	procs := list["processes"].([]any)
	newest := procs[0].(map[string]any)
	assert.Equal(t, "p9", newest["process"], "the newest first")
	assert.Equal(t, "true", newest["command"])
	assert.Equal(t, "user", newest["kind"])
	assert.Equal(t, []any{}, newest["ports"])
	_, err := time.Parse(time.RFC3339, newest["started"].(string))
	assert.NoError(t, err)
	page := f.ok(t, "process_list", map[string]any{"limit": 2, "ended": true})
	assert.Len(t, page["processes"], 2)
	assert.Equal(t, true, page["cut"])
	rest := f.ok(t, "process_list", map[string]any{"limit": 50, "cursor": page["next_cursor"], "ended": true})
	assert.Len(t, rest["processes"], 7)
	assert.Equal(t, "p7", rest["processes"].([]any)[0].(map[string]any)["process"])
	assert.Equal(t, false, rest["cut"])
	f.refused(t, "process_list", map[string]any{"cursor": "nonsense"}, "req.invalid.cursor")
}

// A long output is returned as its head and its tail with what was left
// out counted; process_output pages the rest by bytes, on whole characters.
func TestALongOutputIsCutAndPagedByBytes(t *testing.T) {
	f, _ := cmdFixture(t, nil)
	r := f.ok(t, "shell", map[string]any{"command": "i=0; while [ $i -lt 4000 ]; do echo \"line $i é\"; i=$((i+1)); done"})
	total := int(r["output_bytes"].(float64))
	require.Greater(t, total, 40_000)
	assert.Equal(t, true, r["cut"])
	out := r["output"].(string)
	assert.LessOrEqual(t, len(out), contract.OutputBytes+200)
	assert.True(t, strings.HasPrefix(out, "line 0 é\n"))
	assert.True(t, strings.HasSuffix(out, "line 3999 é\n"))
	next := int(r["next_offset"].(float64))
	assert.Contains(t, out, fmt.Sprintf(`bytes left out: read them with process_output {"process": "p1", "offset": %d}`, next))

	seen := out[:strings.Index(out, "\n[… ")]
	assert.Len(t, seen, next, "the head ends where next_offset begins")
	for offset := next; ; {
		p := f.ok(t, "process_output", map[string]any{"process": "p1", "offset": offset})
		assert.Equal(t, float64(offset), p["offset"])
		assert.Equal(t, float64(total), p["total_bytes"])
		assert.Equal(t, float64(0), p["dropped_bytes"])
		part := p["output"].(string)
		assert.True(t, strings.ToValidUTF8(part, "") == part)
		assert.LessOrEqual(t, len(part), contract.OutputBytes)
		seen += part
		offset = int(p["next_offset"].(float64))
		if p["cut"] != true {
			break
		}
	}
	assert.Len(t, seen, total, "the pages are the whole output, each byte once")
	assert.True(t, strings.HasSuffix(seen, "line 3999 é\n"))

	tail := f.ok(t, "process_output", map[string]any{"process": "p1"})
	assert.Equal(t, float64(total), tail["next_offset"], "without an offset: the last of it")
	assert.Equal(t, false, tail["cut"])
	small := f.ok(t, "process_output", map[string]any{"process": "p1", "offset": 0, "limit": 8})
	assert.Equal(t, "line 0 ", small["output"], "a character is never cut in two: é is two bytes, and the eighth byte is its first")
	assert.Equal(t, float64(7), small["next_offset"])
	f.refused(t, "process_output", map[string]any{"process": "p5"}, "not_found.process")
}

// A command a call waits on that prints past the ceiling is killed, and the
// call is refused with the process and the last of what it printed. A
// process running on its own is killed too, and its row says why.
func TestOutputPastTheCeilingKillsAndSaysWhy(t *testing.T) {
	f, ts := cmdFixture(t, func(f *enginetest.Fixture) { f.Config.MaxOutputBytes = 8 << 10 })
	ref := f.refused(t, "shell", map[string]any{"command": "yes 0123456789abcdef"}, "limit.output")
	assert.Contains(t, ref.Reason, "more than 8192 bytes")
	assert.Contains(t, ref.Now, "process p1 is killed")
	assert.Contains(t, ref.Now, `"0123456789abcdef"`, "the last line it printed")
	assert.Contains(t, ref.Next, `process_output {"process": "p1"}`)
	kept := f.ok(t, "process_output", map[string]any{"process": "p1"})
	assert.Equal(t, float64(8<<10), kept["total_bytes"])
	assert.Equal(t, "killed", kept["state"])

	bg := f.async(t, context.Background(), "shell", map[string]any{"command": "sleep 0.2; yes 0123456789abcdef", "background": true})
	f.running(t, 1)
	ts.fire(t, "shell p2 bound")
	require.Nil(t, got(t, bg).ref)
	w := f.ok(t, "process_wait", map[string]any{"process": "p2", "until": "exit"})
	assert.Equal(t, "killed", w["state"])
	assert.Contains(t, w["reason"], "its output passed the ceiling")
}

// A caller that asked for progress is told the call is still waiting.
func TestAHeldCallTellsOfItsProgress(t *testing.T) {
	f, ts := cmdFixture(t, nil)
	told := make(chan string, 4)
	call := &tool.Call{Progress: func(m string) { told <- m }}
	done := f.async(t, tool.WithCall(context.Background(), call), "shell", map[string]any{"command": "while [ ! -e go ]; do sleep 0.05; done"})
	f.running(t, 1)
	ts.fire(t, "shell p1 progress")
	select {
	case m := <-told:
		assert.Contains(t, m, "process p1 is still running")
	case <-time.After(20 * time.Second):
		t.Fatal("no progress was told")
	}
	f.touch(t, "go")
	require.Nil(t, got(t, done).ref)
}

// A secret the owner exposed is in the command's environment, and its value
// in the output is replaced by its variable's name in brackets. The
// description names the variable and never the value.
func TestAnExposedSecretsValueIsReplacedInOutput(t *testing.T) {
	f, _ := cmdFixture(t, func(f *enginetest.Fixture) {
		f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
		f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
		f.Config.Secrets = func(context.Context, string) (string, error) { return "tok-very-secret", nil }
	})
	r := f.ok(t, "shell", map[string]any{"command": "echo token=$NPM_TOKEN"})
	assert.Equal(t, "token=[NPM_TOKEN]\n", r["output"])
	for _, d := range f.reg.Defs() {
		assert.NotContains(t, d.Description, "tok-very-secret")
		if d.Name == "shell" {
			assert.Contains(t, d.Description, "NPM_TOKEN")
			assert.Contains(t, d.Description, "It is not confined")
			assert.NotContains(t, d.Description, "no network", "an unconfined command has the machine's own")
			assert.Contains(t, d.Description, "after 90 seconds")
			assert.Contains(t, d.Description, "64 MiB")
			assert.Contains(t, d.Description, "neither listed nor restorable")
		}
	}
}

// The description of shell says what is true of this workspace and stays
// within a description's bound however much its owner configured.
func TestShellsDescriptionStaysWithinItsBound(t *testing.T) {
	g, err := egress.New([]string{"127.0.0.0/8"}, nil)
	require.NoError(t, err)
	px := proxy.New(proxy.Options{Guard: g})
	f, _ := cmdFixture(t, func(f *enginetest.Fixture) {
		f.Config.Proxy = px
		f.Policy.Env = map[string]string{}
		for i := range 30 {
			f.Policy.Env[fmt.Sprintf("SERVICE_%02d_SECRET_ACCESS_KEY", i)] = "secret:x"
			f.Policy.Allow = append(f.Policy.Allow, fmt.Sprintf("registry-%02d.packages.example.test", i))
		}
		f.Policy.Shell = &engine.Shell{OnTimeout: engine.OnTimeoutKill}
		f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
		f.Config.Secrets = func(context.Context, string) (string, error) { return "value", nil }
		// and everything else a description is computed from, at its longest:
		// a remote and an author with long names, snapshots of ignored files
		// a remote and an author at the longest the engine takes
		url := "https://git.example.test/" + strings.Repeat("a-long-organisation-name/", 18)
		url += strings.Repeat("r", engine.MaxRemoteURL-len(url)-len(".git")) + ".git"
		f.Config.Remote = &engine.Remote{URL: url, Push: true,
			Credential: func(context.Context) (string, error) { return "made-up", nil }}
		f.Config.Author = gitws.Identity{Name: strings.Repeat("A Very Long Name ", 20)[:engine.MaxAuthorName], Email: strings.Repeat("l", engine.MaxAuthorEmail-len("@example.test")) + "@example.test"}
		f.Config.Snapshots = steady(engine.Snapshots{Ignored: true})
	})
	listed := map[string]bool{}
	for _, d := range f.reg.Defs() {
		listed[d.Name] = true
	}
	for _, name := range []string{"git_fetch", "git_push", "git_commit", "restore_files", "file_snapshots", "shell"} {
		assert.True(t, listed[name], "%s is listed, so its description is among those measured", name)
	}
	for _, d := range f.reg.Defs() {
		assert.LessOrEqual(t, len(d.Description), 1500, d.Name)
		if d.Name == "shell" {
			assert.Contains(t, d.Description, "The proxy in its environment reaches only registry-00.packages.example.test")
			assert.Contains(t, d.Description, "is not held to that", "with no confinement the proxy is a courtesy, and that is said")
			assert.Contains(t, d.Description, "A command is killed after 120 seconds, or after `timeout`")
			assert.Contains(t, d.Description, "SERVICE_00_SECRET_ACCESS_KEY")
		}
	}
}

// processTable says how full the machine's process table is for this user,
// for a failure that a table with no room would explain: a shell that
// cannot fork ends at once.
func processTable() string {
	run := func(script string) string {
		out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput()
		if err != nil {
			return "unknown (" + err.Error() + ")"
		}
		return strings.TrimSpace(string(out))
	}
	return fmt.Sprintf("this user's processes: %s; the limit: %s", run("ps -U \"$(id -u)\" -o pid= | wc -l"),
		run("sysctl -n kern.maxprocperuid 2>/dev/null || ulimit -u"))
}

// What becomes of a command the engine would hold for a person's approval
// is the embedder's to say. Where it is run, it runs, and the description
// says nothing of approval. Where it is refused and nobody can approve, the
// refusal says so and names another way, and never tells the caller to ask
// a person who is not there.
func TestAHeldCommandRunsOrIsRefusedAsTheEmbedderSays(t *testing.T) {
	held, _ := cmdFixture(t, nil)
	require.NoError(t, os.MkdirAll(filepath.Join(held.sp.Root, "made/by/me"), 0o755))
	ref := held.refused(t, "shell", map[string]any{"command": "rm -rf made"}, "needs.approval")
	assert.Contains(t, ref.Next, "ask a person", "an embedder that can ask says so")
	assert.DirExists(t, filepath.Join(held.sp.Root, "made"))

	// the same engine's rule, with nobody to ask
	reg, err := toolset.New(toolset.Config{Engine: held.sp.Engine, NoApprover: true})
	require.NoError(t, err)
	raw, _ := json.Marshal(map[string]any{"command": "rm -rf made"})
	_, alone := reg.Call(context.Background(), "shell", raw)
	require.NotNil(t, alone)
	require.NoError(t, alone.Check())
	assert.Equal(t, "needs.approval", alone.Code)
	assert.Contains(t, alone.Now, "nobody can approve a command in this workspace")
	assert.Contains(t, alone.Next, "remove files by name")
	assert.NotContains(t, alone.Next, "ask a person")
	for _, d := range reg.Defs() {
		if d.Name == "shell" {
			assert.Contains(t, d.Description, "need approval and are refused")
		}
	}

	run, _ := cmdFixture(t, func(f *enginetest.Fixture) { f.Config.Unheld = true })
	require.NoError(t, os.MkdirAll(filepath.Join(run.sp.Root, "made/by/me"), 0o755))
	r := run.ok(t, "shell", map[string]any{"command": "rm -rf made && echo gone"})
	assert.Equal(t, "gone\n", r["output"])
	assert.NoDirExists(t, filepath.Join(run.sp.Root, "made"))
	for _, d := range run.reg.Defs() {
		if d.Name == "shell" {
			assert.NotContains(t, d.Description, "approval", "nothing is held, so nothing is said of it")
		}
	}
}

// A background start is most often a server, which does not end: its
// result says to wait until it listens, or for its watch or a line, and
// not for its exit.
func TestABackgroundStartSaysHowToWaitForAServer(t *testing.T) {
	next := toolset.BackgroundNext("p3", nil)
	assert.Contains(t, next, `process_wait {"process": "p3", "until": "listening"}`)
	assert.Contains(t, next, `"until": "output", "pattern"`)
	assert.Contains(t, next, "`until: exit` is for a command that ends")
	assert.Less(t, strings.Index(next, "listening"), strings.Index(next, "exit"), "listening is offered first")

	named := toolset.BackgroundNext("p3", []string{"ready", "port"})
	assert.Contains(t, named, `process_wait {"process": "p3", "until": "watch", "name": "ready"}`, "a watch the command was started with is offered by its name")
	assert.NotContains(t, named, `"pattern"`)
}

// The description of shell is at most 1,500 characters whatever the
// workspace has to say: a workspace with long lists of hosts and secrets
// says them by their count, and nothing a command must know is dropped.
func TestTheDescriptionOfShellFitsWhateverTheWorkspaceSays(t *testing.T) {
	var hosts, secrets []string
	for i := range 40 {
		hosts = append(hosts, fmt.Sprintf("registry-%02d.packages.example.invalid", i))
		secrets = append(secrets, fmt.Sprintf("A_LONG_SECRET_VARIABLE_NAME_%02d", i))
	}
	git := "Change it with git_commit, git_fetch, git_push; nothing switches a branch, stashes or merges yet."
	most := toolset.ShellFacts{Confined: true, GitWays: git, Network: true, Hosts: hosts, Secrets: secrets,
		Bound: 120, Kill: 300, Ceiling: 600, Holds: true, OutputMiB: 64, Snapshots: true, Ignored: true, Guard: 2 * time.Second}
	for name, f := range map[string]toolset.ShellFacts{
		"everything, with long lists": most,
		"everything, with one of each": func() toolset.ShellFacts {
			f := most
			f.Hosts, f.Secrets = hosts[:1], secrets[:1]
			return f
		}(),
		"the first daemon's": {Confined: true, GitWays: git, Network: true, Bound: 90, Ceiling: 600, OutputMiB: 64, Snapshots: true, Guard: 2 * time.Second},
	} {
		d := toolset.ShellDescription(f)
		assert.LessOrEqual(t, len(d), 1500, "%s: %d characters", name, len(d))
		for _, must := range []string{"`bash -c`", "cannot change it", "git_push", "at 127.0.0.1 on its port", "process_wait", "`background`", "restore_files"} {
			assert.Contains(t, d, must, name)
		}
	}
	long := toolset.ShellDescription(most)
	assert.Contains(t, long, "40 hosts (see workspace)")
	assert.Contains(t, long, "40 variables (see workspace)")
	short := toolset.ShellDescription(toolset.ShellFacts{Confined: true, GitWays: git, Network: true, Hosts: hosts[:1], Secrets: secrets[:1], Bound: 90, Ceiling: 600, OutputMiB: 64})
	assert.Contains(t, short, hosts[0], "a short list is said whole")
	assert.Contains(t, short, secrets[0])
	assert.NotContains(t, short, "--noproxy", "there is no way round to warn of: another command's server is on loopback")
}

// A command that could not bind a port because another running command of
// the workspace holds it is told which process, and what to do: a second
// server on a port in use fails, where it used to seem to work in a
// network of its own that nobody could reach.
func TestAPortAnotherCommandHoldsSaysWhichProcess(t *testing.T) {
	holders := map[int]string{5173: "p3", 8766: "p7"}
	said := toolset.HeldPort("npm run dev", "Error: listen EADDRINUSE: address already in use 127.0.0.1:5173", holders)
	assert.Contains(t, said, "port 5173 is in use by process p3")
	assert.Contains(t, said, `process_kill {"process": "p3"}`)
	assert.Contains(t, said, "or use another port")
	assert.Contains(t, toolset.HeldPort("python3 -m http.server 8766", "OSError: [Errno 98] Address already in use", holders), "process p7", "by the port in the command alone")
	for what, c := range map[string][2]string{
		"a port no process of the workspace holds": {"python3 -m http.server 9000", "OSError: [Errno 98] Address already in use"},
		"a port that only begins with one that is": {"serve -p 51730", "address already in use"},
		"a failure that is not that":               {"serve -p 5173", "permission denied"},
	} {
		assert.Empty(t, toolset.HeldPort(c[0], c[1], holders), what)
	}
	assert.Empty(t, toolset.HeldPort("serve -p 5173", "address already in use", nil))
}

// And over the tools, whole: a server is started, and a second on its port
// fails with the line.
func TestASecondServerOnAPortInUseIsToldWho(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		testenv.Skip(t, "python3 is not on this machine's PATH: the test's servers are python one-liners")
	}
	f, ts := cmdFixture(t, nil)
	ctx := context.Background()
	first := f.async(t, ctx, "shell", map[string]any{"background": true, "command": py + ` -u -c "
import socket,time
s=socket.socket(); s.bind(('127.0.0.1',0)); s.listen()
print('port', s.getsockname()[1], flush=True)
time.sleep(120)"`, "watch": []any{map[string]any{"name": "port", "pattern": `^port \d+$`}}})
	f.running(t, 1)
	ts.fire(t, "shell p1 bound")
	require.Nil(t, got(t, first).ref)
	line := f.ok(t, "process_wait", map[string]any{"process": "p1", "until": "watch", "name": "port"})["line"].(string)
	var port int
	_, err = fmt.Sscanf(line, "port %d", &port)
	require.NoError(t, err, line)
	// the engine learns the port at its watch's tick
	guard := time.After(30 * time.Second)
	for !slices.Contains(f.sp.Engine.BoundPorts(), port) {
		require.NoError(t, f.sp.Engine.Watch(ctx))
		select {
		case <-guard:
			t.Fatal("the first server was never said to listen")
		default:
			runtime.Gosched()
		}
	}
	second := f.ok(t, "shell", map[string]any{"command": fmt.Sprintf(`%s -c "
import socket
s=socket.socket(); s.bind(('127.0.0.1',%d))"`, py, port)})
	assert.NotEqual(t, float64(0), second["exit"])
	assert.Contains(t, second["next"], fmt.Sprintf("port %d is in use by process p1", port))
	f.ok(t, "process_kill", map[string]any{"process": "p1"})
}

// A host the workspace's proxy refused while a command ran is said in the
// command's result, whether the command failed or not, with what the
// workspace does reach and that trying again does not help; `workspace`
// counts the refusals since the server started. The proxy cannot tell which
// command asked, so where another command is running the result says a
// refusal may be its.
func TestARefusedHostIsSaidInTheCommandsResult(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		testenv.Skip(t, "curl is not on this machine's PATH: the test's commands fetch with it")
	}
	g, err := egress.New(nil, nil)
	require.NoError(t, err)
	f, ts := cmdFixture(t, func(f *enginetest.Fixture) {
		f.Config.Proxy = proxy.New(proxy.Options{Guard: g})
		f.Policy.Allow = []string{"registry.allowed.test"}
	})
	fetch := func(urls ...string) string {
		var b strings.Builder
		for _, u := range urls {
			fmt.Fprintf(&b, "curl -s -m 10 -o /dev/null %s; ", u)
		}
		return b.String() + "true"
	}

	// a command that succeeds all the same: the refusals are said
	r := f.ok(t, "shell", map[string]any{"command": fetch("http://refused-one.invalid/private/path?token=x", "https://refused-two.invalid/", "http://refused-one.invalid/again")})
	assert.Equal(t, float64(0), r["exit"], "the command swallowed the failures")
	assert.Equal(t, []any{
		map[string]any{"host": "refused-one.invalid", "port": float64(80), "why": "the host is not allowed"},
		map[string]any{"host": "refused-two.invalid", "port": float64(443), "why": "the host is not allowed"},
	}, r["refused_hosts"])
	assert.NotContains(t, r, "refused_note", "nothing else was running")
	next := r["next"].(string)
	assert.Contains(t, next, "refused refused-one.invalid, refused-two.invalid")
	assert.Contains(t, next, "reaches only registry.allowed.test")
	assert.Contains(t, next, "Do not retry")
	raw, _ := json.Marshal(r)
	assert.NotContains(t, string(raw), "private/path", "nothing a request carried is said")
	assert.NotContains(t, string(raw), "token=x")

	// said once: the next command, which asked for nothing, has none
	quiet := f.ok(t, "shell", map[string]any{"command": "true"})
	assert.NotContains(t, quiet, "refused_hosts")
	assert.NotContains(t, quiet, "next")

	// with another command running, a refusal may be its, and that is said
	bg := f.async(t, context.Background(), "shell", map[string]any{"command": "sleep 60", "background": true})
	f.running(t, 1)
	ts.fire(t, "shell p3 bound")
	require.Nil(t, got(t, bg).ref)
	shared := f.ok(t, "shell", map[string]any{"command": fetch("http://refused-three.invalid/")})
	assert.Len(t, shared["refused_hosts"], 1)
	assert.Contains(t, shared["refused_note"], "p3", "the command that was running is named")
	f.ok(t, "process_kill", map[string]any{"process": "p3"})

	// a command that ended on its own says it when it is waited for
	started := f.async(t, context.Background(), "shell", map[string]any{"command": fetch("http://refused-four.invalid/"), "background": true})
	f.running(t, 1)
	ts.fire(t, "shell p5 bound")
	require.Nil(t, got(t, started).ref)
	waited := f.ok(t, "process_wait", map[string]any{"process": "p5", "until": "exit"})
	assert.Equal(t, true, waited["met"])
	assert.Equal(t, []any{map[string]any{"host": "refused-four.invalid", "port": float64(80), "why": "the host is not allowed"}}, waited["refused_hosts"])
	assert.Contains(t, waited["next"], "refused refused-four.invalid")

	// and the workspace counts them since the start, the most refused first
	w := f.ok(t, "workspace", nil)
	refused := w["confinement"].(map[string]any)["refused"].([]any)
	require.Len(t, refused, 4)
	assert.Equal(t, map[string]any{"host": "refused-one.invalid", "port": float64(80), "count": float64(2)}, refused[0])
	for _, d := range f.reg.Defs() {
		assert.LessOrEqual(t, len(d.Description), 1500, d.Name)
	}
}

// A command the sandbox's helper could not start a thread for, under the
// workspace's limit on processes, is refused as `limit.processes` with what it
// printed before kept and none of the Go runtime's text anywhere.
func TestACommandStoppedByTheProcessLimitIsRefusedWithoutTheRuntimesStack(t *testing.T) {
	f, _ := cmdFixture(t, nil)
	command := "echo before the limit; cat >&2 <<'TRACE'\n" +
		"runtime: failed to create new OS thread (have 7 already; errno=11)\nruntime: may need to increase max user processes (ulimit -u)\nfatal error: newosproc\n\n" +
		"goroutine 1 [runnable]:\ngithub.com/loaapp/workspace/engine/sandbox.HelperMain({0x1, 0x8, 0x8})\n\t/src/engine/sandbox/helper.go:110 +0x6c4\nTRACE\nexit 2"
	ref := f.refused(t, "shell", map[string]any{"command": command}, "limit.processes")
	assert.Contains(t, ref.Reason, "the command was stopped: the workspace's process limit was reached")
	assert.Contains(t, ref.Now, "process p1")
	assert.Contains(t, ref.Next, "fewer processes")
	for _, text := range []string{ref.Reason, ref.Now, ref.Next} {
		assert.NotContains(t, text, "goroutine")
	}
	kept := f.ok(t, "process_output", map[string]any{"process": "p1"})
	assert.Equal(t, "before the limit\n", kept["output"])
	assert.Equal(t, "killed", kept["state"])
}
