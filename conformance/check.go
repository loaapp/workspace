package conformance

import (
	"context"
	"fmt"
	"math"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/tool"
)

// checkChecks: §6.3 and §10a, where `workspace` says a change may carry a
// check. For each changing tool listed: a change whose check exits 0 lands,
// and its result says what the check came to, and, where the workspace
// takes snapshots, names the snapshot taken before it or says why none was
// (a check runs with none where none can be taken, as a command does, and
// says so); one whose check exits
// non-zero is refused, conflict.check_failed, the file reads back as it was
// before the call and the refusal carries what the check printed; one whose
// check rewrote the change's own file, wrote a file elsewhere and failed
// leaves the change's file as it was before the call and the other file
// where the check wrote it. A check past its timeout, the shortest the
// contract allows, is refused and the file is not there. And while a check
// runs a second change waits its turn or is refused busy: it does not land
// while the check runs, which the check itself looks for.
//
// Where checks are not run, ChangesSayWhatIsKept holds that a change that
// carries one is refused with nothing changed, and this is skipped.
func checkChecks(ctx context.Context, r *run) string {
	if skip := r.need("workspace", "write", "read"); skip != "" {
		return skip
	}
	ws := r.result(ctx, "workspace", map[string]any{})
	if ws == nil {
		return ""
	}
	if checks, _ := ws["checks"].(bool); !checks {
		return "workspace reports checks false: a change that carries a check is refused, which ChangesSayWhatIsKept holds"
	}
	snaps, _ := ws["file_snapshots"].(map[string]any)
	snapshots := snaps != nil && snaps["on"] == true
	for _, name := range []string{"write", "edit", "patch", "change"} {
		if r.tool(name) != nil {
			r.checkedChange(ctx, name, snapshots)
		}
	}
	r.checkTimedOut(ctx)
	if r.tool("shell") != nil && r.tool("process_list") != nil && len(r.failures) == 0 {
		// the second change is held apart only where the run can let the
		// first's check go by a command, which takes no lock; and only
		// where checks are run as they should be, or the run would wait
		// for a check that never begins
		r.checkHoldsTheLock(ctx, heldCheckTimeout(ws))
	}
	return ""
}

// heldCheckSeconds is the least timeout of the check that holds the lock
// in checkHoldsTheLock. The check ends when the run lets it go, a handful
// of calls after it begins (two commands, two listings and a change sent),
// so its timeout is never what ends it on a server that works; it is what
// bounds the run on a server that fails to let it go, which then costs
// these seconds and not the call bound. Where the workspace takes
// snapshots, each of the two commands may wait on two of them, each as long
// as the guard, and the timeout is longer by those; and it is never past
// the most a server allows a check, the call bound less two seconds (§6.3).
const heldCheckSeconds = 20

func heldCheckTimeout(ws map[string]any) int {
	timeout := heldCheckSeconds
	if snaps, _ := ws["file_snapshots"].(map[string]any); snaps != nil && snaps["on"] == true {
		guard, _ := snaps["guard_seconds"].(float64)
		timeout = max(timeout, 10+int(math.Ceil(4*guard)))
	}
	limits, _ := ws["limits"].(map[string]any)
	if bound := number(limits["call_bound_seconds"]); bound > 2 {
		timeout = min(timeout, bound-2)
	}
	return timeout
}

