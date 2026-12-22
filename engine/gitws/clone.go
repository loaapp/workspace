package gitws

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/loaapp/workspace/engine/fault"
)

// A plain clone (docs/serve.md, "Setup at first use"): the repository's own
// clone in a directory the caller made empty, on a branch of the workspace's
// own. It is what a workspace is when a host is built from nothing but a
// remote: no mirror under git's home, no work tree that depends on one, so
// that the tree and the volume it is on are the whole of the repository.
//
// It keeps no record of what it made. It answers it, and whoever asked keeps
// it.

// The values of Cloned.OpenedFrom: where the workspace's branch opened.
const (
	// OpenedFromRef: the remote had no branch of that name, so the branch
	// began at the ref (the remote's default branch when none was named).
	OpenedFromRef = "ref"
	// OpenedFromRemoteBranch: the remote already had a branch of that name,
	// the saved work of a workspace whose host was lost, and the branch
	// opens at it.
	OpenedFromRemoteBranch = "remote_branch"
	// OpenedFromSaveBranch: the remote had the ref the workspace's saves go to
	// (CloneRequest.SaveBranch), and the branch opens at its head, whether or
	// not the remote also has the branch itself. A save is the work of a host
	// that was lost, and the newest the workspace has.
	OpenedFromSaveBranch = "save_branch"
)

// What a clone does where the remote already has a branch of the workspace's
// own name.
const (
	// ExistingRefuse, the zero value: the clone is refused, CodeBranchExists.
	ExistingRefuse = ""
	// ExistingOpen: the tree opens at the head of that branch.
	ExistingOpen = "open"
)

// CloneRequest says where a clone goes and what it opens as.
type CloneRequest struct {
	// Dir is the directory the repository goes to: there, and empty. It is
	// never made over anything, and never removed.
	Dir string
	// Ref is where the branch begins when the remote has none of its name: a
	// branch of the remote before a tag or a commit of the same name. Empty:
	// the remote's default branch.
	Ref string
	// Branch is the branch the workspace works on, the caller's naming. It
	// may not be the ref it begins from: a workspace works on a branch of
	// its own.
	Branch string
	// Existing is what is done where the remote has the branch already:
	// ExistingRefuse (the zero value) or ExistingOpen.
	Existing string
	// SaveBranch is the ref an embedder's saves go to instead of Branch, "" for
	// none. Where Existing is ExistingOpen the tree opens at the head of
	// SaveBranch if the remote has it, else at Branch's if it has that, else
	// at the ref; where it is ExistingRefuse either one on the remote refuses
	// the clone. It is not Branch, and not the ref the branch begins from.
	SaveBranch string
	// AfterClone, when set, is called once the clone is made and before the
	// branch is checked out: what a caller marks the tree with, so that a crash
	// at any point after leaves a tree that is only .git or is marked. An error
	// takes the clone away.
	AfterClone func(dir string) error
}

// Cloned is what a clone made, everything a caller keeps of it.
type Cloned struct {
	// Branch is the branch the tree is on, as asked.
	Branch string
	// Base is the commit the ref names, and Head the commit the branch opened
	// at: the same, unless the remote's branch of that name was already
	// there (OpenedFromRemoteBranch).
	Base, Head string
	// HeadTime is when the commit the branch opened at was made: for a
	// branch the remote already had, when it was saved.
	HeadTime   time.Time
	OpenedFrom string
	// From is the branch of the remote the tree opened at, "" where it began at
	// the ref: Branch for OpenedFromRemoteBranch, SaveBranch for
	// OpenedFromSaveBranch.
	From string
}

