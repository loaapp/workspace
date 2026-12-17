package gitws

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// Placing a repository: a work tree made for a workspace, of the mirror of
// a remote or beside a clone a person already has, and taken away again.
// These keep no record of what they made. They answer it, and whoever asked
// keeps it (docs/engine-design.md §8, step 2).
//
// They know nothing of sessions, apps or aliases. The path the tree goes to
// and the name of its branch are the caller's naming; which remote, which
// ref and which credential are the caller's to resolve before the call.

// The codes placing refuses with. Each reason is neutral, with the path or
// the name at fault in a detail, so that a caller can put its own setting's
// name on it by the code.
const (
	// CodePlaceSource: the request names neither a remote nor a local
	// clone, or names both.
	CodePlaceSource = "req.invalid.place_source"
	// CodeLocalOutside: the local clone is not under one of the roots a
	// local clone may be under.
	CodeLocalOutside = "auth.forbidden.local_root"
	// CodeLocalNotClone: the local path is not the top of a git clone.
	CodeLocalNotClone = "req.invalid.local_clone"
	// CodeBranchIsRef: the branch to work on is the ref it would open from.
	// A workspace works on a branch of its own.
	CodeBranchIsRef = "req.invalid.branch_is_ref"
	// CodeTreeExists: something is already at the path the tree would go to.
	CodeTreeExists = "conflict.tree_exists"
	// CodeBranchExists: the repository already has a branch of that name.
	CodeBranchExists = "conflict.branch_exists"
	// CodeCommitNotThere: the commit a fork would open at is not in the
	// repository it would be a work tree of.
	CodeCommitNotThere = "not_found.commit"
)

// Placement is what placing a repository made: everything a caller keeps
// of it.
type Placement struct {
	// Tree is the work tree's path, as given.
	Tree string
	// Mirror is what it is a work tree of: the bare mirror of the remote
	// under the home, or the local clone.
	Mirror string
	// Remote is the URL it was cloned from; for a local clone its origin,
	// "" when it has none. Local is the local clone it works beside, made
	// canonical; "" for a remote. PlaceAt cannot know either and leaves
	// them empty: a fork's are its origin's.
	Remote string
	Local  string
	// Branch is the branch it works on, as given.
	Branch string
	// Base is the commit it opened at, and Head the same commit: nothing
	// has been committed on the branch yet.
	Base string
	Head string
}

// PlaceRequest names a remote to mirror, or a local clone to work beside,
// where it opens and where it goes.
type PlaceRequest struct {
	// URL is the remote, and Cred the credential for its clone or its
	// fetch, as a value; the zero Credential is none.
	URL  string
	Cred Credential
	// Local is a clone a person already has, to work beside in a work tree
	// of its own; Roots where such a clone may be. With no roots a local
	// clone is refused.
	Local string
	Roots []string
	// Ref is where it opens. Empty: the remote's default branch; for a
	// local clone, its HEAD.
	Ref string
	// Tree is the path the work tree goes to, and Branch the branch it
	// works on. Both are the caller's naming and both are required.
	Tree   string
	Branch string
}

