package files

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failing is the real disk but for the calls fail says to fail: it is
// asked of each call, by its kind and its path, and counts them.
type failing struct {
	OSDisk
	fail func(kind, abs string) bool
}

var errInjected = errors.New("the disk failed, as the test asked")

func (f failing) Write(abs string, content []byte, mode fs.FileMode) error {
	if f.fail("write", abs) {
		return errInjected
	}
	return f.OSDisk.Write(abs, content, mode)
}

func (f failing) Create(abs string, content []byte, mode fs.FileMode) error {
	if f.fail("write", abs) {
		return errInjected
	}
	return f.OSDisk.Create(abs, content, mode)
}

func (f failing) Remove(abs string) error {
	if f.fail("remove", abs) {
		return errInjected
	}
	return f.OSDisk.Remove(abs)
}

func (f failing) Rename(from, to string) error {
	if f.fail("rename", from) {
		return errInjected
	}
	return f.OSDisk.Rename(from, to)
}

func (f failing) RemoveDir(abs string) error {
	if f.fail("removeDir", abs) {
		return errInjected
	}
	return f.OSDisk.RemoveDir(abs)
}

// snapshot is every entry under root: a directory, or a file's mode and
// content.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		fi, err := os.Lstat(p)
		require.NoError(t, err)
		if d.IsDir() {
			out[filepath.ToSlash(rel)] = "dir"
			return nil
		}
		b, err := os.ReadFile(p)
		require.NoError(t, err)
		out[filepath.ToSlash(rel)] = fmt.Sprintf("%v %q", fi.Mode().Perm(), b)
		return nil
	}))
	return out
}

// changeOver is a change of every kind over a fresh tree: a write that
// changes a file's content and mode, a delete, a move into new
// directories, and a write of a new file into another new directory.
func changeOver(t *testing.T) (string, []fileOp) {
	t.Helper()
	root := tempRoot(t)
	put(t, root, "a.txt", "a\n")
	put(t, root, "c.txt", "c\n")
	require.NoError(t, os.Chmod(put(t, root, "b.sh", "echo b\n"), 0o755))
	at := func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	return root, []fileOp{
		{kind: opWrite, abs: at("a.txt"), rel: "a.txt", content: []byte("A\n"), mode: 0o700},
		{kind: opDelete, abs: at("c.txt"), rel: "c.txt"},
		{kind: opMove, abs: at("b.sh"), rel: "b.sh", to: at("bin/tools/b.sh"), toRel: "bin/tools/b.sh"},
		{kind: opWrite, abs: at("new/x.txt"), rel: "new/x.txt", content: []byte("x\n"), mode: 0o644},
	}
}

func TestApplyAllAppliesEveryOperation(t *testing.T) {
	root, ops := changeOver(t)
	require.NoError(t, applyAll(root, ops, OSDisk{}))
	assert.Equal(t, map[string]string{
		"a.txt":          `-rwx------ "A\n"`,
		"bin":            "dir",
		"bin/tools":      "dir",
		"bin/tools/b.sh": `-rwxr-xr-x "echo b\n"`,
		"new":            "dir",
		"new/x.txt":      `-rw-r--r-- "x\n"`,
	}, snapshot(t, root))
}

// A failure at any operation, the first, one in the middle or the last,
// leaves the tree as it was: a changed file's content and mode back, a
// deleted file back, a moved file back where it was, a new file absent
// again and the directories the change made gone.
func TestApplyAllPutsBackOnAFailureAtEachPosition(t *testing.T) {
	for i, name := range []string{"first", "middle", "middle, a move", "last"} {
		t.Run(name, func(t *testing.T) {
			root, ops := changeOver(t)
			was := snapshot(t, root)
			kinds := map[string]string{opWrite: "write", opDelete: "remove", opMove: "rename"}
			target := ops[i]
			calls := 0
			d := failing{fail: func(kind, abs string) bool {
				if kind == kinds[target.kind] && abs == target.abs {
					calls++
					return calls == 1
				}
				return false
			}}
			err := applyAll(root, ops, d)
			de := requireCode(t, err, "unavailable")
			assert.ErrorIs(t, err, errInjected)
			assert.Contains(t, de.Reason, target.rel)
			assert.Equal(t, was, snapshot(t, root))
		})
	}
}

// A failure the disk meets itself, a write into a directory that is a
// file, is put back as an injected one is.
func TestApplyAllPutsBackOnARealFailure(t *testing.T) {
	root, ops := changeOver(t)
	put(t, root, "blocker", "in the way\n")
	ops = append(ops, fileOp{kind: opWrite, abs: filepath.Join(root, "blocker", "y.txt"), rel: "blocker/y.txt", content: []byte("y\n"), mode: 0o644})
	was := snapshot(t, root)
	err := applyAll(root, ops, OSDisk{})
	requireCode(t, err, "unavailable")
	assert.Equal(t, was, snapshot(t, root))
}

// A put-back that fails itself is said: the original failure, and the
// paths that are not as they were.
func TestApplyAllSaysWhatCouldNotBePutBack(t *testing.T) {
	root, ops := changeOver(t)
	a, last := ops[0].abs, ops[len(ops)-1].abs
	d := failing{fail: func(kind, abs string) bool {
		// the last operation fails, and so does writing a.txt back
		if kind == "write" && abs == last {
			return true
		}
		if kind == "write" && abs == a {
			ok := false
			if b, err := os.ReadFile(a); err == nil && string(b) == "A\n" {
				ok = true // the change has been made: this is the put-back
			}
			return ok
		}
		return false
	}}
	err := applyAll(root, ops, d)
	de := requireCode(t, err, "unavailable")
	assert.ErrorIs(t, err, errInjected)
	assert.Contains(t, de.Reason, "new/x.txt could not be written")
	assert.Contains(t, de.Reason, "these paths are not as they were: a.txt")
	assert.False(t, de.Retryable)
	var named []string
	for _, d := range de.Details {
		if d.Code == "not_put_back" {
			named = append(named, d.Value)
		}
	}
	assert.Equal(t, []string{"a.txt"}, named)
	after := snapshot(t, root)
	assert.Equal(t, `-rwx------ "A\n"`, after["a.txt"], "the one path not put back")
	assert.Equal(t, `-rw-r--r-- "c\n"`, after["c.txt"], "the others are")
	assert.Equal(t, `-rwxr-xr-x "echo b\n"`, after["b.sh"])
	assert.NotContains(t, after, "bin")
}