// CloneFrom clones the remote into in.Dir and puts the tree on in.Branch.
//
// The clone is made as a gated fetch is: through the gated argument set
// (hooks off, no redirect followed, the only credential helper one that is
// scoped to this remote and asks for the credential over the run's own
// pipe), so the credential is asked for once, as the operation git_fetch,
// only if the remote asks, and it is in no argument, no environment and no
// file of the clone. What the clone's configuration holds is the remote's
// URL and its branches.
//
// A branch the remote has already is where the tree opens
// (OpenedFromRemoteBranch); else the branch begins at the ref. A directory
// that holds anything is refused (CodeTreeExists), and a branch that is the
// ref is refused (CodeBranchIsRef); a clone that fails for any reason takes
// away what it wrote, so the same call made again meets the empty directory
// it began with.
func (g *Git) CloneFrom(ctx context.Context, r Remote, in CloneRequest) (cloned Cloned, err error) {
	if err := r.Valid(); err != nil {
		return Cloned{}, err
	}
	if in.Dir == "" {
		return Cloned{}, fault.Invalid("a clone needs the directory it goes to", fault.FieldDetail("dir", "required", "a path"))
	}
	if err := cloneName("branch", in.Branch); err != nil {
		return Cloned{}, err
	}
	if in.Ref != "" {
		if err := cloneName("ref", in.Ref); err != nil {
			return Cloned{}, err
		}
		if sameBranch(in.Branch, in.Ref) {
			return Cloned{}, branchIsRef(in.Ref)
		}
	}
	if err := os.MkdirAll(in.Dir, 0o755); err != nil {
		return Cloned{}, fault.Internal("gitws: make "+in.Dir, err)
	}
	if entries, err := os.ReadDir(in.Dir); err != nil {
		return Cloned{}, fault.Conflict(CodeTreeExists, "the path the clone would go to is not a directory that can be used").
			WithRetryable(false).WithDetails(fault.Detail{Field: "tree", Code: "exists", Message: "the path", Value: in.Dir})
	} else if len(entries) > 0 {
		return Cloned{}, fault.Conflict(CodeTreeExists, "something is already at the path the clone would go to").
			WithRetryable(false).WithDetails(fault.Detail{Field: "tree", Code: "exists", Message: "the path", Value: in.Dir})
	}
	if _, err := g.run(ctx, in.Dir, "check-ref-format", "--branch", in.Branch); err != nil {
		return Cloned{}, fault.Invalid("the branch is not a branch name git can be given", fault.FieldDetail("branch", "format", "a git branch name"))
	}
	if in.SaveBranch != "" {
		if err := cloneName("save_branch", in.SaveBranch); err != nil {
			return Cloned{}, err
		}
		if _, err := g.run(ctx, in.Dir, "check-ref-format", "--branch", in.SaveBranch); err != nil {
			return Cloned{}, fault.Invalid("the save branch is not a branch name git can be given", fault.FieldDetail("save_branch", "format", "a git branch name"))
		}
		if sameBranch(in.SaveBranch, in.Branch) || (in.Ref != "" && sameBranch(in.SaveBranch, in.Ref)) {
			return Cloned{}, fault.Invalid("the save branch is a ref of its own: not the branch, and not the ref the branch begins from", fault.FieldDetail("save_branch", "is_branch", "another ref"))
		}
	}
	// whatever this leaves in the directory on any failure is taken away: it
	// was empty, and the caller that tries again meets it so
	defer func() {
		if err != nil {
			emptyOut(in.Dir)
		}
	}()

	args, ask, shown, said := g.gated(WithOperation(ctx, OperationFetch), r)
	ctx = WithOperation(ctx, OperationFetch)
	args = append(args, "clone", "--quiet", "--no-checkout", "--origin", "origin", "--template=", "--end-of-options", r.URL, ".")
	res, rerr := g.o.Runner.Run(ctx, Cmd{Dir: in.Dir, Args: append(g.overrides(), args...), Env: g.env(), Ask: ask})
	if rerr != nil {
		if ctx.Err() != nil {
			return Cloned{}, fault.Unavailable("git: clone", ctx.Err())
		}
		return Cloned{}, fault.New(CodeUnavailable, "git could not run on this node: "+shown(rerr.Error())).WithRetryable(false)
	}
	if res.Exit != 0 {
		return Cloned{}, gatedFailure("clone", res, shown, said, CodeFetch)
	}

	// the remote's default branch is never the workspace's own, whether or not
	// a ref is named: a tag as the ref with the default as the branch would open
	// the tree at the default branch and ignore the ref
	def := ""
	if out, err := g.raw(ctx, in.Dir, g.env(), nil, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); err != nil {
		return Cloned{}, err
	} else if out.Exit == 0 {
		def = strings.TrimPrefix(strings.TrimSpace(string(out.Stdout)), "refs/remotes/origin/")
	}
	if def != "" && sameBranch(in.Branch, def) {
		return Cloned{}, branchIsRef(def)
	}
	ref := in.Ref
	if ref == "" {
		if def == "" {
			return Cloned{}, fault.New(CodeRefNotFound, "the remote names no default branch, and no ref was named").WithRetryable(false).
				WithDetails(fault.Detail{Field: "ref", Code: "no_default", Message: "a ref to begin from"})
		}
		ref = def
	}
	// the ref: a branch of the remote before a tag or a commit of the name. It
	// must name something, whether or not the remote has the branch: it was asked for
	base, baseErr := g.commitOf(ctx, in.Dir, "refs/remotes/origin/"+strings.TrimPrefix(ref, "refs/heads/"))
	if baseErr != nil {
		base, baseErr = g.commitOf(ctx, in.Dir, ref)
	}
	if baseErr != nil {
		return Cloned{}, fault.New(CodeRefNotFound, "the ref names no branch, tag or commit the clone holds").WithRetryable(false).
			WithDetails(fault.Detail{Field: "ref", Code: "not_found", Message: "a branch, a tag or a commit of the remote"})
	}
	if in.SaveBranch != "" && def != "" && sameBranch(in.SaveBranch, def) {
		return Cloned{}, fault.Invalid("the save branch is the remote's default branch: saves are never written there", fault.FieldDetail("save_branch", "is_default", "another ref"))
	}
	start, openedFrom, from := base, OpenedFromRef, ""
	saved, savedErr := g.commitOf(ctx, in.Dir, "refs/remotes/origin/"+in.Branch)
	hasBranch := savedErr == nil
	var saveHead string
	hasSave := false
	if in.SaveBranch != "" {
		if h, err := g.commitOf(ctx, in.Dir, "refs/remotes/origin/"+in.SaveBranch); err == nil {
			saveHead, hasSave = h, true
		}
	}
	if hasBranch || hasSave {
		switch {
		case in.Existing != ExistingOpen:
			field, what := "branch", "a branch the remote does not have"
			if !hasBranch {
				field, what = "save_branch", "a save branch the remote does not have"
			}
			return Cloned{}, fault.Conflict(CodeBranchExists, "the remote already has a branch of that name").WithRetryable(false).
				WithDetails(fault.Detail{Field: field, Code: "exists", Message: what})
		case def == "":
			// the default branch cannot be told from the branch: opening the
			// default for work is what the rule against it is for
			return Cloned{}, fault.New(CodeRefNotFound, "the remote names no default branch, so a branch it already has cannot be told from it").WithRetryable(false).
				WithDetails(fault.Detail{Field: "ref", Code: "no_default", Message: "a remote with a default branch"})
		case hasSave:
			start, openedFrom, from = saveHead, OpenedFromSaveBranch, in.SaveBranch
		default:
			start, openedFrom, from = saved, OpenedFromRemoteBranch, in.Branch
		}
	}
	if in.AfterClone != nil {
		if err := in.AfterClone(in.Dir); err != nil {
			return Cloned{}, err
		}
	}
	// the clone made a local branch of the remote's default; it is the workspace's
	// own branch that is left
	stale := ""
	if out, err := g.raw(ctx, in.Dir, g.env(), nil, "symbolic-ref", "-q", "--short", "HEAD"); err == nil && out.Exit == 0 {
		stale = strings.TrimSpace(string(out.Stdout))
	}
	// -f: the clone made no checkout, so the index and the tree are empty and
	// the branch's files are not changes to carry across
	if _, err := g.run(ctx, in.Dir, "checkout", "-q", "-f", "-B", in.Branch, start, "--"); err != nil {
		return Cloned{}, err
	}
	if stale != "" && stale != in.Branch {
		_, _ = g.raw(ctx, in.Dir, g.env(), nil, "branch", "-D", "--", stale)
	}
	head, err := g.head(ctx, in.Dir)
	if err != nil {
		return Cloned{}, err
	}
	out := Cloned{Branch: in.Branch, Base: base, Head: head, OpenedFrom: openedFrom, From: from}
	if secs, err := g.run(ctx, in.Dir, "log", "-1", "--format=%ct", head); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(secs), 10, 64); err == nil {
			out.HeadTime = time.Unix(n, 0).UTC()
		}
	}
	return out, nil
}