// Place makes a work tree for a workspace and answers what it made.
//
// For a remote: its mirror under the home is made or fetched, with the
// credential; the tree is added on a new branch at the ref (a branch of
// the remote before a tag or a commit of the same name; the remote's
// default branch when no ref is named). For a local clone: the path is
// made canonical and must be under one of the roots and be the top of a
// clone; the tree is added on a new branch of that clone, at its HEAD or at
// the ref as the clone resolves it.
//
// A tree or a branch that is already there is refused, CodeTreeExists or
// CodeBranchExists: after a crash between a Place and the caller's record
// of it, the caller removes what it did not record and places again, and
// never adopts a tree it has no record of. So that the place made again
// succeeds, a branch of that name is taken, and not refused, when it is
// checked out in no tree and its tip is the commit the place would start it
// at: Remove leaves a tree's branch, and such a branch holds nothing. Two Places on one repository at
// once are safe: the mirror's fetch and the tree's add are each one at a
// time for that repository.
func (g *Git) Place(ctx context.Context, in PlaceRequest) (Placement, error) {
	if (in.URL == "") == (in.Local == "") {
		return Placement{}, fault.New(CodePlaceSource, "a workspace is placed from a remote or beside a local clone: the request names "+
			map[bool]string{true: "neither", false: "both"}[in.URL == ""]).WithRetryable(false)
	}
	if in.Tree == "" {
		return Placement{}, fault.Invalid("placing needs the path the work tree goes to", fault.FieldDetail("tree", "required", "a path"))
	}
	if err := refArg("branch", in.Branch); err != nil {
		return Placement{}, err
	}
	p := Placement{Tree: in.Tree, Branch: in.Branch}
	var at string
	if in.Local != "" {
		real, ok := UnderRoots(in.Local, in.Roots)
		if !ok {
			return Placement{}, fault.New(CodeLocalOutside, "the local clone is not under a root a local clone may be under").
				WithRetryable(false).WithDetails(fault.Detail{Field: "local", Code: "outside_roots", Message: "the path given", Value: in.Local})
		}
		isClone, err := g.IsClone(ctx, real)
		if err != nil {
			return Placement{}, err
		}
		if !isClone {
			return Placement{}, fault.New(CodeLocalNotClone, "the local path is not the top of a git clone").
				WithRetryable(false).WithDetails(fault.Detail{Field: "local", Code: "not_a_clone", Message: "the path given", Value: in.Local})
		}
		p.Local, p.Mirror = real, real
		if p.Remote, err = g.RemoteURL(ctx, real); err != nil {
			return Placement{}, err
		}
		at = "HEAD"
		if in.Ref != "" {
			at = in.Ref
		}
	} else {
		var err error
		p.Remote = in.URL
		if p.Mirror, err = g.Mirror(ctx, in.URL, in.Cred); err != nil {
			return Placement{}, err
		}
		ref := in.Ref
		if ref == "" {
			if ref, err = g.DefaultBranch(ctx, p.Mirror); err != nil {
				return Placement{}, err
			}
		}
		// a branch of the remote, else what the name is (a tag, a commit)
		at = "refs/remotes/origin/" + ref
		if _, err := g.Resolve(ctx, p.Mirror, at); err != nil {
			at = ref
		}
		if in.Branch == ref || in.Branch == strings.TrimPrefix(ref, "refs/heads/") {
			return Placement{}, fault.New(CodeBranchIsRef, "a workspace works on a branch of its own, not on the ref it opens from").
				WithRetryable(false).WithDetails(fault.Detail{Field: "branch", Code: "is_ref", Message: "the ref it opens from", Value: ref})
		}
	}
	head, err := g.addTree(ctx, p.Mirror, in.Tree, in.Branch, at)
	if err != nil {
		return Placement{}, err
	}
	p.Base, p.Head = head, head
	return p, nil
}

// PlaceAtRequest is a fork: a work tree of a repository that is already
// there, on a branch of its own, at a commit.
type PlaceAtRequest struct {
	// Mirror is the repository: what the origin's Placement named, a mirror
	// or the local clone the origin worked beside.
	Mirror string
	// Tree and Branch are the caller's naming, as for Place.
	Tree   string
	Branch string
	// At is the commit. It must already be in Mirror: an origin's commit
	// is, pushed or not, since work trees share their repository's objects.
	At string
}

// PlaceAt adds a work tree of a repository that is already there, at a
// commit. A commit that is not in that repository is refused,
// CodeCommitNotThere, and not as a failure of git. It answers the tree,
// the repository, the branch and the commit; the remote and the local clone
// are the origin's and are left empty.
func (g *Git) PlaceAt(ctx context.Context, in PlaceAtRequest) (Placement, error) {
	if in.Mirror == "" || in.Tree == "" {
		return Placement{}, fault.Invalid("a fork is placed from a repository to a path: name both", fault.FieldDetail("mirror", "required", "the origin's repository"))
	}
	if err := refArg("branch", in.Branch); err != nil {
		return Placement{}, err
	}
	if _, err := os.Stat(in.Mirror); err != nil {
		return Placement{}, fault.New(CodeCommitNotThere, "the repository a fork would be a work tree of is not on this machine").
			WithRetryable(false).WithDetails(fault.Detail{Field: "mirror", Code: "missing", Message: "the path given", Value: in.Mirror})
	}
	if _, err := g.commitOf(ctx, in.Mirror, in.At); err != nil {
		if fault.HasCode(err, CodeRefNotFound) {
			return Placement{}, fault.New(CodeCommitNotThere, "the commit a fork would open at is not in the repository on this machine").
				WithRetryable(false).WithDetails(fault.Detail{Field: "at", Code: "missing", Message: "the commit asked for", Value: in.At})
		}
		return Placement{}, err
	}
	head, err := g.addTree(ctx, in.Mirror, in.Tree, in.Branch, in.At)
	if err != nil {
		return Placement{}, err
	}
	return Placement{Tree: in.Tree, Mirror: in.Mirror, Branch: in.Branch, Base: head, Head: head}, nil
}

