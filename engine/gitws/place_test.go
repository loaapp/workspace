package gitws_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

func detail(t *testing.T, err error, code string) string {
	t.Helper()
	e := fault.As(err)
	require.NotNil(t, e, "%v", err)
	for _, d := range e.Details {
		if d.Code == code {
			return d.Value
		}
	}
	t.Fatalf("no detail %q on %v (%+v)", code, err, e.Details)
	return ""
}

// Placing a remote makes its mirror and a work tree on a branch of the
// workspace's own, at the remote's default branch when no ref is named, and
// answers everything a caller keeps of it. Nothing of a session, an app or
// an alias is asked for.
func TestPlaceARemote(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	tree := filepath.Join(dir(t), "anywhere", "the", "caller", "likes")
	p, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: tree, Branch: "work/one"})
	require.NoError(t, err)
	assert.Equal(t, tree, p.Tree)
	assert.Equal(t, "work/one", p.Branch)
	assert.Equal(t, f.remote, p.Remote)
	assert.Empty(t, p.Local)
	assert.Equal(t, f.g.MirrorPath(f.remote), p.Mirror, "one mirror for the remote, under the home")
	assert.Equal(t, sh(t, tree, "rev-parse", "HEAD"), p.Head)
	assert.Equal(t, p.Head, p.Base, "nothing is committed yet")
	assert.Equal(t, "work/one", sh(t, tree, "rev-parse", "--abbrev-ref", "HEAD"))
	_, err = os.Stat(filepath.Join(tree, "calc.go"))
	require.NoError(t, err)

	// a named ref: a branch of the remote
	sh(t, filepath.Dir(f.remote)+"/seed", "checkout", "-q", "-b", "release")
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(f.remote), "seed", "r.txt"), []byte("r\n"), 0o644))
	sh(t, filepath.Dir(f.remote)+"/seed", "add", "-A")
	sh(t, filepath.Dir(f.remote)+"/seed", "commit", "-m", "release")
	sh(t, filepath.Dir(f.remote)+"/seed", "push", "origin", "release")
	second := filepath.Join(dir(t), "second")
	p2, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Ref: "release", Tree: second, Branch: "work/two"})
	require.NoError(t, err)
	assert.Equal(t, p.Mirror, p2.Mirror, "a second workspace of the repository shares the mirror")
	assert.NotEqual(t, p.Head, p2.Head)
	_, err = os.Stat(filepath.Join(second, "r.txt"))
	require.NoError(t, err, "the mirror was fetched again and has the new branch")
}

// A workspace works on a branch of its own, not on the ref it opens from;
// and a request names a remote or a local clone, one of them.
func TestPlaceRefusesWhatItCannotPlace(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	tree := filepath.Join(dir(t), "t")

	_, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: tree, Branch: "main"})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchIsRef), "%v", err)
	assert.Equal(t, "main", detail(t, err, "is_ref"))
	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Ref: "refs/heads/main", Tree: tree, Branch: "main"})
	assert.True(t, fault.HasCode(err, gitws.CodeBranchIsRef), "%v", err)

	_, err = f.g.Place(ctx, gitws.PlaceRequest{Tree: tree, Branch: "work"})
	assert.True(t, fault.HasCode(err, gitws.CodePlaceSource), "neither: %v", err)
	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Local: "/somewhere", Tree: tree, Branch: "work"})
	assert.True(t, fault.HasCode(err, gitws.CodePlaceSource), "both: %v", err)

	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Branch: "work"})
	assert.Error(t, err, "no path for the tree")
	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: tree})
	assert.Error(t, err, "no branch")
	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: tree, Branch: "--upload-pack=x"})
	assert.Error(t, err, "a branch git would read as an option")
	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Ref: "no-such-ref", Tree: tree, Branch: "work"})
	assert.True(t, fault.HasCode(err, gitws.CodeRefNotFound), "%v", err)

	_, statErr := os.Stat(tree)
	assert.True(t, os.IsNotExist(statErr), "a refused place leaves nothing at the path")
}

