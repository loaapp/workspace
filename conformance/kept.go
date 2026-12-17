package conformance

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// checkKept: §10a. A server says through `workspace` whether a change keeps a
// receipt and may carry a check, and whether a process past the output
// ceiling is killed or has its oldest output dropped. Its changing tools are
// held to what it says: a receipt where receipts are kept and nowhere else,
// and there a change sent again with its id answered from its receipt
// (§3.7); a check run where checks are run and refused, with nothing
// changed, where they are not. What the server does not keep is reported as
// not offered.
func checkKept(ctx context.Context, r *run) string {
	if skip := r.need("workspace", "write"); skip != "" {
		return skip
	}
	ws := r.result(ctx, "workspace", map[string]any{})
	if ws == nil {
		return ""
	}
	receipts, saysReceipts := ws["receipts"].(bool)
	checks, saysChecks := ws["checks"].(bool)
	if !saysReceipts || !saysChecks {
		r.failf("workspace(): the result does not say whether a change keeps a receipt and may carry a check (`receipts`, `checks`)")
		return ""
	}
	r.without = []string{}
	if !receipts {
		r.without = append(r.without, "receipts")
	}
	if !checks {
		r.without = append(r.without, "checks")
	}
	if r.tool("shell") != nil {
		// a server that runs commands says what becomes of a process whose
		// output passes the ceiling: dropped from the start, or killed
		switch drops, says := ws["drops_output"].(bool); {
		case !says:
			r.failf("workspace(): the server lists shell and does not say what becomes of a process whose output passes the ceiling (`drops_output`)")
		case !drops:
			r.without = append(r.without, "dropped output")
		}
	}
	r.listedAre(ws["tools"])

	path := r.path("kept.txt")
	if w := r.result(ctx, "write", map[string]any{"path": path, "content": "kept\n"}); w != nil {
		r.changed("write", w, path, "absent", receipts)
	}
	r.checked(ctx, "write", checks, r.path("checked.txt"), func(check map[string]any) map[string]any {
		return map[string]any{"path": r.path("checked.txt"), "content": "checked\n", "check": check}
	})
	if receipts {
		r.sentAgain(ctx)
	}
	if r.tool("patch") != nil {
		r.keptByPatch(ctx, receipts, checks)
	}
	if r.tool("change") != nil {
		r.keptByChange(ctx, receipts, checks)
	}
	if r.tool("edit") == nil {
		return ""
	}
	if e := r.result(ctx, "edit", map[string]any{"path": path, "edits": []any{map[string]any{"old": "kept", "new": "held"}}}); e != nil {
		r.changed("edit", e, path, "", receipts)
	}
	r.checked(ctx, "edit", checks, "", func(check map[string]any) map[string]any {
		return map[string]any{"path": path, "edits": []any{map[string]any{"old": "held", "new": "checked"}}, "check": check}
	})
	return ""
}

// sentAgain: §3.7 where receipts are kept. A change's id is on its receipt,
// and the same call sent again with it is answered from the receipt: marked
// a repeat, the same receipt and files, and nothing done again, though the
// file has changed since; the same id with other arguments is another
// call, refused, and nothing is done (otherArguments). The ids are the
// run's own (callID), so that a run after another against the same
// workspace is not answered from the first's receipts.
func (r *run) sentAgain(ctx context.Context) {
	path := r.path("again.txt")
	args := map[string]any{"path": path, "content": "again\n"}
	meta := r.callID("write")
	first, repeated := r.resultMeta(ctx, "write", args, meta)
	if first == nil {
		return
	}
	if repeated {
		r.failf("write%s: the first call with an id is marked as a repeat", show(args))
	}
	want := "again\n"
	edit := r.tool("edit") != nil
	if edit {
		// the file moves on, so that a write made again would be seen
		if r.result(ctx, "edit", map[string]any{"path": path, "edits": []any{map[string]any{"old": "again", "new": "moved"}}}) == nil {
			return
		}
		want = "moved\n"
	}
	r.answeredAgain(ctx, "write", args, meta, first, path, want)
	r.otherArguments(ctx, "write", map[string]any{"path": path, "content": "other\n"}, meta, path, want)
	if !edit {
		return
	}
	// an edit that would apply again, were it made again
	args = map[string]any{"path": path, "edits": []any{map[string]any{"old": "moved", "new": "moved moved"}}}
	meta = r.callID("edit")
	if first, _ = r.resultMeta(ctx, "edit", args, meta); first != nil {
		r.answeredAgain(ctx, "edit", args, meta, first, path, "moved moved\n")
		// the same path, other lines: only what the call asked tells it apart
		r.otherArguments(ctx, "edit", map[string]any{"path": path, "edits": []any{map[string]any{"old": "moved moved", "new": "other"}}}, meta, path, "moved moved\n")
	}
}

