package gitws

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/loaapp/workspace/engine/fault"
)

// Branches of a repository without a work tree, and the removal of a
// workspace's refs once the workspace is gone. A workspace leaves its
// branch (Remove) so that its last commit stays reachable and a fork can
// open there; these two are how an embedder makes such a branch for a fork
// before the fork's tree is placed, and takes the refs away when the
// workspace is purged for good.

const (
	// CodeBranchIsDefault is a branch that is the repository's default
	// branch: no workspace makes it or removes it.
	CodeBranchIsDefault = "req.invalid.branch_is_default"
	// CodeBranchCheckedOut is a branch a work tree still has checked out:
	// its refs are not removed while a tree stands on it.
	CodeBranchCheckedOut = "conflict.branch_checked_out"
)

// DefaultPruneGrace is the grace an embedder gives PruneOptions: an hour.
const DefaultPruneGrace = time.Hour

// isDefault says branch is the default branch of repo as its last fetch saw
// it. A repository that names none (a clone with no origin head) has no
// default to protect here.
func (g *Git) isDefault(ctx context.Context, repo, branch string) (bool, error) {
	def, err := g.DefaultBranch(ctx, repo)
	if err != nil {
		if fault.HasCode(err, CodeRefNotFound) {
			return false, nil
		}
		return false, err
	}
	return def == branch, nil
}

// CreateBranch makes branch in repo (a mirror, or a person's local clone) at
// commit, with no work tree: the ref and nothing else. A branch that is there
// at that commit is already done; one that is there at another commit is
// refused, CodeBranchExists, and left as it is; the default branch is
// refused, CodeBranchIsDefault, whatever it points at; and a commit the
// repository does not have is refused, CodeCommitNotThere. It is made under
// the repository's lock and in one step that fails if the branch appeared
// meanwhile.
func (g *Git) CreateBranch(ctx context.Context, repo, branch, commit string) error {
	if err := refArg("branch", branch); err != nil {
		return err
	}
	if err := refArg("commit", commit); err != nil {
		return err
	}
	if err := g.branchName(ctx, repo, branch); err != nil {
		return err
	}
	defer g.lock(repo)()
	if def, err := g.isDefault(ctx, repo, branch); err != nil {
		return err
	} else if def {
		return fault.New(CodeBranchIsDefault, "the default branch is not a workspace's to make").
			WithRetryable(false).WithDetails(fault.Detail{Field: "branch", Code: "is_default", Message: "the branch", Value: branch})
	}
	at, err := g.commitOf(ctx, repo, commit)
	if err != nil {
		if fault.HasCode(err, CodeRefNotFound) {
			return fault.New(CodeCommitNotThere, "the commit the branch would be made at is not in the repository on this machine").
				WithRetryable(false).WithDetails(fault.Detail{Field: "commit", Code: "missing", Message: "the commit asked for", Value: commit})
		}
		return err
	}
	ref := "refs/heads/" + branch
	tip, err := g.raw(ctx, repo, g.env(), nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return err
	}
	if tip.Exit == 0 {
		if strings.TrimSpace(string(tip.Stdout)) == at {
			return nil
		}
		return branchTaken(branch)
	}
	// the empty old value: git makes the ref only if there is none
	res, err := g.raw(ctx, repo, g.env(), nil, "update-ref", ref, at, "")
	if err != nil {
		return err
	}
	if res.Exit != 0 {
		// made by someone since the look above: the same answer, from the ref
		if now, err := g.commitOf(ctx, repo, ref); err == nil {
			if now == at {
				return nil
			}
			return branchTaken(branch)
		}
		return failed("update-ref", res)
	}
	return nil
}

// branchName refuses what is not the name of a branch: git's own rules, and
// the revision forms (`@{-1}`, `x~1`) a ref check lets through.
func (g *Git) branchName(ctx context.Context, repo, branch string) error {
	if err := refArg("branch", branch); err != nil {
		return err
	}
	if err := reservedBranch(branch); err != nil {
		return err
	}
	bad := strings.Contains(branch, "@{")
	if !bad {
		if _, err := g.run(ctx, repo, "check-ref-format", "--branch", branch); err != nil {
			bad = true
		}
	}
	if bad || strings.HasPrefix(branch, "refs/") {
		return fault.Invalid(fmt.Sprintf("%q is not a branch name", branch), fault.FieldDetail("branch", "format", "a git branch name"))
	}
	return nil
}

