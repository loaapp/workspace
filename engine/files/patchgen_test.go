package files

import (
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
)

// A structured generator for the patch: from a seed handed in, a small tree
// and a valid patch over it (adds, updates with the tree's own lines as
// context, deletes, moves with and without a change), with what each path
// holds once it is applied. The parser's fuzz test (FuzzParsePatch) holds
// what random text does; few random texts parse, and fewer apply, so this
// is what reaches patches that apply.
//
// Every line of a generated tree is its own (it names its file, its place
// and the seed's draw), so that a chunk's lines occur once in the file and
// the patch's effect can be said without applying it.

// genTree is a generated tree: each path's lines.
type genTree map[string][]string

// genCase is a tree, a patch over it, and the tree the patch leaves.
type genCase struct {
	tree  genTree
	patch string
	after genTree
	// moves are the patch's moves, by the path they leave; updates the
	// paths it updates in place.
	moves   map[string]string
	updates []string
	// chunks are the old lines of each update's chunks, by path, for a
	// patch made invalid by changing one of them.
	chunks map[string][][]string
}

// paths are the tree's paths, sorted.
func (g genTree) paths() []string {
	out := make([]string, 0, len(g))
	for p := range g {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (g genTree) clone() genTree {
	out := genTree{}
	for p, ls := range g {
		out[p] = slices.Clone(ls)
	}
	return out
}

// generate makes a case from seed.
func generate(seed uint64) genCase {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	pool := []string{"a.txt", "b.txt", "src/c.go", "src/d.go", "src/deep/e.md", "docs/f.txt", "g.txt"}
	r.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	tree := genTree{}
	for i, p := range pool[:2+r.IntN(len(pool)-1)] {
		n := 2 + r.IntN(9)
		for j := range n {
			tree[p] = append(tree[p], fmt.Sprintf("f%d line %d of %d (%x)", i, j+1, n, r.Uint32()))
		}
	}
	c := genCase{tree: tree, after: tree.clone(), moves: map[string]string{}, chunks: map[string][][]string{}}
	fresh := 0
	newPath := func(prefix string) string {
		fresh++
		return fmt.Sprintf("%s/n%d-%x.txt", prefix, fresh, r.Uint32()&0xffff)
	}
	added := 0
	newLine := func() string {
		added++
		return fmt.Sprintf("new line %d (%x)", added, r.Uint32())
	}
	var b strings.Builder
	b.WriteString("*** Begin Patch\n")
	touched := 0
	for _, p := range tree.paths() {
		switch r.IntN(5) {
		case 0: // left alone
			continue
		case 1:
			fmt.Fprintf(&b, "*** Delete File: %s\n", p)
			delete(c.after, p)
		case 2: // a move, its content changed or not
			to := newPath([]string{"moved", "src/moved", "."}[r.IntN(3)])
			to = filepath.ToSlash(filepath.Clean(to))
			fmt.Fprintf(&b, "*** Update File: %s\n*** Move to: %s\n", p, to)
			lines := tree[p]
			if r.IntN(2) == 0 {
				lines = c.update(r, &b, p, lines, newLine)
			}
			delete(c.after, p)
			c.after[to] = lines
			c.moves[p] = to
		default:
			fmt.Fprintf(&b, "*** Update File: %s\n", p)
			c.after[p] = c.update(r, &b, p, tree[p], newLine)
			c.updates = append(c.updates, p)
		}
		touched++
	}
	for range r.IntN(3) {
		p := newPath([]string{"added", "src", "."}[r.IntN(3)])
		p = filepath.ToSlash(filepath.Clean(p))
		fmt.Fprintf(&b, "*** Add File: %s\n", p)
		var lines []string
		for range 1 + r.IntN(4) {
			l := newLine()
			lines = append(lines, l)
			fmt.Fprintf(&b, "+%s\n", l)
		}
		c.after[p] = lines
		touched++
	}
	if touched == 0 {
		// a patch names at least one file
		p := "added/only.txt"
		l := newLine()
		fmt.Fprintf(&b, "*** Add File: %s\n+%s\n", p, l)
		c.after[p] = []string{l}
	}
	b.WriteString("*** End Patch\n")
	c.patch = b.String()
	return c
}

// update writes one to three chunks of an update of lines to b, each with
// the file's own lines as context, some after an @@ line naming the line
// before them and one at the end of the file marked so; it answers the
// lines after.
func (c *genCase) update(r *rand.Rand, b *strings.Builder, path string, lines []string, newLine func() string) []string {
	out := []string{}
	at := 0
	for range 1 + r.IntN(3) {
		if at >= len(lines) {
			break
		}
		start := at + r.IntN(min(3, len(lines)-at))
		before := r.IntN(min(2, len(lines)-start) + 1) // context lines before the change
		removed := r.IntN(min(2, len(lines)-start-before) + 1)
		after := r.IntN(min(2, len(lines)-start-before-removed) + 1)
		adds := r.IntN(3)
		if removed+adds == 0 {
			adds = 1
		}
		if before+removed+after == 0 {
			// a chunk is located by old lines: give it one of context
			if start+1 > len(lines) {
				break
			}
			before = 1
		}
		end := start + before + removed + after
		header := "@@"
		if start > at && r.IntN(2) == 0 {
			header = "@@ " + lines[start-1]
		}
		b.WriteString(header + "\n")
		out = append(out, lines[at:start]...)
		var old []string
		for _, l := range lines[start : start+before] {
			fmt.Fprintf(b, " %s\n", l)
			out = append(out, l)
			old = append(old, l)
		}
		for _, l := range lines[start+before : start+before+removed] {
			fmt.Fprintf(b, "-%s\n", l)
			old = append(old, l)
		}
		for range adds {
			l := newLine()
			fmt.Fprintf(b, "+%s\n", l)
			out = append(out, l)
		}
		for _, l := range lines[start+before+removed : end] {
			fmt.Fprintf(b, " %s\n", l)
			out = append(out, l)
			old = append(old, l)
		}
		if end == len(lines) && r.IntN(2) == 0 {
			b.WriteString("*** End of File\n")
		}
		c.chunks[path] = append(c.chunks[path], old)
		at = end
	}
	return append(out, lines[at:]...)
}

// quick is a Disk that makes every change the machine's does and makes none
// of them durable: what the generator's tests hold is what a change does to
// the tree, whole or not at all, and a sync for each of hundreds of patches
// would only make them slow. fail, when set, is asked of each operation,
// as failing's is.
type quick struct {
	fail func(kind string) bool
}

func (q quick) failed(kind string) bool { return q.fail != nil && q.fail(kind) }

func (q quick) Write(abs string, content []byte, mode fs.FileMode) error {
	if q.failed("write") {
		return errInjected
	}
	if err := makeDirs(filepath.Dir(abs), nil); err != nil {
		return err
	}
	if err := os.WriteFile(abs, content, mode); err != nil {
		return err
	}
	return os.Chmod(abs, mode)
}

func (q quick) Create(abs string, content []byte, mode fs.FileMode) error {
	if q.failed("write") {
		return errInjected
	}
	if err := makeDirs(filepath.Dir(abs), nil); err != nil {
		return err
	}
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (q quick) Remove(abs string) error {
	if q.failed("remove") {
		return errInjected
	}
	return OSDisk{}.Remove(abs)
}

func (q quick) Rename(from, to string) error {
	if q.failed("rename") {
		return errInjected
	}
	return OSDisk{}.Rename(from, to)
}

func (quick) RemoveDir(abs string) error { return OSDisk{}.RemoveDir(abs) }

func (quick) SyncDir(string) error { return nil }

// plant writes the tree under root.
func plant(t *testing.T, root string, tree genTree) {
	t.Helper()
	for p, ls := range tree {
		put(t, root, p, strings.Join(ls, "\n")+"\n")
	}
}

// files are what root holds, by path: every regular file's content.
func filesUnder(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for p, s := range snapshot(t, root) {
		if s != "dir" {
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
			require.NoError(t, err)
			out[p] = string(b)
		}
	}
	return out
}

func asFiles(tree genTree) map[string]string {
	out := map[string]string{}
	for p, ls := range tree {
		out[p] = strings.Join(ls, "\n") + "\n"
	}
	return out
}

// patchSeeds are the seeds the generator is run from: fixed, so that a run
// is the same run each time, and many, so that every kind of hunk and every
// way of breaking one is met.
var patchSeeds = func() []uint64 {
	out := make([]uint64, 120)
	for i := range out {
		out[i] = uint64(i)*0x2545f4914f6cdd1d + 7
	}
	return out
}()

// A generated patch applies whole, and leaves each file as the patch says;
// the result names each file with its versions. The same patch over the
// same tree, failing at any one of the disk's operations, leaves the tree as
// it was.
func TestGeneratedPatchesApplyWhole(t *testing.T) {
	kinds := map[string]int{}
	for _, seed := range patchSeeds {
		c := generate(seed)
		tr, root := newTree(t, Options{Disk: quick{}})
		plant(t, root, c.tree)
		r, err := tr.Patch(bg, PatchArgs{Patch: c.patch})
		require.NoError(t, err, "seed %d:\n%s", seed, c.patch)
		assert.Equal(t, asFiles(c.after), filesUnder(t, root), "seed %d: the tree after\n%s", seed, c.patch)
		for _, f := range r.Files {
			kinds[f.Op]++
			switch f.Op {
			case "D":
				assert.NoFileExists(t, filepath.Join(root, filepath.FromSlash(f.Path)))
			default:
				assert.Equal(t, Hash([]byte(asFiles(c.after)[f.Path])), f.After, "seed %d: %s", seed, f.Path)
			}
			if f.Op == "R" {
				assert.Equal(t, c.moves[f.From], f.Path, "seed %d", seed)
			}
		}

		// the disk fails at its n-th operation: nothing of the patch stays
		ops := len(r.Files) + len(c.moves)
		n := int(seed % uint64(max(ops, 1)))
		calls := 0
		tr2, root2 := newTree(t, Options{Disk: quick{fail: func(string) bool {
			calls++
			return calls == n+1
		}}})
		plant(t, root2, c.tree)
		was := snapshot(t, root2)
		_, err = tr2.Patch(bg, PatchArgs{Patch: c.patch})
		if calls > n {
			require.Error(t, err, "seed %d: the disk failed at operation %d", seed, n+1)
			assert.Equal(t, was, snapshot(t, root2), "seed %d: a patch that failed part way is put back whole", seed)
		}
	}
	for _, k := range []string{"A", "M", "D", "R"} {
		assert.Greater(t, kinds[k], 10, "the seeds make patches of every kind: %v", kinds)
	}
}

// A generated patch made invalid in one place changes nothing, and says why:
// a context line changed (the hunk is not found), a file named twice in
// one patch (req.invalid.patch), a move onto a path where a file is
// (conflict.exists).
func TestGeneratedPatchesBrokenInOnePlaceChangeNothing(t *testing.T) {
	ways := map[string]int{}
	for _, seed := range patchSeeds {
		c := generate(seed)
		r := rand.New(rand.NewPCG(seed, 1))
		broken := map[string]struct {
			patch, code string
		}{}
		// a line of a chunk's old side as the file does not hold it
		if len(c.updates) > 0 {
			p := c.updates[r.IntN(len(c.updates))]
			chunks := c.chunks[p]
			old := chunks[r.IntN(len(chunks))]
			line := old[r.IntN(len(old))]
			i := strings.Index(c.patch, "*** Update File: "+p+"\n")
			j := i + strings.Index(c.patch[i:], line)
			broken["context"] = struct{ patch, code string }{c.patch[:j] + "changed: " + c.patch[j:], CodePatchVerification}
		}
		// a file named twice
		if ps := c.tree.paths(); len(ps) > 0 {
			p := ps[r.IntN(len(ps))]
			twice := strings.Replace(c.patch, "*** End Patch\n", "*** Delete File: "+p+"\n*** End Patch\n", 1)
			if !strings.Contains(c.patch, ": "+p+"\n") {
				twice = strings.Replace(c.patch, "*** End Patch\n", "*** Delete File: "+p+"\n*** Delete File: ./"+p+"\n*** End Patch\n", 1)
			}
			broken["twice"] = struct{ patch, code string }{twice, CodePatchInvalid}
		}
		// a move onto a file that exists: a move of the patch's sent onto a
		// file the patch leaves alone, or a move added of one such file onto
		// another
		var alone []string
		for _, p := range c.tree.paths() {
			if !strings.Contains(c.patch, ": "+p+"\n") {
				alone = append(alone, p)
			}
		}
		switch {
		case len(c.moves) > 0 && len(alone) > 0:
			from := slices.Sorted(maps.Keys(c.moves))[0]
			onto := strings.Replace(c.patch, "*** Move to: "+c.moves[from]+"\n", "*** Move to: "+alone[0]+"\n", 1)
			broken["onto"] = struct{ patch, code string }{onto, CodeExists}
		case len(alone) > 1:
			onto := strings.Replace(c.patch, "*** End Patch\n", "*** Update File: "+alone[0]+"\n*** Move to: "+alone[1]+"\n*** End Patch\n", 1)
			broken["onto"] = struct{ patch, code string }{onto, CodeExists}
		}
		for way, b := range broken {
			tr, root := newTree(t, Options{Disk: quick{}})
			plant(t, root, c.tree)
			was := snapshot(t, root)
			_, err := tr.Patch(bg, PatchArgs{Patch: b.patch})
			e := fault.As(err)
			require.NotNil(t, e, "seed %d, %s: the patch was not refused:\n%s", seed, way, b.patch)
			assert.Equal(t, b.code, e.Code, "seed %d, %s: %s\n%s", seed, way, e.Reason, b.patch)
			assert.Equal(t, was, snapshot(t, root), "seed %d, %s: a patch refused changes nothing", seed, way)
			ways[way]++
		}
	}
	for _, w := range []string{"context", "twice", "onto"} {
		assert.Greater(t, ways[w], 20, "the seeds break patches every way: %v", ways)
	}
}