// otherArguments: §3.7. The id a change carried, sent with other arguments,
// names another call: it is refused, req.invalid.params, and nothing is
// changed, the file at path still holding want.
func (r *run) otherArguments(ctx context.Context, name string, args, meta map[string]any, path, want string) {
	a, err := r.callMeta(ctx, name, args, meta)
	if err == nil && !a.isError {
		r.failf("%s%s: sent with the id of an earlier call with other arguments, it was answered; an id names one call with its arguments, and this is refused, req.invalid.params", name, show(args))
	} else {
		r.refusedAs(name, args, a, err, "req.invalid.params")
	}
	if r.tool("read") == nil {
		return
	}
	if rd := r.result(ctx, "read", map[string]any{"path": path}); rd != nil {
		if got := stripNumbers(rd["content"]); got != want {
			r.failf("%s%s: sent with the id of an earlier call with other arguments, the file changed: it holds %q, where it held %q", name, show(args), got, want)
		}
	}
}

// keptByPatch: §10a and §3.7 for patch. Its result carries a receipt
// exactly where receipts are kept; a check is refused, with nothing
// changed, where checks are not run; and where receipts are kept the same
// patch sent again with its id is answered from its receipt, though the
// files have changed since.
func (r *run) keptByPatch(ctx context.Context, receipts, checks bool) {
	path := r.path("kept-patch.txt")
	args := map[string]any{"patch": patchText("*** Add File: "+path, "+kept")}
	if res := r.result(ctx, "patch", args); res != nil {
		files := objects(res["files"])
		if len(files) != 1 || files[0]["path"] != path || files[0]["before"] != "absent" || files[0]["after"] != version("kept\n") {
			r.failf("patch(add %s): `files` is %v, expected the one file added, `before` absent", path, res["files"])
		}
		r.receipted("patch", res, path, receipts)
	}
	checked := r.path("checked-patch.txt")
	r.checked(ctx, "patch", checks, checked, func(check map[string]any) map[string]any {
		return map[string]any{"patch": patchText("*** Add File: "+checked, "+checked"), "check": check}
	})
	if !receipts {
		return
	}
	again := r.path("again-patch.txt")
	args = map[string]any{"patch": patchText("*** Add File: "+again, "+again", "*** Update File: "+path, "-kept", "+kept again")}
	meta := r.callID("patch")
	first, repeated := r.resultMeta(ctx, "patch", args, meta)
	if first == nil {
		return
	}
	if repeated {
		r.failf("patch%s: the first call with an id is marked as a repeat", show(args))
	}
	// the file moves on, so that a patch made again would be seen
	if r.result(ctx, "patch", map[string]any{"patch": patchText("*** Update File: "+again, "-again", "+moved")}) == nil {
		return
	}
	r.answeredAgain(ctx, "patch", args, meta, first, again, "moved\n")
	// the same paths and kinds, other lines
	r.otherArguments(ctx, "patch", map[string]any{"patch": patchText("*** Add File: "+again, "+other", "*** Update File: "+path, "-kept", "+kept again")}, meta, again, "moved\n")
}