// checkedChange holds one changing tool's check; snapshots says the
// workspace takes them.
func (r *run) checkedChange(ctx context.Context, name string, snapshots bool) {
	p := r.path("check-" + name + ".txt")
	elsewhere := r.path("check-" + name + "-elsewhere.txt")
	if r.result(ctx, "write", map[string]any{"path": p, "content": "before\n"}) == nil {
		return
	}
	cur := "before\n"
	args := func(next string, check map[string]any) map[string]any {
		var a map[string]any
		switch name {
		case "write":
			a = map[string]any{"path": p, "content": next, "version": version(cur)}
		case "edit":
			a = map[string]any{"path": p, "edits": []any{map[string]any{"old": strings.TrimSuffix(cur, "\n"), "new": strings.TrimSuffix(next, "\n")}}}
		case "patch":
			a = map[string]any{"patch": patchText("*** Update File: "+p, "@@", "-"+strings.TrimSuffix(cur, "\n"), "+"+strings.TrimSuffix(next, "\n"))}
		default:
			a = map[string]any{"operations": []any{map[string]any{"op": "write", "path": p, "content": next, "version": version(cur)}}}
		}
		a["check"] = check
		return a
	}

	// a check that passes: the change lands, and the result says the check
	passing := args("passed\n", map[string]any{"command": "cat " + shellQuote(p)})
	if res := r.result(ctx, name, passing); res != nil {
		cur = "passed\n"
		check, _ := res["check"].(map[string]any)
		snapshot, _ := check["snapshot"].(string)
		none, _ := check["no_snapshot"].(string)
		switch out, _ := check["output"].(string); {
		case check == nil:
			r.failf("%s%s: the check passed and the result does not say what it came to (`check`)", name, show(passing))
		case number(check["exit"]) != 0 || !strings.Contains(out, "passed"):
			r.failf("%s%s: the check passed, and `check` says exit %v and output %q; expected exit 0 and the file as the change left it", name, show(passing), check["exit"], out)
		case snapshots && snapshot == "" && none == "":
			r.failf("%s%s: workspace reports that this server takes snapshots, and the passed check's `check` names no snapshot taken before it and does not say why none was (`snapshot`, `no_snapshot`)", name, show(passing))
		}
	}
	r.holds(ctx, name+" with a check that passed", map[string]string{p: cur})
	if name == "write" {
		r.sameContent(ctx, p, cur)
	}

	// a check that fails, having rewritten the change's own file and written
	// another: refused, carrying what it printed, which is not in its
	// command (the refusal may quote that); the change's file as it was
	// before the call, the other where the check wrote it
	failing := args("failed\n", map[string]any{"command": "echo conformance-check-$((6*7)); echo by-the-check > " + shellQuote(p) + "; echo elsewhere > " + shellQuote(elsewhere) + "; exit 1"})
	if ref := r.refusalOf(ctx, name, failing, "conflict.check_failed"); ref != nil && !strings.Contains(ref.Now, "conformance-check-42") {
		r.failf("%s%s: the check failed and the refusal does not carry what it printed: %s | %s", name, show(failing), ref.Reason, ref.Now)
	}
	r.made = append(r.made, elsewhere)
	r.holds(ctx, name+" with a check that failed, having rewritten its file", map[string]string{p: cur, elsewhere: "elsewhere\n"})
}

// sameContent: a write of the content the file already holds, with a check,
// runs the check: one that fails is refused, the file as it was; one that
// passes says what it came to. A success that does not say the check would
// read as a check that passed and never ran.
func (r *run) sameContent(ctx context.Context, p, cur string) {
	failing := map[string]any{"path": p, "content": cur, "check": map[string]any{"command": "echo conformance-same-$((6*7)); exit 1"}}
	if ref := r.refusalOf(ctx, "write", failing, "conflict.check_failed"); ref != nil && !strings.Contains(ref.Now, "conformance-same-42") {
		r.failf("write%s: the check failed and the refusal does not carry what it printed: %s", show(failing), ref.Now)
	}
	r.holds(ctx, "write of what the file holds with a check that failed", map[string]string{p: cur})
	passing := map[string]any{"path": p, "content": cur, "check": map[string]any{"command": "echo conformance-same"}}
	if res := r.result(ctx, "write", passing); res != nil {
		if check, _ := res["check"].(map[string]any); check == nil || number(check["exit"]) != 0 {
			r.failf("write%s: the file held the content, and the result does not say what the check came to (`check`): a model would take it that a check passed that did not run", show(passing))
		}
	}
}

// checkTimedOut holds a check past its timeout, the shortest the contract
// allows: refused, and the file the change would have made is not there.
func (r *run) checkTimedOut(ctx context.Context) {
	p := r.path("check-timeout.txt")
	args := map[string]any{"path": p, "content": "timed out\n", "check": map[string]any{"command": "sleep 30", "timeout": 1}}
	r.refusalOf(ctx, "write", args, "conflict.check_failed")
	r.holds(ctx, "write with a check past its timeout", map[string]string{p: ""})
}