// A tree or a branch that is already there is refused, each with its own
// code and the thing in the way in a detail: after a crash between a place
// and the caller's record of it, the caller removes what it did not record
// and places again. It never adopts a tree it has no record of.
func TestPlaceRefusesATreeOrABranchThatIsThere(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	tree := filepath.Join(dir(t), "tree")
	first, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: tree, Branch: "work/one"})
	require.NoError(t, err)

	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: tree, Branch: "work/one"})
	require.Error(t, err, "the same place again")
	assert.True(t, fault.HasCode(err, gitws.CodeTreeExists), "%v", err)
	assert.Equal(t, tree, detail(t, err, "exists"))

	elsewhere := filepath.Join(dir(t), "elsewhere")
	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: elsewhere, Branch: "work/one"})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchExists), "%v", err)
	assert.Equal(t, "work/one", detail(t, err, "exists"))
	_, statErr := os.Stat(elsewhere)
	assert.True(t, os.IsNotExist(statErr))

	// an empty directory at the path is nothing in the way
	empty := filepath.Join(dir(t), "empty")
	require.NoError(t, os.Mkdir(empty, 0o755))
	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: empty, Branch: "work/empty"})
	require.NoError(t, err)
	// a file at the path is
	file := filepath.Join(dir(t), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	_, err = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: file, Branch: "work/file"})
	assert.True(t, fault.HasCode(err, gitws.CodeTreeExists), "%v", err)

	// what the caller does about its orphan: remove it, and place again
	removed, err := f.g.Remove(ctx, first.Mirror, tree)
	require.NoError(t, err)
	assert.Equal(t, "work/one", removed.Branch)
	again, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: tree, Branch: "work/one"})
	require.NoError(t, err, "the same place, made again after its orphan was removed")
	assert.Equal(t, first.Head, again.Head)
	assert.Equal(t, "work/one", sh(t, tree, "rev-parse", "--abbrev-ref", "HEAD"))
}

// Remove leaves a tree's branch, so a place made again meets it. A branch
// that is checked out nowhere and whose tip is the commit the place would
// start it at holds nothing, and is taken: that is the branch of a tree
// that was placed and removed before its caller recorded it. Any other
// branch of the name is still in the way: one with a commit of its own, one
// that stands at another commit than the place starts from, and one a tree
// has checked out. (Found by cli, building Arbor on these functions.)
func TestAPlaceMadeAgainTakesTheBranchItsOrphanLeft(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	place := func(tree, branch string) (gitws.Placement, error) {
		return f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: tree, Branch: branch})
	}
	tree := filepath.Join(dir(t), "tree")
	first, err := place(tree, "work/s1")
	require.NoError(t, err)

	// the crash: the tree is there and nobody recorded it. Removed, placed again.
	_, err = f.g.Remove(ctx, first.Mirror, tree)
	require.NoError(t, err)
	again, err := place(tree, "work/s1")
	require.NoError(t, err)
	assert.Equal(t, first.Head, again.Head)
	assert.Equal(t, first.Head, again.Base)

	// a tree that went by hand, its entry still in the repository
	require.NoError(t, os.RemoveAll(tree))
	byHand, err := place(tree, "work/s1")
	require.NoError(t, err, "a tree removed by hand does not hold its branch for ever")
	assert.Equal(t, first.Head, byHand.Head)

	// a fork's orphan, the same way
	forkTree := filepath.Join(dir(t), "fork")
	fork := gitws.PlaceAtRequest{Mirror: first.Mirror, Tree: forkTree, Branch: "work/f1", At: first.Head}
	_, err = f.g.PlaceAt(ctx, fork)
	require.NoError(t, err)
	_, err = f.g.Remove(ctx, first.Mirror, forkTree)
	require.NoError(t, err)
	_, err = f.g.PlaceAt(ctx, fork)
	require.NoError(t, err)

	// a branch with a commit of its own is somebody's work: never taken
	require.NoError(t, os.WriteFile(filepath.Join(tree, "work.txt"), []byte("work\n"), 0o644))
	worked, _, err := f.g.Commit(ctx, tree, f.id, "work", nil)
	require.NoError(t, err)
	_, err = f.g.Remove(ctx, first.Mirror, tree)
	require.NoError(t, err)
	_, err = place(tree, "work/s1")
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchExists), "%v", err)
	assert.Contains(t, err.Error(), "another commit")
	assert.Equal(t, worked, sh(t, first.Mirror, "rev-parse", "refs/heads/work/s1"), "and it is left as it was")
	_, statErr := os.Stat(tree)
	assert.True(t, os.IsNotExist(statErr))
	// though a fork may open at that very commit on that very branch: its tip is where the place starts
	_, err = f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: first.Mirror, Tree: tree, Branch: "work/s1", At: worked})
	require.NoError(t, err)

	// a branch a tree has checked out
	_, err = place(filepath.Join(dir(t), "other"), "work/s1")
	assert.True(t, fault.HasCode(err, gitws.CodeBranchExists), "%v", err)
	assert.Contains(t, err.Error(), "checked out")
}