// keptByChange: §10a and §3.7 for change, as keptByPatch is for patch.
func (r *run) keptByChange(ctx context.Context, receipts, checks bool) {
	path := r.path("kept-change.txt")
	args := map[string]any{"operations": []any{map[string]any{"op": "write", "path": path, "content": "kept\n"}}}
	if res := r.result(ctx, "change", args); res != nil {
		files := objects(res["files"])
		if len(files) != 1 || files[0]["path"] != path || files[0]["before"] != "absent" || files[0]["after"] != version("kept\n") {
			r.failf("change(write %s): `files` is %v, expected the one file written, `before` absent", path, res["files"])
		}
		r.receipted("change", res, path, receipts)
	}
	checked := r.path("checked-change.txt")
	r.checked(ctx, "change", checks, checked, func(check map[string]any) map[string]any {
		return map[string]any{"operations": []any{map[string]any{"op": "write", "path": checked, "content": "checked\n"}}, "check": check}
	})
	if !receipts {
		return
	}
	again := r.path("again-change.txt")
	args = map[string]any{"operations": []any{
		map[string]any{"op": "write", "path": again, "content": "again\n"},
		map[string]any{"op": "write", "path": path, "content": "kept again\n", "version": version("kept\n")},
	}}
	meta := r.callID("change")
	first, repeated := r.resultMeta(ctx, "change", args, meta)
	if first == nil {
		return
	}
	if repeated {
		r.failf("change%s: the first call with an id is marked as a repeat", show(args))
	}
	// the file moves on, so that a change made again would be seen
	if r.result(ctx, "change", map[string]any{"operations": []any{map[string]any{"op": "write", "path": again, "content": "moved\n", "version": version("again\n")}}}) == nil {
		return
	}
	r.answeredAgain(ctx, "change", args, meta, first, again, "moved\n")
	r.otherArguments(ctx, "change", map[string]any{"operations": []any{
		map[string]any{"op": "write", "path": again, "content": "other\n"},
		map[string]any{"op": "write", "path": path, "content": "kept again\n", "version": version("kept\n")},
	}}, meta, again, "moved\n")
}

// answeredAgain sends a change again with the id it carried, and holds the
// answer to being the first's, from its receipt, and the file to holding
// want: what it held before the call was sent again.
func (r *run) answeredAgain(ctx context.Context, name string, args, meta, first map[string]any, path, want string) {
	if a, err := r.callMeta(ctx, name, args, meta); err == nil && a.isError {
		r.failf("%s%s: sent again with the id it carried, the call was refused, and it is answered from its receipt: %s", name, show(args), oneLine(a.text))
		return
	}
	// the refusal ruled out, the call is sent once more and held as any
	// result is: a repeat is answered the same however often it is sent
	again, repeated := r.resultMeta(ctx, name, args, meta)
	if again == nil {
		return
	}
	if !repeated {
		r.failf("%s%s: sent again with the id it carried, the answer is not marked as a repeat (`_meta`, %s)", name, show(args), contract.MetaRepeated)
	}
	if again["receipt"] != first["receipt"] {
		r.failf("%s%s: sent again with its id, the answer names receipt %v, and the first call's was %v", name, show(args), again["receipt"], first["receipt"])
	}
	if !reflect.DeepEqual(again["files"], first["files"]) {
		r.failf("%s%s: sent again with its id, the answer's `files` are %v, and the first call's were %v", name, show(args), again["files"], first["files"])
	}
	if r.tool("read") == nil {
		return
	}
	if rd := r.result(ctx, "read", map[string]any{"path": path}); rd != nil {
		if got := stripNumbers(rd["content"]); got != want {
			r.failf("%s%s: sent again with its id, the change was made again: the file holds %q, where it held %q", name, show(args), got, want)
		}
	}
}

// stripNumbers is read's content without the `N: ` before each line.
func stripNumbers(v any) string {
	s, _ := v.(string)
	var b strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		if i := strings.Index(l, ": "); i >= 0 {
			l = l[i+2:]
		}
		b.WriteString(l)
	}
	return b.String()
}

// listedAre holds `tools` of workspace's result to the list the server gave.
func (r *run) listedAre(v any) {
	said, ok := v.([]any)
	if !ok {
		r.failf("workspace(): the result does not name the tools the server lists (`tools`)")
		return
	}
	var names, listed []string
	for _, n := range said {
		s, _ := n.(string)
		names = append(names, s)
	}
	for _, t := range r.tools {
		listed = append(listed, t.Name)
	}
	sort.Strings(names)
	sort.Strings(listed)
	if !slices.Equal(names, listed) {
		r.failf("workspace(): `tools` names %v, and the server lists %v", names, listed)
	}
}