// unnamedTreePrefix begins the key of the snapshots of a workspace that has
// no branch of its own (snapshotPrefix): a branch of that prefix could be
// confused with one, so none is made, removed or snapshotted under.
const unnamedTreePrefix = "tree@"

func reservedBranch(branch string) error {
	if strings.HasPrefix(branch, unnamedTreePrefix) {
		return fault.Invalid(fmt.Sprintf("%q is not a branch name a workspace may have: %q begins the names of unnamed trees' snapshots", branch, unnamedTreePrefix), fault.FieldDetail("branch", "reserved", "a branch not beginning with "+unnamedTreePrefix))
	}
	return nil
}

func branchTaken(branch string) error {
	return fault.Conflict(CodeBranchExists, "the repository already has a branch of that name, which stands at another commit").
		WithRetryable(false).WithDetails(fault.Detail{Field: "branch", Code: "exists", Message: "the branch", Value: branch})
}

// PruneOptions say how RemoveWorkspaceRefs prunes.
type PruneOptions struct {
	// Grace keeps the unreachable objects younger than it: a writer in the
	// same repository (another workspace's snapshot, a fetch) makes objects
	// before it points a ref at them, and a prune that took them would
	// corrupt it. Zero prunes whatever nothing reaches, now; an embedder
	// whose workspaces run beside the removal passes DefaultPruneGrace.
	Grace time.Duration
	// KeepRemoteTracking keeps the mirror's remote-tracking ref of the branch
	// (refs/remotes/<remote>/<branch>, which a fetch of the pushed branch leaves).
	// The default removes it: it is the workspace's, and a mirror that kept it would
	// hold the session's commits and name for good. A person's local clone keeps
	// its own whatever this says.
	KeepRemoteTracking bool
}

// RefsRemoved is what RemoveWorkspaceRefs did.
type RefsRemoved struct {
	// Refs are the refs deleted, by full name: the branch, what a checkout
	// saved of it, the workspace's snapshots and, in a mirror, the remote-tracking
	// ref of the branch (refs/remotes/<remote>/<branch>).
	Refs []string `json:"refs"`
	// Pruned says objects were pruned. It is false for a person's local
	// clone, where only refs are removed: see RemoveWorkspaceRefs.
	Pruned bool `json:"pruned"`
	// Objects is how many objects the repository held less afterwards.
	Objects int `json:"objects"`
	// Took is how long it took, by the Git's clock.
	Took time.Duration `json:"took"`
}