// The local exception: a work tree beside a clone a person already has, on
// a branch of its own, their checkout and their uncommitted work untouched.
// The clone must be under one of the roots, as its canonical path, and be
// the top of a clone.
func TestPlaceBesideALocalClone(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	roots := dir(t)
	local := filepath.Join(roots, "mine")
	sh(t, roots, "clone", f.remote, local)
	require.NoError(t, os.WriteFile(filepath.Join(local, "wip.txt"), []byte("mine\n"), 0o644))
	tree := filepath.Join(dir(t), "beside")

	p, err := f.g.Place(ctx, gitws.PlaceRequest{Local: local, Roots: []string{roots}, Tree: tree, Branch: "work/local"})
	require.NoError(t, err)
	assert.Equal(t, local, p.Local)
	assert.Equal(t, local, p.Mirror, "the tree is a work tree of the person's clone")
	assert.Equal(t, f.remote, p.Remote, "the clone's origin")
	assert.Equal(t, sh(t, local, "rev-parse", "HEAD"), p.Head, "at the clone's HEAD when no ref is named")
	assert.Equal(t, "main", sh(t, local, "rev-parse", "--abbrev-ref", "HEAD"), "the person's checkout stays")
	_, err = os.Stat(filepath.Join(tree, "wip.txt"))
	assert.True(t, os.IsNotExist(err), "the person's uncommitted work stays theirs")

	// a named ref is resolved as the clone resolves it
	sh(t, local, "tag", "v1")
	tagged, err := f.g.Place(ctx, gitws.PlaceRequest{Local: local, Roots: []string{roots}, Ref: "v1", Tree: filepath.Join(dir(t), "tagged"), Branch: "work/tagged"})
	require.NoError(t, err)
	assert.Equal(t, p.Head, tagged.Head)

	// through a link, the canonical path is what is checked and what is answered
	link := filepath.Join(dir(t), "link")
	require.NoError(t, os.Symlink(local, link))
	linked, err := f.g.Place(ctx, gitws.PlaceRequest{Local: link, Roots: []string{roots}, Tree: filepath.Join(dir(t), "linked"), Branch: "work/linked"})
	require.NoError(t, err)
	assert.Equal(t, local, linked.Local)

	other := filepath.Join(dir(t), "other")
	for name, c := range map[string]struct {
		local string
		roots []string
		code  string
	}{
		"outside the roots":                       {local, []string{dir(t)}, gitws.CodeLocalOutside},
		"no roots at all":                         {local, nil, gitws.CodeLocalOutside},
		"a root whose name begins the same":       {local, []string{roots[:len(roots)-1]}, gitws.CodeLocalOutside},
		"a path that is not there":                {filepath.Join(roots, "nope"), []string{roots}, gitws.CodeLocalOutside},
		"a directory that is not a clone":         {roots, []string{roots}, gitws.CodeLocalNotClone},
		"a directory inside a clone, not its top": {filepath.Join(local, ".git"), []string{roots}, gitws.CodeLocalNotClone},
	} {
		_, err := f.g.Place(ctx, gitws.PlaceRequest{Local: c.local, Roots: c.roots, Tree: other, Branch: "work/x"})
		require.Error(t, err, name)
		assert.True(t, fault.HasCode(err, c.code), "%s: %v", name, err)
		assert.NotContains(t, err.Error(), "coding.", "%s: the reason names nobody's setting", name)
	}
}