// checkHoldsTheLock: while a check runs, a second change waits its turn or
// is refused busy. The check makes a file once it has begun, which the run
// waits for with a command, then waits for a file the run makes through
// shell, which takes no lock, and then looks for the file the second change
// writes: there, the second change landed while the check ran, and the
// check fails. The run makes the file only once the check is a running
// process and the second change is sent, so that a server that does not
// hold the second change is found; a server that does is never failed, for
// the second change may arrive after the check is let go, and then it is
// made in its turn. Whatever stops the run part way, it lets the check go
// before it leaves, by the file and else by killing the check's process,
// and waits for the change to answer: the run never leaves a check holding
// the lock for the scenarios after it, and the check's own timeout is short
// (heldCheckTimeout) for a server that lets it go by neither.
func (r *run) checkHoldsTheLock(ctx context.Context, timeout int) {
	held, other, open, begun := r.path("check-held.txt"), r.path("check-other.txt"), r.path("check-go"), r.path("check-begun")
	command := "touch " + shellQuote(begun) + "; while [ ! -e " + shellQuote(open) + " ]; do sleep 0.02; done; test ! -e " + shellQuote(other)
	type sent struct {
		res *sdk.CallToolResult
		err error
	}
	send := func(args map[string]any) <-chan sent {
		done := make(chan sent, 1)
		go func() {
			res, err := r.session.CallTool(ctx, &sdk.CallToolParams{Name: "write", Arguments: args})
			done <- sent{res, err}
		}()
		return done
	}
	firstArgs := map[string]any{"path": held, "content": "held\n", "check": map[string]any{"command": command, "timeout": timeout}}
	first := send(firstArgs)
	r.made = append(r.made, open, begun)
	process := ""
	var second <-chan sent
	// let the check go and wait for the changes to answer, where the run
	// leaves before it did so itself; a failure here is the one already
	// said, and is not said again
	released := false
	defer func() {
		if released {
			return
		}
		quiet := func(name string, args map[string]any) bool {
			a, err := r.call(ctx, name, args)
			return err == nil && !a.isError
		}
		if !quiet("shell", map[string]any{"command": "touch " + shellQuote(open)}) && process != "" && r.tool("process_kill") != nil {
			quiet("process_kill", map[string]any{"process": process})
		}
		<-first
		if second != nil {
			<-second
		}
	}()
	// the check says it has begun with a file, which a command waits for:
	// the server waits, and nothing here asks again and again
	if r.result(ctx, "shell", map[string]any{"command": "while [ ! -e " + shellQuote(begun) + " ]; do sleep 0.02; done"}) == nil {
		return
	}
	if l := r.result(ctx, "process_list", map[string]any{}); l != nil {
		for _, p := range objects(l["processes"]) {
			if c, _ := p["command"].(string); p["state"] == "running" && strings.Contains(c, "check-go") {
				process, _ = p["process"].(string)
			}
		}
	}
	if process == "" {
		r.failf("write%s: the check is not listed by process_list as a running process", show(firstArgs))
	}
	secondArgs := map[string]any{"path": other, "content": "other\n"}
	second = send(secondArgs)
	r.result(ctx, "process_list", map[string]any{}) // a round trip, for the second change to arrive
	if r.result(ctx, "shell", map[string]any{"command": "touch " + shellQuote(open)}) == nil {
		return
	}
	released = true
	a := <-first
	b := <-second
	switch got, err := r.wire("write", firstArgs, a.res, a.err); {
	case err != nil:
		r.failf("write%s: the call failed at the protocol: %v", show(firstArgs), err)
	case got.isError:
		r.failf("write%s: the change was refused while its check waited, so a second change landed while the check ran, or the check failed: %s", show(firstArgs), oneLine(got.text))
	}
	switch got, err := r.wire("write", secondArgs, b.res, b.err); {
	case err != nil:
		r.failf("write%s: the call failed at the protocol: %v", show(secondArgs), err)
	case got.isError && !strings.HasPrefix(got.text, "refused: unavailable.busy"):
		r.failf("write%s: sent while another change's check ran, it waits its turn or is refused unavailable.busy; it was refused: %s", show(secondArgs), oneLine(got.text))
	case got.isError:
		// refused busy while the check held the lock: the refusal says that
		// a check holds it and for how long, and a retry after that many
		// seconds (§6.3)
		if ref, err := tool.ParseRefusalText(got.text); err == nil && (!strings.HasPrefix(ref.Retry, "after ") || !strings.Contains(ref.Reason, "seconds")) {
			r.failf("write%s: refused busy while a change's check held the lock, and it does not say for at most how many more seconds (`reason`) with a retry `after` them: %s", show(secondArgs), oneLine(got.text))
		}
	}
	r.holds(ctx, "a change behind a check", map[string]string{held: "held\n"})
}

// wire is a call made on another goroutine, read on the run's.
func (r *run) wire(name string, args map[string]any, res *sdk.CallToolResult, err error) (*answer, error) {
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, fmt.Errorf("no result")
	}
	return r.answered(name, args, res)
}