// sameBranch says the branch is the ref, named plainly or as a full ref.
func sameBranch(branch, ref string) bool {
	return branch == ref || branch == strings.TrimPrefix(ref, "refs/heads/")
}

// cloneName refuses what git would read as an option or cannot hold, saying
// which part and not what it held: a name is the caller's text.
func cloneName(what, name string) error {
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\n") {
		return fault.Invalid("the "+what+" is not a name git can be given", fault.FieldDetail(what, "format", "a branch, a tag or a commit"))
	}
	return nil
}

func branchIsRef(ref string) error {
	return fault.New(CodeBranchIsRef, "a workspace works on a branch of its own, not on the ref it opens from").
		WithRetryable(false).WithDetails(fault.Detail{Field: "branch", Code: "is_ref", Message: "the ref it opens from", Value: strings.TrimPrefix(ref, "refs/heads/")})
}

// emptyOut takes away everything in dir and leaves dir, which may be a mount.
// emptyOutWith takes away what is in dir with remove, .git last, and stops at the
// first failure: an interrupted wipe leaves .git, and the marker in it, to say
// whose the tree is.
func emptyOutWith(dir string, remove func(string) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var last string
	for _, e := range entries {
		if e.Name() == ".git" {
			last = filepath.Join(dir, e.Name())
			continue
		}
		if err := remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	if last != "" {
		return remove(last)
	}
	return nil
}

func emptyOut(dir string) { _ = emptyOutWith(dir, os.RemoveAll) }

// EmptyOut takes away everything in dir and leaves dir itself, which may be
// a mount point: for a caller that made the directory empty and began a
// clone in it, and means to begin again.
func EmptyOut(dir string) error {
	if err := emptyOutWith(dir, os.RemoveAll); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s could not be emptied", dir)
	}
	return nil
}