// A fork is a work tree of a repository that is already there, at a commit
// the origin made, pushed or not. A commit that is not in that repository
// is refused as that, not as a failure of git.
func TestPlaceAtACommit(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	origin, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: filepath.Join(dir(t), "origin"), Branch: "work/origin"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(origin.Tree, "a.txt"), []byte("a\n"), 0o644))
	recorded, _, err := f.g.Commit(ctx, origin.Tree, f.id, "a", nil)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(origin.Tree, "b.txt"), []byte("b\n"), 0o644))
	_, _, err = f.g.Commit(ctx, origin.Tree, f.id, "b", nil)
	require.NoError(t, err)

	fork := filepath.Join(dir(t), "fork")
	p, err := f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: origin.Mirror, Tree: fork, Branch: "work/fork", At: recorded})
	require.NoError(t, err)
	assert.Equal(t, recorded, p.Head, "a commit that was never pushed is in the mirror all the same")
	assert.Equal(t, recorded, p.Base)
	assert.Equal(t, origin.Mirror, p.Mirror)
	assert.Empty(t, p.Remote, "the remote and the local clone are the origin's: PlaceAt cannot know them")
	assert.Empty(t, p.Local)
	_, err = os.Stat(filepath.Join(fork, "a.txt"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(fork, "b.txt"))
	assert.True(t, os.IsNotExist(err), "the fork starts where the origin stood")

	_, err = f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: origin.Mirror, Tree: filepath.Join(dir(t), "x"), Branch: "work/x", At: "0123456789abcdef0123456789abcdef01234567"})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeCommitNotThere), "%v", err)
	_, err = f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: filepath.Join(dir(t), "no-mirror"), Tree: filepath.Join(dir(t), "y"), Branch: "work/y", At: recorded})
	assert.True(t, fault.HasCode(err, gitws.CodeCommitNotThere), "a repository that is not on this machine: %v", err)
	_, err = f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: origin.Mirror, Tree: fork, Branch: "work/again", At: recorded})
	assert.True(t, fault.HasCode(err, gitws.CodeTreeExists), "%v", err)
	_, err = f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: origin.Mirror, Tree: filepath.Join(dir(t), "z"), Branch: "work/fork", At: recorded})
	assert.True(t, fault.HasCode(err, gitws.CodeBranchExists), "%v", err)

	// a fork of a workspace that worked beside a local clone: the repository is the person's clone
	roots := dir(t)
	local := filepath.Join(roots, "mine")
	sh(t, roots, "clone", f.remote, local)
	beside, err := f.g.Place(ctx, gitws.PlaceRequest{Local: local, Roots: []string{roots}, Tree: filepath.Join(dir(t), "beside"), Branch: "work/beside"})
	require.NoError(t, err)
	forked, err := f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: beside.Mirror, Tree: filepath.Join(dir(t), "beside-fork"), Branch: "work/beside-fork", At: beside.Head})
	require.NoError(t, err)
	assert.Equal(t, beside.Head, forked.Head)
}

// Remove takes the tree away, leaves the repository, and leaves the branch:
// it is what keeps a workspace's last commit reachable when it was never
// pushed. A tree that is already gone is not an error.
func TestRemoveLeavesTheBranchAndTheMirror(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	p, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: filepath.Join(dir(t), "tree"), Branch: "work/one"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(p.Tree, "a.txt"), []byte("a\n"), 0o644))
	last, _, err := f.g.Commit(ctx, p.Tree, f.id, "never pushed", nil)
	require.NoError(t, err)

	r, err := f.g.Remove(ctx, p.Mirror, p.Tree)
	require.NoError(t, err)
	assert.Equal(t, gitws.Removed{Tree: p.Tree, Branch: "work/one"}, r)
	_, err = os.Stat(p.Tree)
	assert.True(t, os.IsNotExist(err))
	assert.Equal(t, last, sh(t, p.Mirror, "rev-parse", "refs/heads/work/one"), "the branch still holds the last commit")

	again, err := f.g.Remove(ctx, p.Mirror, p.Tree)
	require.NoError(t, err, "a removal that was interrupted is finished by asking again")
	assert.True(t, again.Gone)
	assert.Empty(t, again.Branch)

	// and a fork can still open at that commit
	fork, err := f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: p.Mirror, Tree: filepath.Join(dir(t), "fork"), Branch: "work/fork", At: last})
	require.NoError(t, err)
	assert.Equal(t, last, fork.Head)

	_, err = f.g.Remove(ctx, "", p.Tree)
	assert.Error(t, err)
}