// The write that a change makes is durable in its directory: after a
// change there is no temporary file beside it.
func TestApplyAllLeavesNoTemporaryFile(t *testing.T) {
	root, ops := changeOver(t)
	require.NoError(t, applyAll(root, ops[:1], OSDisk{}))
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{"a.txt", "b.sh", "c.txt"}, names)
}

// counting is the real disk but for a failure where fail says, counting
// each write and remove by its path.
type counting struct {
	failing
	mu     sync.Mutex
	writes map[string]int
	remove map[string]int
}

func (c *counting) Write(abs string, content []byte, mode fs.FileMode) error {
	c.mu.Lock()
	c.writes[abs]++
	c.mu.Unlock()
	return c.failing.Write(abs, content, mode)
}

func (c *counting) Remove(abs string) error {
	c.mu.Lock()
	c.remove[abs]++
	c.mu.Unlock()
	return c.failing.Remove(abs)
}

// A put-back writes each path back once: a changed file is written by the
// change and once more to put it back, a deleted one once to put it back.
func TestAPutBackWritesEachPathOnce(t *testing.T) {
	root, ops := changeOver(t)
	ops = []fileOp{ops[0], ops[1], ops[3]} // a.txt changed, c.txt deleted, new/x.txt fails
	last := ops[2].abs
	d := &counting{failing: failing{fail: func(kind, abs string) bool { return abs == last }}, writes: map[string]int{}, remove: map[string]int{}}
	was := snapshot(t, root)
	err := applyAll(root, ops, d)
	requireCode(t, err, "unavailable")
	assert.Equal(t, was, snapshot(t, root))
	assert.Equal(t, 2, d.writes[ops[0].abs], "a.txt: the change's write and one put-back")
	assert.Equal(t, 1, d.writes[ops[1].abs], "c.txt: one put-back")
	assert.Equal(t, 1, d.remove[ops[1].abs], "c.txt: the change's delete")
}

// recording is the real disk, recording in order each call that adds an
// entry to a directory or removes one (by the directories it touches) and
// each directory it syncs.
type recording struct {
	OSDisk
	mu    sync.Mutex
	calls []string
}

func newRecording() *recording {
	r := &recording{}
	r.OSDisk = OSDisk{synced: func(dir string) { r.add("sync " + dir) }}
	return r
}

func (r *recording) add(call string) {
	r.mu.Lock()
	r.calls = append(r.calls, call)
	r.mu.Unlock()
}

// touched records the directories an entry of abs is added to or removed
// from: abs's own, and the parent of each directory made on the way to it.
func (r *recording) touched(abs string) {
	dir := filepath.Dir(abs)
	for d := dir; !exists(d); d = filepath.Dir(d) {
		r.add("touch " + filepath.Dir(d))
	}
	r.add("touch " + dir)
}

func (r *recording) Write(abs string, content []byte, mode fs.FileMode) error {
	r.touched(abs)
	err := r.OSDisk.Write(abs, content, mode)
	r.add("touch " + filepath.Dir(abs))
	return err
}

func (r *recording) Create(abs string, content []byte, mode fs.FileMode) error {
	r.touched(abs)
	err := r.OSDisk.Create(abs, content, mode)
	r.add("touch " + filepath.Dir(abs))
	return err
}

func (r *recording) Remove(abs string) error {
	err := r.OSDisk.Remove(abs)
	r.add("touch " + filepath.Dir(abs))
	return err
}

func (r *recording) Rename(from, to string) error {
	r.touched(to)
	err := r.OSDisk.Rename(from, to)
	r.add("touch " + filepath.Dir(from))
	r.add("touch " + filepath.Dir(to))
	return err
}

// A change is durable at the cost of one sync for each directory it adds an
// entry to or removes one from, made after the last of those: a write's
// and a delete's directory, both of a move's, and the directory each new
// directory is made in. None is synced twice.
func TestAChangeSyncsEachDirectoryOnceAfterItsLastEntry(t *testing.T) {
	root, ops := changeOver(t)
	d := newRecording()
	require.NoError(t, applyAll(root, ops, d))
	last, syncs := map[string]int{}, map[string][]int{}
	for i, c := range d.calls {
		if dir, ok := strings.CutPrefix(c, "touch "); ok {
			last[dir] = i
		}
		if dir, ok := strings.CutPrefix(c, "sync "); ok {
			syncs[dir] = append(syncs[dir], i)
		}
	}
	at := func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	want := []string{root, at("bin"), at("bin/tools"), at("new")}
	assert.ElementsMatch(t, want, slices.Collect(maps.Keys(last)), "the directories the change touched")
	for _, dir := range want {
		if assert.Len(t, syncs[dir], 1, "%s is synced once: %v", dir, d.calls) {
			assert.Greater(t, syncs[dir][0], last[dir], "%s is synced after its last entry", dir)
		}
	}
	assert.Len(t, syncs, len(want), "no other directory is synced: %v", d.calls)
}