// addTree adds the work tree, refusing a tree or a branch that is there.
func (g *Git) addTree(ctx context.Context, repo, tree, branch, at string) (string, error) {
	if err := reservedBranch(branch); err != nil {
		return "", err
	}
	commit, err := g.commitOf(ctx, repo, at)
	if err != nil {
		return "", err
	}
	if _, err := g.run(ctx, repo, "check-ref-format", "--branch", branch); err != nil {
		return "", fault.Invalid(fmt.Sprintf("%q is not a branch name", branch), fault.FieldDetail("branch", "format", "a git branch name"))
	}
	defer g.lock(repo)()
	// an empty directory is nothing; anything else at the path is in the way
	if entries, err := os.ReadDir(tree); err == nil && len(entries) > 0 {
		return "", fault.Conflict(CodeTreeExists, "something is already at the path the work tree would go to").
			WithRetryable(false).WithDetails(fault.Detail{Field: "tree", Code: "exists", Message: "the path", Value: tree})
	} else if err != nil && !os.IsNotExist(err) {
		return "", fault.Conflict(CodeTreeExists, "the path the work tree would go to is not a directory that can be used").
			WithRetryable(false).WithDetails(fault.Detail{Field: "tree", Code: "exists", Message: "the path", Value: tree})
	}
	// A branch of that name is in the way, with one exception: a branch
	// that is checked out nowhere and whose tip is the very commit this
	// place would start it at. Nothing was ever committed on it, so taking
	// it loses nothing. It is what a place leaves when its tree was removed
	// before its caller recorded it, and the place made again must succeed.
	reuse, err := g.unusedBranchAt(ctx, repo, branch, commit)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(tree), 0o755); err != nil {
		return "", fault.Internal("gitws: make "+filepath.Dir(tree), err)
	}
	add := []string{"worktree", "add", "-q", "-b", branch, tree, commit}
	if reuse {
		add = []string{"worktree", "add", "-q", tree, branch}
	}
	if _, err := g.run(ctx, repo, add...); err != nil {
		return "", err
	}
	return g.head(ctx, tree)
}

// unusedBranchAt says whether repo has the branch and may hand it to a new
// tree: false when it has no such branch; true when it has, the branch is
// checked out in no work tree, and its tip is commit; CodeBranchExists for
// any other branch of that name. It is called with repo's lock held.
func (g *Git) unusedBranchAt(ctx context.Context, repo, branch, commit string) (bool, error) {
	tip, err := g.raw(ctx, repo, g.env(), nil, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return false, err
	}
	if tip.Exit != 0 {
		return false, nil
	}
	taken := func(why string) error {
		return fault.Conflict(CodeBranchExists, "the repository already has a branch of that name, "+why).
			WithRetryable(false).WithDetails(fault.Detail{Field: "branch", Code: "exists", Message: "the branch", Value: branch})
	}
	// the entries of trees that are gone are dropped first, so that a tree
	// removed by hand does not hold its branch for ever
	if _, err := g.run(ctx, repo, "worktree", "prune"); err != nil {
		return false, err
	}
	out, err := g.run(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "branch refs/heads/"+branch {
			return false, taken("checked out in a work tree")
		}
	}
	if strings.TrimSpace(string(tip.Stdout)) != commit {
		return false, taken("which stands at another commit than this place would start it at")
	}
	return true, nil
}

// Removed is what Remove did.
type Removed struct {
	// Tree is the path asked for; Gone says nothing was there to remove.
	Tree string
	Gone bool
	// Branch is the branch the tree was on. It is left in the repository,
	// always: it is what keeps a workspace's last commit reachable when it
	// was never pushed, and a fork opens there. "" when the tree was gone
	// or its branch could not be read.
	Branch string
}

// Remove takes a work tree away. It leaves the repository it was a work
// tree of, and it leaves the tree's branch in that repository. A tree that
// is already gone is not an error: a removal that was interrupted is
// finished by asking again.
func (g *Git) Remove(ctx context.Context, mirror, tree string) (Removed, error) {
	if mirror == "" || tree == "" {
		return Removed{}, fault.Invalid("removing a work tree needs its repository and its path")
	}
	r := Removed{Tree: tree}
	if _, err := os.Stat(tree); err != nil {
		r.Gone = true
	} else if res, err := g.raw(ctx, tree, g.env(), nil, "rev-parse", "--abbrev-ref", "HEAD"); err == nil && res.Exit == 0 {
		if b := strings.TrimSpace(string(res.Stdout)); b != "HEAD" {
			r.Branch = b
		}
	}
	if err := g.RemoveWorktree(ctx, mirror, tree); err != nil {
		return Removed{}, err
	}
	return r, nil
}

// UnderRoots says path, made canonical, is one of roots or under one, and
// answers the canonical path. It is the check on a local clone, and it is
// written once: a path is compared whole, a part at a time, never as a
// prefix of characters, and through whatever links it goes.
func UnderRoots(path string, roots []string) (string, bool) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	for _, r := range roots {
		root, err := filepath.EvalSymlinks(r)
		if err != nil {
			continue
		}
		if real == root || strings.HasPrefix(real, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator)) {
			return real, true
		}
	}
	return "", false
}