// Two workspaces opening the same repository at once are each placed whole:
// the mirror's fetch and the tree's add are one at a time for a repository.
func TestPlacesOfOneRepositoryAtOnce(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	base := dir(t)
	const n = 6
	var wg sync.WaitGroup
	got := make([]gitws.Placement, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: filepath.Join(base, "t", string(rune('a'+i))), Branch: "work/" + string(rune('a'+i))})
		}()
	}
	wg.Wait()
	for i := range n {
		require.NoError(t, errs[i], "place %d", i)
		assert.Equal(t, got[0].Mirror, got[i].Mirror)
		assert.Equal(t, got[0].Head, got[i].Head)
		assert.Equal(t, "work/"+string(rune('a'+i)), sh(t, got[i].Tree, "rev-parse", "--abbrev-ref", "HEAD"))
	}
	// the same tree asked for twice at once: one is placed, the other refused
	same := filepath.Join(base, "same")
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: same, Branch: "work/same-" + string(rune('a'+i))})
		}()
	}
	wg.Wait()
	refused := 0
	for i := range 2 {
		if errs[i] != nil {
			refused++
			assert.True(t, fault.HasCode(errs[i], gitws.CodeTreeExists), "%v", errs[i])
		}
	}
	assert.Equal(t, 1, refused)
}

// A tree's repository may be elsewhere: a placed tree's is the mirror, or
// the clone a person has; a plain clone's is its own .git. A directory that
// is not the top of a work tree has none of its own, though a repository
// encloses it.
func TestCommonDirIsTheRepositoryOfTheTreeItself(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	p, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: filepath.Join(dir(t), "tree"), Branch: "work/one"})
	require.NoError(t, err)
	got, err := f.g.CommonDir(ctx, p.Tree)
	require.NoError(t, err)
	assert.Equal(t, p.Mirror, got)

	roots := dir(t)
	local := filepath.Join(roots, "mine")
	sh(t, roots, "clone", f.remote, local)
	got, err = f.g.CommonDir(ctx, local)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(local, ".git"), got)
	beside, err := f.g.Place(ctx, gitws.PlaceRequest{Local: local, Roots: []string{roots}, Tree: filepath.Join(dir(t), "beside"), Branch: "work/beside"})
	require.NoError(t, err)
	got, err = f.g.CommonDir(ctx, beside.Tree)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(local, ".git"), got)

	inside := filepath.Join(local, "sub")
	require.NoError(t, os.Mkdir(inside, 0o755))
	got, err = f.g.CommonDir(ctx, inside)
	require.NoError(t, err)
	assert.Empty(t, got, "a repository that encloses a directory is not that directory's")
	got, err = f.g.CommonDir(ctx, dir(t))
	require.NoError(t, err)
	assert.Empty(t, got, "a directory that is no repository")
}

// What the ignore rules leave out is listed without walking into it: a
// directory ignored whole is named once, however much is in it.
func TestIgnoredNamesAnIgnoredDirectoryOnce(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	p, err := f.g.Place(ctx, gitws.PlaceRequest{URL: f.remote, Tree: filepath.Join(dir(t), "tree"), Branch: "work/one"})
	require.NoError(t, err)
	none, err := f.g.Ignored(ctx, p.Tree)
	require.NoError(t, err)
	assert.Empty(t, none)
	require.NoError(t, os.WriteFile(filepath.Join(p.Tree, ".gitignore"), []byte("node_modules/\n*.log\n"), 0o644))
	for _, rel := range []string{"node_modules/a/1.js", "node_modules/a/2.js", "node_modules/b/3.js", "build.log", "src/keep.go", "src/debug.log"} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(p.Tree, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(p.Tree, rel), []byte("x"), 0o644))
	}
	got, err := f.g.Ignored(ctx, p.Tree)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"node_modules/", "build.log", "src/debug.log"}, got)
	files, err := f.g.Files(ctx, p.Tree)
	require.NoError(t, err)
	assert.Contains(t, files, "src/keep.go")
	assert.NotContains(t, files, "build.log")
}