// changed holds a change's result to §6.3 and §10a: the file with its
// versions before and after, and a receipt exactly where receipts are kept.
// before is the version the file was at, "" when the check does not know it.
func (r *run) changed(name string, res map[string]any, path, before string, receipts bool) {
	files, _ := res["files"].([]any)
	if len(files) != 1 {
		r.failf("%s(path=%s): the result names %d changed files in `files`, where the call changed one", name, path, len(files))
	} else {
		f, _ := files[0].(map[string]any)
		if f["path"] != path {
			r.failf("%s(path=%s): `files` names %v", name, path, f["path"])
		}
		if before != "" && f["before"] != before {
			r.failf("%s(path=%s): `files` gives the version before as %v, expected %s", name, path, f["before"], before)
		}
		if after, _ := f["after"].(string); after == "" || after != res["version"] {
			r.failf("%s(path=%s): `files` gives the version after as %v, and the result's version is %v", name, path, f["after"], res["version"])
		}
		if f["before"] == f["after"] {
			r.failf("%s(path=%s): the call changed the file, and `files` gives one version before and after", name, path)
		}
	}
	r.receipted(name, res, path, receipts)
}

// receipted holds a change's result to carrying a receipt exactly where
// receipts are kept, and `before_kept` only beside one, and only as false.
func (r *run) receipted(name string, res map[string]any, path string, receipts bool) {
	receipt, has := res["receipt"]
	switch id, _ := receipt.(string); {
	case !receipts && has:
		r.failf("%s(path=%s): the result carries a receipt, and workspace reports that this server keeps none", name, path)
	case receipts && id == "":
		r.failf("%s(path=%s): workspace reports that receipts are kept, and the result carries none", name, path)
	}
	// before_kept says of a receipt that what was there before was not
	// kept: it is false where it is present, and only beside a receipt
	switch kept, said := res["before_kept"]; {
	case said && !has:
		r.failf("%s(path=%s): the result says `before_kept` and carries no receipt", name, path)
	case said && kept != false:
		r.failf("%s(path=%s): the result says `before_kept` %v; it is present only as false", name, path, kept)
	}
}

// checked sends a change that carries a check where the server runs none:
// it must refuse, `unavailable.check`, and change nothing. Where checks are
// run, ChecksPutChangesBack holds them. created is the path the change would
// create, "" when it creates none.
func (r *run) checked(ctx context.Context, name string, checks bool, created string, args func(check map[string]any) map[string]any) {
	if checks {
		return
	}
	gone := func(why string) {
		if created == "" || r.tool("read") == nil {
			return
		}
		if a, err := r.call(ctx, "read", map[string]any{"path": created}); err == nil && !a.isError {
			r.failf("%s(path=%s): %s, and the file is there", name, created, why)
		}
	}
	with := args(map[string]any{"command": "true"})
	a, err := r.call(ctx, name, with)
	if err == nil && !a.isError {
		r.failf("%s%s: workspace reports that this server runs no check, and a change that carries one was accepted; it is refused, unavailable.check, or it was ignored", name, show(with))
		return
	}
	r.refusedAs(name, with, a, err, "unavailable.check")
	gone("the change was refused")
}

// refusedAs holds an answer to being a refusal whose code has the prefix.
// The refusal's form is another check's (RefusalsAreAnswers): one that is not
// in the form is not reported again here.
func (r *run) refusedAs(name string, args map[string]any, a *answer, err error, prefix string) {
	if err != nil {
		r.failf("%s%s: expected a refusal as a tool result, got a protocol error: %v", name, show(args), err)
		return
	}
	if !a.isError {
		r.failf("%s%s: expected a refusal, got a result", name, show(args))
		return
	}
	ref, perr := tool.ParseRefusalText(a.text)
	if perr != nil && a.raw != nil {
		ref = &tool.Refusal{}
		perr = json.Unmarshal(a.raw, ref)
	}
	if perr != nil || ref.Check() != nil {
		return
	}
	if !strings.HasPrefix(ref.Code, prefix) {
		r.failf("%s%s: the refusal's code is %s, expected one beginning %s", name, show(args), ref.Code, prefix)
	}
}
