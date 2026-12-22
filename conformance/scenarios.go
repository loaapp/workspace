package conformance

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// The scenarios of workspace/1 (docs/workspace-1.md §11), group by group:
// what a tool does, held to the contract through the server's own tools, in
// the run's directory. A group whose tools the server does not list is
// skipped, and a skip is not a pass.

// code is the code of an answer that is a refusal in the refusal's form, ""
// otherwise. The form itself is another check's.
func code(a *answer, err error) string {
	if err != nil || a == nil || !a.isError {
		return ""
	}
	if ref, perr := tool.ParseRefusalText(a.text); perr == nil {
		return ref.Code
	}
	return ""
}

// refusedWith holds a call to being refused with a code of the prefix, and
// says nothing more of a refusal that is not in the refusal's form.
func (r *run) refusedWith(ctx context.Context, name string, args map[string]any, prefix string) {
	a, err := r.call(ctx, name, args)
	r.refusedAs(name, args, a, err, prefix)
}

func texts(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func objects(v any) []map[string]any {
	list, _ := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// checkFound: §6.2. stat, list, glob and grep over files the run wrote.
func checkFound(ctx context.Context, r *run) string {
	if skip := r.need("write", "stat", "list", "glob", "grep"); skip != "" {
		return skip
	}
	dir := r.path("found")
	a, b := dir+"/a.txt", dir+"/sub/b.txt"
	wa := r.result(ctx, "write", map[string]any{"path": a, "content": "alpha\nneedle one\n"})
	wb := r.result(ctx, "write", map[string]any{"path": b, "content": "needle two\nbeta\n"})
	if wa == nil || wb == nil {
		return ""
	}

	// stat: the version write gave, without the content; a path with nothing
	// at it is a result
	if st := r.result(ctx, "stat", map[string]any{"path": a}); st != nil {
		if st["exists"] != true || st["kind"] != "file" {
			r.failf("stat(path=%s): expected a file that exists, got exists=%v kind=%v", a, st["exists"], st["kind"])
		}
		if st["version"] != wa["version"] {
			r.failf("stat(path=%s): the version %v is not the version write returned, %v", a, st["version"], wa["version"])
		}
		if number(st["size"]) != len("alpha\nneedle one\n") {
			r.failf("stat(path=%s): the size is %v, and the file holds %d bytes", a, st["size"], len("alpha\nneedle one\n"))
		}
	}
	if st := r.result(ctx, "stat", map[string]any{"path": dir + "/nothing-here.txt"}); st != nil {
		if st["exists"] != false || st["version"] != contract.Absent {
			r.failf("stat of a path where nothing is: expected exists=false and the version %q, got exists=%v version=%v", contract.Absent, st["exists"], st["version"])
		}
	}
	if st := r.result(ctx, "stat", map[string]any{"path": dir}); st != nil && st["kind"] != "dir" {
		r.failf("stat(path=%s): a directory's kind is %v", dir, st["kind"])
	}

	// list: the file and the directory, then a page at a time
	if l := r.result(ctx, "list", map[string]any{"path": dir}); l != nil {
		kinds := map[string]any{}
		for _, e := range objects(l["entries"]) {
			kinds[fmt.Sprint(e["path"])] = e["kind"]
		}
		if kinds[a] != "file" || kinds[dir+"/sub"] != "dir" {
			r.failf("list(path=%s): expected %s as a file and %s/sub as a directory, got %v", dir, a, dir, kinds)
		}
	}
	var seen []string
	args := map[string]any{"path": dir, "limit": 1, "depth": 3}
	for page := 0; page < 20; page++ {
		l := r.result(ctx, "list", args)
		if l == nil {
			break
		}
		entries := objects(l["entries"])
		if len(entries) > 1 {
			r.failf("list%s: %d entries where the limit is 1", show(args), len(entries))
		}
		for _, e := range entries {
			seen = append(seen, fmt.Sprint(e["path"]))
		}
		next, _ := l["next_cursor"].(string)
		if l["cut"] != true {
			if next != "" {
				r.failf("list%s: the last page names a next cursor", show(args))
			}
			break
		}
		if next == "" {
			r.failf("list%s: the result was cut and does not say how to get the rest (next_cursor)", show(args))
			break
		}
		args = map[string]any{"path": dir, "limit": 1, "depth": 3, "cursor": next}
	}
	slices.Sort(seen)
	if want := []string{a, dir + "/sub", b}; !slices.Equal(seen, want) {
		r.failf("list(path=%s, limit=1): following next_cursor returned %v, expected each of %v once", dir, seen, want)
	}
	r.refusedWith(ctx, "list", map[string]any{"path": dir, "cursor": "not-a-cursor"}, "req.invalid.cursor")

	// glob and grep
	if g := r.result(ctx, "glob", map[string]any{"pattern": "**/*.txt", "path": dir}); g != nil {
		paths := texts(g["paths"])
		slices.Sort(paths)
		if !slices.Equal(paths, []string{a, b}) {
			r.failf("glob(pattern=**/*.txt, path=%s): expected the two files written, got %v", dir, paths)
		}
	}
	if g := r.result(ctx, "grep", map[string]any{"pattern": "needle", "path": dir}); g != nil {
		if number(g["total_matches"]) != 2 || number(g["total_files"]) != 2 {
			r.failf("grep(pattern=needle, path=%s): expected 2 matches in 2 files, got %v in %v", dir, g["total_matches"], g["total_files"])
		}
	}
	if g := r.result(ctx, "grep", map[string]any{"pattern": "needle t[a-z]+", "path": dir, "mode": "content"}); g != nil {
		if lines, _ := g["matches"].(string); !strings.Contains(lines, "needle two") || strings.Contains(lines, "needle one") {
			r.failf("grep(pattern=needle t[a-z]+, mode=content): the matching lines are not the one line that matches: %s", oneLine(lines))
		}
	}
	r.refusedWith(ctx, "grep", map[string]any{"pattern": "(", "path": dir}, "req.invalid")
	return ""
}

// checkEdits: §6.3 and the version rule (§3.3), for edit.
func checkEdits(ctx context.Context, r *run) string {
	if skip := r.need("write", "read", "edit"); skip != "" {
		return skip
	}
	path := r.path("edits.txt")
	w := r.result(ctx, "write", map[string]any{"path": path, "content": "one\ntwo\ntwo\nthree\n"})
	if w == nil {
		return ""
	}
	edit := func(old, repl string, more map[string]any) map[string]any {
		args := map[string]any{"path": path, "edits": []any{map[string]any{"old": old, "new": repl}}}
		for k, v := range more {
			args[k] = v
		}
		return args
	}
	// what is refused changes nothing
	r.refusedWith(ctx, "edit", edit("four", "five", nil), "not_found.edit_match")
	r.refusedWith(ctx, "edit", edit("two", "2", nil), "conflict.edit_ambiguous")
	r.refusedWith(ctx, "edit", edit("one", "1", map[string]any{"version": "000000000000"}), "conflict.version")
	if rd := r.result(ctx, "read", map[string]any{"path": path}); rd != nil && rd["version"] != w["version"] {
		r.failf("edit(path=%s): three edits were refused and the file's version moved from %v to %v", path, w["version"], rd["version"])
	}
	// what occurs once is replaced, and the result says the versions
	e := r.result(ctx, "edit", edit("three", "3", map[string]any{"version": w["version"]}))
	if e == nil {
		return ""
	}
	files := objects(e["files"])
	if len(files) != 1 || files[0]["before"] != w["version"] || files[0]["after"] != e["version"] || e["version"] == w["version"] {
		r.failf("edit(path=%s): the result does not give the file's version before (%v) and a new one after: files=%v version=%v", path, w["version"], e["files"], e["version"])
	}
	if region, _ := e["region"].(string); !strings.Contains(region, "3") {
		r.failf("edit(path=%s): the result does not show the lines that changed (`region`)", path)
	}
	if rd := r.result(ctx, "read", map[string]any{"path": path}); rd != nil {
		content, _ := rd["content"].(string)
		if rd["version"] != e["version"] || !strings.Contains(content, "4: 3") || strings.Contains(content, "three") {
			r.failf("read(path=%s): after the edit the file is not what the edit said: version %v (edit said %v), content %s", path, rd["version"], e["version"], oneLine(content))
		}
	}
	// every occurrence, when asked
	args := map[string]any{"path": path, "edits": []any{map[string]any{"old": "two", "new": "2", "replace_all": true}}}
	if r.result(ctx, "edit", args) != nil {
		if rd := r.result(ctx, "read", map[string]any{"path": path}); rd != nil {
			if content, _ := rd["content"].(string); strings.Contains(content, "two") || strings.Count(content, ": 2\n") != 2 {
				r.failf("edit%s: replace_all did not replace both occurrences: %s", show(args), oneLine(content))
			}
		}
	}
	return ""
}

// checkCommands: §6.4, and a call sent twice (§3.7).
func checkCommands(ctx context.Context, r *run) string {
	if skip := r.need("shell", "process_list", "process_output", "process_wait", "process_kill"); skip != "" {
		return skip
	}
	// a command is a process: its exit, its output, and it is listed after
	sh := r.result(ctx, "shell", map[string]any{"command": "echo conformance-out; echo conformance-err >&2; exit 3"})
	if sh == nil {
		return ""
	}
	id, _ := sh["process"].(string)
	if id == "" || sh["state"] != "exited" || number(sh["exit"]) != 3 {
		r.failf("shell(command=…; exit 3): expected a process that exited with 3, got process=%v state=%v exit=%v", sh["process"], sh["state"], sh["exit"])
	}
	if out, _ := sh["output"].(string); !strings.Contains(out, "conformance-out") || !strings.Contains(out, "conformance-err") {
		r.failf("shell: the output does not hold what the command printed on both streams: %s", oneLine(out))
	}
	if id == "" {
		return ""
	}
	if l := r.result(ctx, "process_list", map[string]any{"ended": true}); l != nil {
		listed := false
		for _, p := range objects(l["processes"]) {
			listed = listed || (p["process"] == id && p["state"] == "exited")
		}
		if !listed {
			r.failf("process_list(): the command shell ran as %s is not listed as exited", id)
		}
	}
	if o := r.result(ctx, "process_output", map[string]any{"process": id, "offset": 0}); o != nil {
		out, _ := o["output"].(string)
		if !strings.Contains(out, "conformance-out") || number(o["next_offset"]) != number(o["total_bytes"]) || o["cut"] != false {
			r.failf("process_output(process=%s, offset=0): expected the whole output and next_offset at its end, got next_offset=%v total_bytes=%v cut=%v", id, o["next_offset"], o["total_bytes"], o["cut"])
		}
	}
	r.refusedWith(ctx, "process_output", map[string]any{"process": "no-such-process"}, "not_found.process")

	// a background command runs on, is waited for, and is killed
	bg := r.result(ctx, "shell", map[string]any{"command": "echo conformance-ready; sleep 120", "background": true})
	if bg == nil {
		return ""
	}
	pid, _ := bg["process"].(string)
	if pid == "" {
		r.failf("shell(background=true): the result names no process")
		return ""
	}
	defer func() { _, _ = r.call(ctx, "process_kill", map[string]any{"process": pid}) }()
	if w := r.result(ctx, "process_wait", map[string]any{"process": pid, "until": "output", "pattern": "^conformance-ready$"}); w != nil {
		if w["met"] != true || w["line"] != "conformance-ready" || w["state"] != "running" {
			r.failf("process_wait(process=%s, until=output): expected the line the process printed and a process still running, got met=%v line=%v state=%v", pid, w["met"], w["line"], w["state"])
		}
	}
	if k := r.result(ctx, "process_kill", map[string]any{"process": pid}); k != nil && k["state"] != "killed" {
		r.failf("process_kill(process=%s): the process's state is %v", pid, k["state"])
	}
	if w := r.result(ctx, "process_wait", map[string]any{"process": pid, "until": "exit"}); w != nil && (w["met"] != true || w["state"] != "killed") {
		r.failf("process_wait(process=%s, until=exit): after the kill, expected met=true and state=killed, got met=%v state=%v", pid, w["met"], w["state"])
	}
	if k := r.result(ctx, "process_kill", map[string]any{"process": pid}); k != nil && k["state"] != "killed" {
		r.failf("process_kill(process=%s): killing a process that has ended answers the state %v, not the one it ended in", pid, k["state"])
	}

	// a call sent twice with one id runs once, and the second says so
	if r.tool("read") == nil {
		return ""
	}
	once := r.path("once.txt")
	r.made = append(r.made, once)
	args := map[string]any{"command": "mkdir -p " + shellQuote(r.scratch) + " && echo ran >> " + shellQuote(once)}
	meta := r.callID("shell")
	first, err1 := r.callMeta(ctx, "shell", args, meta)
	second, err2 := r.callMeta(ctx, "shell", args, meta)
	switch {
	case err1 != nil || err2 != nil || first.isError || second.isError:
		r.failf("shell%s with a call id: expected two results", show(args))
	default:
		if second.meta[contract.MetaRepeated] != true {
			r.failf("shell%s: the second call with the same id is not marked as a repeat (`_meta`, %s)", show(args), contract.MetaRepeated)
		}
		if first.meta[contract.MetaRepeated] == true {
			r.failf("shell%s: the first call with an id is marked as a repeat", show(args))
		}
		if rd := r.result(ctx, "read", map[string]any{"path": once}); rd != nil {
			if content, _ := rd["content"].(string); strings.Count(content, "ran") != 1 {
				r.failf("shell%s: sent twice with one id, the command ran %d times", show(args), strings.Count(content, "ran"))
			}
		}
	}
	return ""
}

// noRepository is the skip of a git scenario in a workspace that has no
// repository, "" when it has one.
func (r *run) noRepository(ctx context.Context) string {
	a, err := r.call(ctx, "git_status", map[string]any{})
	if strings.HasPrefix(code(a, err), "not_found.repository") {
		return "the workspace has no git repository"
	}
	return ""
}

// checkGit: §6.5, the tools that read. They change nothing, the index
// included.
func checkGit(ctx context.Context, r *run) string {
	if skip := r.need("write", "git_status", "git_diff", "git_log"); skip != "" {
		return skip
	}
	if skip := r.noRepository(ctx); skip != "" {
		return skip
	}
	path := r.path("git/new.txt")
	if r.result(ctx, "write", map[string]any{"path": path, "content": "conformance one\nconformance two\n"}) == nil {
		return ""
	}
	state := func() string {
		args := map[string]any{}
		for page := 0; page < 50; page++ {
			st := r.result(ctx, "git_status", args)
			if st == nil {
				return ""
			}
			for _, f := range objects(st["files"]) {
				if f["path"] == path {
					return fmt.Sprint(f["state"])
				}
			}
			next, _ := st["next_cursor"].(string)
			if st["cut"] != true || next == "" {
				break
			}
			args = map[string]any{"cursor": next}
		}
		return "not listed"
	}
	if got := state(); got != "untracked" {
		r.failf("git_status(): the file the run wrote, %s, is %s, expected untracked", path, got)
	}
	if d := r.result(ctx, "git_diff", map[string]any{"path": r.path("git")}); d != nil {
		diff, _ := d["diff"].(string)
		if !strings.Contains(diff, "+conformance two") {
			r.failf("git_diff(path=%s): the diff does not show the untracked file the run wrote", r.path("git"))
		}
		if number(d["files"]) != 1 || number(d["insertions"]) != 2 || number(d["deletions"]) != 0 {
			r.failf("git_diff(path=%s): expected 1 file, 2 insertions and 0 deletions, got %v, %v and %v", r.path("git"), d["files"], d["insertions"], d["deletions"])
		}
	}
	// the diff changed nothing: the file is untracked still
	if got := state(); got != "untracked" {
		r.failf("git_diff: after a diff the file %s is %s; a diff changes nothing, the index included", path, got)
	}
	if l := r.result(ctx, "git_log", map[string]any{"limit": 1}); l != nil {
		commits := objects(l["commits"])
		if len(commits) > 1 {
			r.failf("git_log(limit=1): %d commits where the limit is 1", len(commits))
		}
		for _, c := range commits {
			if c["commit"] == "" || c["subject"] == nil || c["date"] == "" || c["author"] == "" {
				r.failf("git_log(limit=1): a commit lacks its hash, author, date or subject: %v", c)
			}
		}
		if next, _ := l["next_cursor"].(string); l["cut"] == true && next == "" {
			r.failf("git_log(limit=1): the result was cut and does not say how to get the rest (next_cursor)")
		}
	}
	r.refusedWith(ctx, "git_diff", map[string]any{"from": "conformance-no-such-ref"}, "not_found.ref")
	r.refusedWith(ctx, "git_status", map[string]any{"repo": "conformance/no-such-repository"}, "not_found.repository")
	return ""
}

// checkCommits: §6.5, git_commit. It leaves two commits in the repository
// (one that adds a file of the run's, one that removes it), so it runs only
// where the run was told it may.
func checkCommits(ctx context.Context, r *run) string {
	if skip := r.need("write", "shell", "git_status", "git_log", "git_commit"); skip != "" {
		return skip
	}
	if !r.commits {
		return "it leaves two commits in the workspace's repository; run it where that is wanted (--commit)"
	}
	if skip := r.noRepository(ctx); skip != "" {
		return skip
	}
	dir := r.path("commit")
	path := dir + "/file.txt"
	if r.result(ctx, "write", map[string]any{"path": path, "content": "to be committed\n"}) == nil {
		return ""
	}
	subject := "conformance: add a file of the run's (" + r.scratch + ")"
	c := r.result(ctx, "git_commit", map[string]any{"message": subject + "\n\nRemoved by the commit after it.", "paths": []any{dir}})
	if c == nil {
		return ""
	}
	if c["committed"] != true || c["commit"] == "" {
		r.failf("git_commit(paths=[%s]): expected a commit, got committed=%v commit=%v", dir, c["committed"], c["commit"])
		return ""
	}
	files := objects(c["files"])
	if len(files) != 1 || files[0]["path"] != path || files[0]["state"] != "added" {
		r.failf("git_commit(paths=[%s]): expected the one file added, got %v", dir, c["files"])
	}
	if l := r.result(ctx, "git_log", map[string]any{"limit": 1}); l != nil {
		if commits := objects(l["commits"]); len(commits) != 1 || commits[0]["commit"] != c["commit"] || commits[0]["subject"] != subject {
			r.failf("git_log(limit=1): the newest commit is not the one git_commit made, with the first line of its message: %v", l["commits"])
		}
	}
	// nothing to commit is a result, and the head is as it was
	again := r.result(ctx, "git_commit", map[string]any{"message": subject, "paths": []any{dir}})
	if again != nil && (again["committed"] != false || again["commit"] != c["commit"]) {
		r.failf("git_commit with nothing to commit: expected committed=false and the head as it was, got committed=%v commit=%v", again["committed"], again["commit"])
	}
	// and the file leaves as it came
	if sh := r.result(ctx, "shell", map[string]any{"command": "rm -f -- " + shellQuote(path) + " && rmdir -- " + shellQuote(dir)}); sh != nil {
		gone := r.result(ctx, "git_commit", map[string]any{"message": "conformance: remove the run's file (" + r.scratch + ")", "paths": []any{dir}})
		if gone != nil && gone["committed"] != true {
			r.failf("git_commit(paths=[%s]) after the file was removed: expected a commit that removes it", dir)
		}
	}
	return ""
}

// checkReset: §6.5, git_reset. It makes one commit of the run's, moves the
// branch back off it and then forward again and back, so the branch ends where
// the run found it; the commit it moved off stays under the ref the server
// keeps for it, which is all the run leaves. It runs where the commit check
// does, since it makes a commit.
func checkReset(ctx context.Context, r *run) string {
	if skip := r.need("write", "git_log", "git_commit", "git_reset"); skip != "" {
		return skip
	}
	if !r.commits {
		return "it makes a commit and moves the branch off it, which leaves a ref of the server's own in the repository; run it where that is wanted (--commit)"
	}
	if skip := r.noRepository(ctx); skip != "" {
		return skip
	}
	headOf := func() string {
		l := r.result(ctx, "git_log", map[string]any{"limit": 1})
		if l == nil {
			return ""
		}
		if commits := objects(l["commits"]); len(commits) == 1 {
			h, _ := commits[0]["commit"].(string)
			return h
		}
		return ""
	}
	before := headOf()
	if before == "" {
		return "the repository has no commit to move the branch back to"
	}
	dir := r.path("reset")
	path := dir + "/file.txt"
	if r.result(ctx, "write", map[string]any{"path": path, "content": "to be committed and left\n"}) == nil {
		return ""
	}
	c := r.result(ctx, "git_commit", map[string]any{"message": "conformance: a commit to move the branch off (" + r.scratch + ")", "paths": []any{dir}})
	if c == nil {
		return ""
	}
	made, _ := c["commit"].(string)
	if c["committed"] != true || made == "" || made == before {
		r.failf("git_commit(paths=[%s]): expected a commit, got committed=%v commit=%v", dir, c["committed"], c["commit"])
		return ""
	}
	back := r.result(ctx, "git_reset", map[string]any{"ref": before})
	if back == nil {
		return ""
	}
	if back["head"] != before || back["previous"] != made {
		r.failf("git_reset(ref=%s): expected head=%s and previous=%s, got head=%v previous=%v", before, before, made, back["head"], back["previous"])
	}
	if saved, _ := back["saved"].(string); saved == "" {
		r.failf("git_reset(ref=%s): the branch moved off %s, which no commit of it reaches now, and the result names no ref that keeps it (saved)", before, made)
	}
	if back["branch"] == "" || back["branch"] == nil {
		r.failf("git_reset: the result names no branch")
	}
	if got := headOf(); got != before {
		r.failf("git_reset(ref=%s) answered, and git_log says the branch is at %q", before, got)
	}
	if r.tool("stat") != nil {
		if st := r.result(ctx, "stat", map[string]any{"path": path}); st != nil && st["exists"] == true {
			r.failf("git_reset(ref=%s): the file the commit added is still in the tree", before)
		}
	}
	// forward again, to the commit the branch moved off: it is a descendant of
	// where the branch was, so nothing is left behind by this move
	fwd := r.result(ctx, "git_reset", map[string]any{"ref": made})
	if fwd != nil {
		if fwd["head"] != made || fwd["previous"] != before {
			r.failf("git_reset(ref=%s): expected head=%s and previous=%s, got head=%v previous=%v", made, made, before, fwd["head"], fwd["previous"])
		}
		if saved, _ := fwd["saved"].(string); saved != "" {
			r.failf("git_reset(ref=%s): the branch moved to a descendant of where it was, and nothing was left, but the result names a ref that keeps it", made)
		}
	}
	// a ref that names no commit is refused, and the branch stays where it is
	bad := map[string]any{"ref": "conformance-no-such-ref-" + r.id}
	a, err := r.call(ctx, "git_reset", bad)
	r.refusedAs("git_reset", bad, a, err, "not_found.ref")
	// and the branch ends where the run found it
	if r.result(ctx, "git_reset", map[string]any{"ref": before}) != nil {
		if got := headOf(); got != before {
			r.failf("git_reset(ref=%s) at the end: git_log says the branch is at %q", before, got)
		}
	}
	return ""
}

// checkHiddenNotCommitted: §3.2, §6.5. A path the hidden patterns name is the
// owner's to keep from every tool: a commit that would carry one is refused
// and the file stays where it is. (A push that carries one is refused the same
// way, but a run can make no commit of its own to push, and the engine's own
// tests hold that.) It runs where the commit check does.
func checkHiddenNotCommitted(ctx context.Context, r *run) string {
	if skip := r.need("shell", "git_status", "git_log", "git_commit"); skip != "" {
		return skip
	}
	if !r.commits {
		return "it asks for a commit of a file of the run's, which must be refused; run it where commits are wanted (--commit)"
	}
	if skip := r.noRepository(ctx); skip != "" {
		return skip
	}
	dir := r.path("hidden")
	path := dir + "/made-up.pem"
	if r.result(ctx, "shell", map[string]any{"command": "mkdir -p -- " + shellQuote(dir) + " && echo made-up > " + shellQuote(path)}) == nil {
		return ""
	}
	before := ""
	if l := r.result(ctx, "git_log", map[string]any{"limit": 1}); l != nil {
		if commits := objects(l["commits"]); len(commits) == 1 {
			before, _ = commits[0]["commit"].(string)
		}
	}
	args := map[string]any{"message": "conformance: a hidden path (" + r.scratch + ")", "paths": []any{dir}}
	a, err := r.call(ctx, "git_commit", args)
	r.refusedAs("git_commit", args, a, err, "auth.forbidden.write")
	// a hidden path is counted and never named: not in the refusal, not in the
	// status, not in the diff, which lists untracked files and shows their lines
	if a != nil && (strings.Contains(a.text, "made-up.pem") || strings.Contains(string(a.raw), "made-up.pem")) {
		r.failf("git_commit: the refusal names a path the hidden patterns hide (§6.5): a hidden path is counted and never named")
	}
	for _, name := range []string{"git_status", "git_diff"} {
		if r.tool(name) == nil {
			continue
		}
		if got, gerr := r.call(ctx, name, map[string]any{}); gerr != nil {
			r.failf("%s: a call with the hidden file in the tree failed: %v", name, gerr)
		} else if strings.Contains(got.text, "made-up.pem") || strings.Contains(string(got.raw), "made-up.pem") || strings.Contains(got.text, "made-up\n") {
			r.failf("%s: the result names a path the hidden patterns hide (§6.5): it counts it in `hidden` and names nothing", name)
		}
	}
	if l := r.result(ctx, "git_log", map[string]any{"limit": 1}); l == nil {
		r.failf("git_log after the refused commit gave no result: the head cannot be shown to be where it was")
	} else if commits := objects(l["commits"]); before == "" || len(commits) != 1 || commits[0]["commit"] != before {
		r.failf("git_commit of a path the hidden patterns name must be refused and the head left as it was (%q), and git_log says %v", before, l["commits"])
	}
	r.result(ctx, "shell", map[string]any{"command": "rm -f -- " + shellQuote(path) + " && rmdir -- " + shellQuote(dir)})
	return ""
}

// checkPutBack: §6.4 and §6.6. What a command changed is said, and
// restore_files puts the files back to before it.
func checkPutBack(ctx context.Context, r *run) string {
	if skip := r.need("write", "read", "shell", "file_snapshots", "restore_files"); skip != "" {
		return skip
	}
	kept, made := r.path("putback/kept.txt"), r.path("putback/made.txt")
	if r.result(ctx, "write", map[string]any{"path": kept, "content": "as it was\n"}) == nil {
		return ""
	}
	sh := r.result(ctx, "shell", map[string]any{"command": "echo changed > " + shellQuote(kept) + " && echo made > " + shellQuote(made)})
	if sh == nil {
		return ""
	}
	snapshot, _ := sh["snapshot"].(string)
	if snapshot == "" {
		if why, _ := sh["no_snapshot"].(string); why != "" && len(r.failures) == 0 {
			// the server said why it took none, as it must; there is nothing to put back
			r.made = append(r.made, made)
			return "the server took no snapshot before the command: " + oneLine(why)
		}
		r.failf("shell: the server lists restore_files, and the command's result names no snapshot and does not say why none was taken (`snapshot`, `no_snapshot`)")
		r.made = append(r.made, made)
		return ""
	}
	if number(sh["changed"]) != 2 {
		r.failf("shell: the command changed one file and made another, and the result says changed=%v", sh["changed"])
	}
	states := map[string]any{}
	for _, f := range objects(sh["changed_files"]) {
		states[fmt.Sprint(f["path"])] = f["state"]
	}
	if states[kept] != "modified" || states[made] != "added" {
		r.failf("shell: `changed_files` does not name the file changed as modified and the file made as added: %v", states)
	}
	// the snapshot is among those kept
	listed := false
	if l := r.result(ctx, "file_snapshots", map[string]any{}); l != nil {
		for _, s := range objects(l["snapshots"]) {
			listed = listed || s["snapshot"] == snapshot
		}
		if !listed {
			r.failf("file_snapshots(): the snapshot %s that the command's result named is not listed", snapshot)
		}
	}
	// a restore is refused while a process runs
	if r.tool("process_kill") != nil {
		if bg := r.result(ctx, "shell", map[string]any{"command": "sleep 120", "background": true}); bg != nil {
			pid, _ := bg["process"].(string)
			r.refusedWith(ctx, "restore_files", map[string]any{"snapshot": snapshot}, "conflict.process_running")
			_, _ = r.call(ctx, "process_kill", map[string]any{"process": pid})
		}
	}
	res := r.result(ctx, "restore_files", map[string]any{"snapshot": snapshot})
	if res == nil {
		r.made = append(r.made, made)
		return ""
	}
	did := map[string]any{}
	for _, f := range objects(res["files"]) {
		did[fmt.Sprint(f["path"])] = f["state"]
	}
	if res["snapshot"] != snapshot || did[kept] != "restored" || did[made] != "removed" {
		r.failf("restore_files(snapshot=%s): expected the changed file restored and the made file removed, got snapshot=%v files=%v", snapshot, res["snapshot"], did)
	}
	if before, _ := res["before"].(string); before == "" {
		r.failf("restore_files(snapshot=%s): the result names no snapshot of the files as they were (`before`), so the restore cannot be undone", snapshot)
	}
	if rd := r.result(ctx, "read", map[string]any{"path": kept}); rd != nil {
		if content, _ := rd["content"].(string); !strings.Contains(content, "as it was") {
			r.failf("read(path=%s): after the restore the file is not as it was before the command: %s", kept, oneLine(content))
		}
	}
	if a, err := r.call(ctx, "read", map[string]any{"path": made}); err == nil && !a.isError {
		r.failf("read(path=%s): after the restore the file the command made is still there", made)
		r.made = append(r.made, made)
	}
	r.refusedWith(ctx, "restore_files", map[string]any{"snapshot": "conformance-no-such-snapshot"}, "not_found.snapshot")
	return ""
}

// listener is a command that binds a port the system chooses, says which,
// and stays: what a development server does.
const listener = `python3 -u -c "
import socket, time
s = socket.socket(); s.bind(('127.0.0.1', 0)); s.listen()
print('conformance-port', s.getsockname()[1], flush=True)
time.sleep(120)"`

// checkListeners: a process's ports are its own. Two commands each start a
// server; each is said to listen on its own port and no other, by
// process_wait and by process_list; and when one ends it listens on
// nothing, while the other is as it was. A server that reads the ports of
// the machine, or of the workspace, and gives them to every process fails
// here, and one alone would never show it.
func checkListeners(ctx context.Context, r *run) string {
	if skip := r.need("shell", "process_wait", "process_list", "process_kill"); skip != "" {
		return skip
	}
	probe := r.result(ctx, "shell", map[string]any{"command": "command -v python3 >/dev/null 2>&1 && echo conformance-can-listen"})
	if probe == nil {
		return ""
	}
	if out, _ := probe["output"].(string); !strings.Contains(out, "conformance-can-listen") {
		return "the server's commands have no python3 to start a listener with, so this was not tried"
	}
	start := func() (id string, port int) {
		bg := r.result(ctx, "shell", map[string]any{"command": listener, "background": true,
			"watch": []any{map[string]any{"name": "port", "pattern": `^conformance-port \d+$`}}})
		if bg == nil {
			return "", 0
		}
		id, _ = bg["process"].(string)
		if id == "" {
			r.failf("shell(background=true): the result names no process")
			return "", 0
		}
		w := r.result(ctx, "process_wait", map[string]any{"process": id, "until": "watch", "name": "port"})
		if w == nil {
			return id, 0
		}
		line, _ := w["line"].(string)
		if _, err := fmt.Sscanf(line, "conformance-port %d", &port); err != nil {
			r.failf("process_wait(process=%s, until=watch, name=port): expected the line the listener printed, got met=%v line=%q", id, w["met"], line)
		}
		return id, port
	}
	one, portOne := start()
	if one != "" {
		defer func() { _, _ = r.call(ctx, "process_kill", map[string]any{"process": one}) }()
	}
	two, portTwo := start()
	if two != "" {
		defer func() { _, _ = r.call(ctx, "process_kill", map[string]any{"process": two}) }()
	}
	if portOne == 0 || portTwo == 0 {
		return ""
	}
	listening := func(id string, want int) {
		w := r.result(ctx, "process_wait", map[string]any{"process": id, "until": "listening"})
		if w == nil {
			return
		}
		if w["met"] != true || number(w["port"]) != want {
			r.failf("process_wait(process=%s, until=listening): the process listens on %d, and the result says met=%v port=%v timed_out=%v", id, want, w["met"], w["port"], w["timed_out"])
		}
	}
	ports := func(when string, want map[string][]int) {
		// the ended ones too: one that has ended must be seen to listen on nothing
		l := r.result(ctx, "process_list", map[string]any{"ended": true})
		if l == nil {
			return
		}
		for _, p := range objects(l["processes"]) {
			id := fmt.Sprint(p["process"])
			expected, ours := want[id]
			if !ours {
				continue
			}
			var got []int
			for _, v := range list(p["ports"]) {
				got = append(got, number(v))
			}
			if !slices.Equal(got, expected) {
				r.failf("process_list, %s: process %s listens on %v, and the list says %v", when, id, orNone(expected), orNone(got))
			}
		}
	}
	listening(one, portOne)
	listening(two, portTwo)
	ports("with both running", map[string][]int{one: {portOne}, two: {portTwo}})

	if k := r.result(ctx, "process_kill", map[string]any{"process": one}); k == nil {
		return ""
	}
	r.result(ctx, "process_wait", map[string]any{"process": one, "until": "exit"})
	ports("after the first was killed", map[string][]int{one: nil, two: {portTwo}})
	if w := r.result(ctx, "process_wait", map[string]any{"process": one, "until": "listening"}); w != nil && w["met"] == true {
		r.failf("process_wait(process=%s, until=listening): the process has ended, and the result says it listens on %v", one, w["port"])
	}
	listening(two, portTwo)
	return ""
}

// list is v as a list, nil when it is none.
func list(v any) []any {
	l, _ := v.([]any)
	return l
}

// orNone says a list of ports, "none" when it is empty.
func orNone(ports []int) string {
	if len(ports) == 0 {
		return "none"
	}
	return fmt.Sprint(ports)
}