// RemoveWorkspaceRefs removes what a workspace's branch left in repo (a
// mirror, or a person's local clone) and prunes the objects only it
// reached. A branch that any work tree has checked out, the repository's own
// (a person's checkout) among them, is refused, CodeBranchCheckedOut, and so
// is the default branch when the repository names one. Nothing is pushed or
// deleted on any remote.
//
// What is removed: the branch, refs/heads/<branch>; the heads a checkout
// saved of it, <Options.SavedRefs><branch>/<12 hex>; and its snapshots,
// refs/workspace/snapshots/<branch>/<n> (SnapshotOptions.Branch), all
// matched exactly so that a branch that begins with this one's name keeps its
// own; and, in a mirror only, the remote-tracking ref a fetch of the pushed
// branch left, refs/remotes/<remote>/<branch>, for each remote the mirror has
// (PruneOptions.KeepRemoteTracking keeps it), so that the mirror holds nothing
// of the workspace and the prune frees what only it reached. The reflogs of
// those refs are expired.
//
// In a local clone the engine cannot tell a branch it made from one a person
// made: nothing marks it, so the caller must name only a workspace's branch,
// and the guards above are all that stand between a wrong name and a deleted
// branch.
//
// In a mirror (a bare repository the engine made) it then prunes: git gc
// --prune, which drops what no ref, reflog or work tree's index reaches and is
// older than PruneOptions.Grace (none: now). The prune holds the repository's
// objects alone (hold.go), so it waits, within ctx, for every git command the
// engine has running in that repository, a fetch or a push among them, and
// while it waits every new command there queues behind it; a ctx that ends
// first ends the wait, unavailable and retryable, with the refs already
// removed (a second call prunes). The hold is in this process: one process
// owns a mirror and one Git a home. It does not cover a git the engine does
// not run: a `git commit` typed in a workspace's shell under the sandbox
// strategy none, or another process's, can lose its commit to a prune between
// its objects and its ref; under seatbelt and bubblewrap the mirror is
// read-only to the shell and the case does not arise. An embedder that cannot
// accept that gives a Grace (DefaultPruneGrace).
//
// In a person's local clone it prunes nothing: git's reachability counts the
// refs, the reflogs and the indexes, but not the objects a person has made and
// not yet pointed anything at, a commit being built, a stash being dropped,
// and a prune cannot tell those from the workspace's; the objects stay and
// git's own gc, which has its own grace, collects them. A second call finds
// nothing to remove and says so.
func (g *Git) RemoveWorkspaceRefs(ctx context.Context, repo, branch string, o PruneOptions) (RefsRemoved, error) {
	if err := g.branchName(ctx, repo, branch); err != nil {
		return RefsRemoved{}, err
	}
	began := g.o.Clock.Now()
	defer g.lock(repo)()
	if def, err := g.isDefault(ctx, repo, branch); err != nil {
		return RefsRemoved{}, err
	} else if def {
		return RefsRemoved{}, fault.New(CodeBranchIsDefault, "the default branch is not a workspace's to remove").
			WithRetryable(false).WithDetails(fault.Detail{Field: "branch", Code: "is_default", Message: "the branch", Value: branch})
	}
	// the entries of trees that are gone are dropped first, as a place does
	if _, err := g.run(ctx, repo, "worktree", "prune"); err != nil {
		return RefsRemoved{}, err
	}
	list, err := g.run(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return RefsRemoved{}, err
	}
	// every work tree, the repository's own among them: in a person's clone
	// the first is their checkout, and its branch is theirs, never removed
	for _, block := range strings.Split(strings.TrimSpace(list), "\n\n") {
		for _, line := range strings.Split(block, "\n") {
			if strings.TrimSpace(line) == "branch refs/heads/"+branch {
				return RefsRemoved{}, fault.Conflict(CodeBranchCheckedOut, "a work tree still has the branch checked out (a workspace's tree, or a person's own checkout): its refs are not removed").
					WithRetryable(false).WithDetails(fault.Detail{Field: "branch", Code: "checked_out", Message: "the branch", Value: branch})
			}
		}
	}
	var doomed []string
	if res, err := g.raw(ctx, repo, g.env(), nil, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		return RefsRemoved{}, err
	} else if res.Exit == 0 {
		doomed = append(doomed, "refs/heads/"+branch)
	}
	saved, err := g.savedHeads(ctx, repo, branch)
	if err != nil {
		return RefsRemoved{}, err
	}
	doomed = append(doomed, saved...)
	// a mirror (a bare repository the engine made) also holds, for a branch that was pushed and
	// fetched, the remote-tracking ref of it: the workspace's too, and removed in the same
	// transaction, so the mirror keeps nothing of the session. A person's local clone keeps its own.
	bare, err := g.run(ctx, repo, "rev-parse", "--is-bare-repository")
	if err != nil {
		return RefsRemoved{}, err
	}
	isMirror := strings.TrimSpace(bare) == "true"
	if isMirror && !o.KeepRemoteTracking {
		remotes, err := g.run(ctx, repo, "remote")
		if err != nil {
			return RefsRemoved{}, err
		}
		for _, remote := range strings.Fields(remotes) {
			ref := "refs/remotes/" + remote + "/" + branch
			if res, err := g.raw(ctx, repo, g.env(), nil, "rev-parse", "--verify", "--quiet", ref); err != nil {
				return RefsRemoved{}, err
			} else if res.Exit == 0 {
				doomed = append(doomed, ref)
			}
		}
	}
	snaps, err := g.refsUnder(ctx, repo, SnapshotRefs+branch+"/")
	if err != nil {
		return RefsRemoved{}, err
	}
	for _, ref := range snaps {
		if _, err := strconv.Atoi(strings.TrimPrefix(ref, SnapshotRefs+branch+"/")); err == nil { // not a deeper branch's
			doomed = append(doomed, ref)
		}
	}
	out := RefsRemoved{Refs: []string{}}
	if len(doomed) > 0 {
		// a ref that keeps a reflog has it expired; deleting the ref
		// removes the log with it, this is for a log git is asked about first
		var logged []string
		for _, ref := range doomed {
			if res, err := g.raw(ctx, repo, g.env(), nil, "reflog", "exists", ref); err != nil {
				return RefsRemoved{}, err
			} else if res.Exit == 0 {
				logged = append(logged, ref)
			}
		}
		if len(logged) > 0 {
			args := append([]string{"reflog", "expire", "--expire=now", "--expire-unreachable=now"}, logged...)
			if _, err := g.run(ctx, repo, args...); err != nil {
				return RefsRemoved{}, err
			}
		}
		var tx strings.Builder
		for _, ref := range doomed {
			tx.WriteString("delete " + ref + "\n")
		}
		res, err := g.raw(ctx, repo, g.env(), []byte(tx.String()), "update-ref", "--stdin")
		if err != nil {
			return RefsRemoved{}, err
		}
		if res.Exit != 0 {
			return RefsRemoved{}, failed("update-ref", res)
		}
		out.Refs = doomed
	}
	if isMirror {
		// nothing that makes objects and has not yet referred to them runs
		// while the prune does, and the prune waits for what is in flight
		ctx, release, err := g.exclusively(ctx, repo)
		if err != nil {
			return RefsRemoved{}, err
		}
		defer release()
		before, err := g.objectCount(ctx, repo)
		if err != nil {
			return RefsRemoved{}, err
		}
		expire := "now"
		if o.Grace > 0 {
			expire = strconv.FormatInt(int64(o.Grace/time.Second), 10) + ".seconds.ago"
		}
		if _, err := g.run(ctx, repo, "-c", "gc.autoDetach=false", "gc", "--quiet", "--prune="+expire); err != nil {
			return RefsRemoved{}, err
		}
		after, err := g.objectCount(ctx, repo)
		if err != nil {
			return RefsRemoved{}, err
		}
		out.Pruned = true
		if before > after {
			out.Objects = before - after
		}
	}
	out.Took = g.o.Clock.Now().Sub(began)
	return out, nil
}

// refsUnder are the refs of repo under prefix (a name that ends in "/"), or
// the ref named when prefix is a whole ref name.
func (g *Git) refsUnder(ctx context.Context, repo, prefix string) ([]string, error) {
	out, err := g.run(ctx, repo, "for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range strings.Split(out, "\n") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// savedHeads are the refs a checkout saved of branch: exactly
// <Options.SavedRefs><branch>/<12 hex>, so that the heads of a branch that
// is deeper in the same namespace (a/b beside a) are not taken.
func (g *Git) savedHeads(ctx context.Context, repo, branch string) ([]string, error) {
	all, err := g.refsUnder(ctx, repo, g.o.SavedRefs+branch+"/")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range all {
		rest := strings.TrimPrefix(name, g.o.SavedRefs+branch+"/")
		if len(rest) == 12 && strings.Trim(rest, "0123456789abcdef") == "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// objectCount is how many objects repo holds, loose and packed.
func (g *Git) objectCount(ctx context.Context, repo string) (int, error) {
	out, err := g.run(ctx, repo, "count-objects", "-v")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ": ")
		if ok && (k == "count" || k == "in-pack") {
			c, _ := strconv.Atoi(strings.TrimSpace(v))
			n += c
		}
	}
	return n, nil
}
