package conformance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// checkPatches: §6.3, for patch. A patch that adds, updates, deletes and
// moves lands whole, and its result names each path with its kind and its
// versions before and after; a patch whose second file fails changes
// nothing of the first, read back; a move onto a file that exists, a file
// named twice and a patch that looks applied already are refused, and change
// nothing.
func checkPatches(ctx context.Context, r *run) string {
	if skip := r.need("write", "read", "patch"); skip != "" {
		return skip
	}
	a, b, c := r.path("patch-a.txt"), r.path("patch-b.txt"), r.path("patch-c.txt")
	added, moved := r.path("patch-new.txt"), r.path("patch-moved/c.txt")
	for p, content := range map[string]string{a: "one\ntwo\n", b: "bee\n", c: "sea\nside\n"} {
		if r.result(ctx, "write", map[string]any{"path": p, "content": content}) == nil {
			return ""
		}
	}
	whole := patchText(
		"*** Add File: "+added, "+fresh",
		"*** Update File: "+a, " one", "-two", "+2",
		"*** Delete File: "+b,
		"*** Update File: "+c, "*** Move to: "+moved, "@@", " sea", "-side", "+shore")
	args := map[string]any{"patch": whole}
	res := r.result(ctx, "patch", args)
	if res == nil {
		return ""
	}
	want := []map[string]any{
		{"path": a, "op": "M", "before": version("one\ntwo\n"), "after": version("one\n2\n")},
		{"path": b, "op": "D", "before": version("bee\n"), "after": "absent"},
		{"path": c, "op": "R", "before": version("sea\nside\n"), "after": "absent", "moved_to": moved},
		{"path": moved, "op": "R", "before": "absent", "after": version("sea\nshore\n")},
		{"path": added, "op": "A", "before": "absent", "after": version("fresh\n")},
	}
	sort.Slice(want, func(i, j int) bool { return want[i]["path"].(string) < want[j]["path"].(string) })
	if got := objects(res["files"]); !sameFiles(got, want) {
		r.failf("patch(add, update, delete, move): `files` is %v, expected each path, sorted, with its kind and its versions: %v", res["files"], want)
	}
	r.holds(ctx, "patch(add, update, delete, move)", map[string]string{a: "one\n2\n", added: "fresh\n", moved: "sea\nshore\n", b: "", c: ""})

	// a patch whose second file fails changes nothing of the first
	partial := map[string]any{"patch": patchText("*** Update File: "+a, " one", "-2", "+two", "*** Update File: "+moved, "-no such line", "+x")}
	r.refusedWith(ctx, "patch", partial, "conflict.patch_verification")
	r.holds(ctx, "patch(a second file that does not apply)", map[string]string{a: "one\n2\n", moved: "sea\nshore\n"})

	// a move onto a file that exists
	onto := map[string]any{"patch": patchText("*** Update File: "+a, "*** Move to: "+added)}
	r.refusedWith(ctx, "patch", onto, "conflict.exists")
	// a file named twice in one patch
	twice := map[string]any{"patch": patchText("*** Update File: "+a, " one", "-2", "+two", "*** Delete File: "+a)}
	r.refusedWith(ctx, "patch", twice, "req.invalid.patch")
	r.holds(ctx, "patch(a move onto a file, a file named twice)", map[string]string{a: "one\n2\n", added: "fresh\n"})

	// the first patch again, with no id: it looks applied, which is no
	// success, and nothing is done
	r.refusedWith(ctx, "patch", args, "conflict.patch_verification")
	r.holds(ctx, "patch(sent again, with no id)", map[string]string{a: "one\n2\n", added: "fresh\n", moved: "sea\nshore\n", b: ""})
	return ""
}

// patchText is a patch of the lines given, between its begin and end.
func patchText(lines ...string) string {
	return "*** Begin Patch\n" + strings.Join(lines, "\n") + "\n*** End Patch\n"
}

// version is the contract's version of content (§3.3).
func version(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])[:12]
}

// sameFiles says a patch's `files` are want, in want's order, each entry
// with the same fields and no other.
func sameFiles(got, want []map[string]any) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			return false
		}
	}
	return true
}

// holds reads each path back and fails what does not hold what is said: its
// content, or, for "", that nothing is there.
func (r *run) holds(ctx context.Context, after string, want map[string]string) {
	paths := make([]string, 0, len(want))
	for p := range want {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		a, err := r.call(ctx, "read", map[string]any{"path": p})
		if want[p] == "" {
			if err == nil && !a.isError {
				r.failf("%s: %s is still there", after, p)
			}
			continue
		}
		if err != nil || a.isError {
			r.failf("%s: %s could not be read back", after, p)
			continue
		}
		rd := r.textOrStructured("read", a)
		if got := stripNumbers(rd["content"]); got != want[p] {
			r.failf("%s: %s holds %q, expected %q", after, p, got, want[p])
		}
	}
}

// textOrStructured is a result as an object: its structured part, or the
// contract's text form parsed.
func (r *run) textOrStructured(name string, a *answer) map[string]any {
	if form := r.textForm(name); form != nil && a.structured == nil {
		obj, _ := form.ParseText(a.text)
		return obj
	}
	obj, _ := a.structured.(map[string]any)
	return obj
}

// patched keeps r.made to the files a patch left: each path it left a file
// at is the run's to remove, and a path it left nothing at is not.
func (r *run) patched(a *answer) {
	res, _ := a.structured.(map[string]any)
	for _, f := range objects(res["files"]) {
		p, _ := f["path"].(string)
		if p == "" {
			continue
		}
		i := indexOf(r.made, p)
		switch {
		case f["after"] == "absent" && i >= 0:
			r.made = append(r.made[:i], r.made[i+1:]...)
		case f["after"] != "absent" && i < 0:
			r.made = append(r.made, p)
		}
	}
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

// cleanupByPatch removes the run's files with patch, one file to a patch so
// that a file already gone refuses only its own; a patch removes no
// directory, so the directories the run made stay, and it says so.
func (r *run) cleanupByPatch(ctx context.Context) string {
	var left []string
	for _, f := range append([]string(nil), r.made...) {
		a, err := r.call(ctx, "patch", map[string]any{"patch": patchText("*** Delete File: " + f)})
		if err != nil || a.isError {
			left = append(left, f)
		}
	}
	said := fmt.Sprintf("the server lists no shell, so the run removed its files with patch, which removes no directory: the directories it made stay under %s", r.scratch)
	if len(left) > 0 {
		said += fmt.Sprintf(", and %d files could not be removed: %s", len(left), strings.Join(left, ", "))
	}
	return said
}
