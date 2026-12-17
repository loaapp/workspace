package conformance

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// checkChanges: §3.3 and §6.3, for change. A list that writes, creates,
// deletes and moves lands whole, and its result names each path with its
// kind and its versions before and after; a list whose last operation is
// refused changes nothing of the earlier ones, read back; a delete or a
// move that names no version is refused, and so is one that names a version
// the file is not at, saying the version it is at; each refusal names the
// operation it refuses, and changes nothing.
func checkChanges(ctx context.Context, r *run) string {
	if skip := r.need("write", "read", "change"); skip != "" {
		return skip
	}
	a, b, c := r.path("change-a.txt"), r.path("change-b.txt"), r.path("change-c.txt")
	added, moved := r.path("change-new.txt"), r.path("change-moved/c.txt")
	for p, content := range map[string]string{a: "one\n", b: "bee\n", c: "sea\n"} {
		if r.result(ctx, "write", map[string]any{"path": p, "content": content}) == nil {
			return ""
		}
	}
	whole := map[string]any{"operations": []any{
		map[string]any{"op": "write", "path": a, "content": "two\n", "version": version("one\n")},
		map[string]any{"op": "write", "path": added, "content": "fresh\n"},
		map[string]any{"op": "delete", "path": b, "version": version("bee\n")},
		map[string]any{"op": "move", "path": c, "to": moved, "version": version("sea\n")},
	}}
	res := r.result(ctx, "change", whole)
	if res == nil {
		return ""
	}
	want := []map[string]any{
		{"path": a, "op": "M", "before": version("one\n"), "after": version("two\n")},
		{"path": added, "op": "A", "before": "absent", "after": version("fresh\n")},
		{"path": b, "op": "D", "before": version("bee\n"), "after": "absent"},
		{"path": c, "op": "R", "before": version("sea\n"), "after": "absent", "moved_to": moved},
		{"path": moved, "op": "R", "before": "absent", "after": version("sea\n")},
	}
	sort.Slice(want, func(i, j int) bool { return want[i]["path"].(string) < want[j]["path"].(string) })
	if got := objects(res["files"]); !sameFiles(got, want) {
		r.failf("change(write, create, delete, move): `files` is %v, expected each path, sorted, with its kind and its versions: %v", res["files"], want)
	}
	now := map[string]string{a: "two\n", added: "fresh\n", moved: "sea\n", b: "", c: ""}
	r.holds(ctx, "change(write, create, delete, move)", now)

	// a list whose last operation is refused changes nothing of the earlier
	refused := func(what string, last map[string]any, prefix string, says ...string) {
		args := map[string]any{"operations": []any{
			map[string]any{"op": "write", "path": a, "content": "three\n", "version": version("two\n")},
			map[string]any{"op": "write", "path": r.path("change-never.txt"), "content": "never\n"},
			last,
		}}
		ref := r.refusalOf(ctx, "change", args, prefix)
		if ref != nil {
			said := ref.Reason + " | " + ref.Now
			if !strings.Contains(said, "operations[2]") {
				r.failf("change(%s): the refusal does not name the operation it refuses, operations[2]: %s", what, said)
			}
			for _, s := range says {
				if !strings.Contains(said, s) {
					r.failf("change(%s): the refusal does not say %q: %s", what, s, said)
				}
			}
		}
		r.holds(ctx, "change("+what+")", map[string]string{a: "two\n", moved: "sea\n", added: "fresh\n", r.path("change-never.txt"): ""})
	}
	refused("a delete that names no version", map[string]any{"op": "delete", "path": added}, "conflict.version_required", version("fresh\n"))
	refused("a move that names no version", map[string]any{"op": "move", "path": moved, "to": r.path("change-elsewhere.txt")}, "conflict.version_required", version("sea\n"))
	refused("a delete at a version the file is not at", map[string]any{"op": "delete", "path": added, "version": version("stale\n")}, "conflict.version", version("fresh\n"))
	refused("a move at a version the file is not at", map[string]any{"op": "move", "path": moved, "to": r.path("change-elsewhere.txt"), "version": version("stale\n")}, "conflict.version", version("sea\n"))
	refused("a move onto a file", map[string]any{"op": "move", "path": moved, "to": added, "version": version("sea\n")}, "conflict.exists")
	r.holds(ctx, "change(refused)", map[string]string{r.path("change-elsewhere.txt"): ""})
	return ""
}

// cleanupByChange removes the run's files with change: each a delete that
// names the version the file is at, which stat or read says. They go in one
// change, and, where that is refused, one change to a file, so that a file
// already gone refuses only its own. A change removes no directory, so the
// directories the run made stay, and it says so.
func (r *run) cleanupByChange(ctx context.Context) string {
	versionOf := func(p string) (string, bool) {
		if r.tool("stat") != nil {
			a, err := r.call(ctx, "stat", map[string]any{"path": p})
			if err != nil || a.isError {
				return "", false
			}
			st, _ := a.structured.(map[string]any)
			v, ok := st["version"].(string)
			return v, ok && st["exists"] == true
		}
		a, err := r.call(ctx, "read", map[string]any{"path": p})
		if err != nil || a.isError {
			return "", false
		}
		v, ok := r.textOrStructured("read", a)["version"].(string)
		return v, ok
	}
	var left []string
	deletes := map[string]map[string]any{}
	var ops []any
	made := append([]string(nil), r.made...)
	for _, f := range made {
		v, ok := versionOf(f)
		if !ok {
			left = append(left, f)
			continue
		}
		op := map[string]any{"op": "delete", "path": f, "version": v}
		deletes[f] = op
		ops = append(ops, op)
	}
	if len(ops) > 0 {
		if a, err := r.call(ctx, "change", map[string]any{"operations": ops}); err != nil || a.isError {
			for _, f := range made {
				op, ok := deletes[f]
				if !ok {
					continue
				}
				if a, err := r.call(ctx, "change", map[string]any{"operations": []any{op}}); err != nil || a.isError {
					left = append(left, f)
				}
			}
		}
	}
	said := fmt.Sprintf("the server lists no shell, so the run removed its files with change, which removes no directory: the directories it made stay under %s", r.scratch)
	if len(left) > 0 {
		sort.Strings(left)
		said += fmt.Sprintf(", and %d files could not be removed: %s", len(left), strings.Join(left, ", "))
	}
	return said
}
