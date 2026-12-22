package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// Save is an embedder's operation, never one the engine decides and never a
// tool of the contract (docs/decisions/save.md): commit what the tree holds
// and send the workspace's own branch to the remote, so that work outlives
// the machine it is on and a new host can be rebuilt from the remote alone.
//
// It takes no branch: it pushes the branch the tree is on to the branch of
// the same name, through the same gated path git_push uses (the steering
// check, the plan, the protected-path judgement), and never forces. It needs
// a way to a credential for the remote (Remote.Credential) and not the
// leave to push (Remote.Push, the policy's push): that leave is a model's,
// and a workspace whose model may push nothing is still saved by its
// embedder. Snapshot refs are not sent: the branch is all that goes.
//
// The checkpoint leaves out what Checkpoint leaves out: the protected paths
// and every path the owner hides from reading (deny_read), which the engine's
// git never commits (docs/decisions/2026-12-15-decision-deny-read-git.md).
// Each is named in the result.
//
// The result says what was done even where the error says why not all was:
// a credential the remote refused, a remote that was not reached or whose
// branch moved (Diverged says where both stand; nothing is merged or
// rebased), a push the guard refused, a checkpoint that could not be made.
// A checkpoint that cannot be made does not hold back what is committed:
// that is pushed, and the error is the checkpoint's.
func (e *Engine) Save(ctx context.Context, reason string) (SaveResult, error) {
	var res SaveResult
	if e.isClosed() {
		return res, errClosed()
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return res, err
	}
	switch {
	case e.RemoteURL() == "":
		return res, fault.New(CodeNoRemote, "this workspace was given no remote to save to").WithRetryable(false)
	case !e.RemoteCredential():
		return res, fault.New(CodeCredential, "this workspace holds no way to a credential for its remote, so nothing can be saved to it").WithRetryable(false)
	}
	if reason == "" {
		reason = "a save"
	}
	// what the call carries is judged before anything is done
	if err := e.CheckRemote(ctx, gitws.OperationPush); err != nil {
		return res, err
	}
	release, err := e.saveTurn(ctx)
	if err != nil {
		return res, err
	}
	defer release()

	// the branch saved is the workspace's own: the tree's head is on it
	st, err := g.Status(ctx, e.root)
	if err != nil {
		return res, err
	}
	switch {
	case e.d.Branch == "":
		return res, fault.New(CodeSaveBranch, "this workspace has no branch of its own (Config.Branch), so there is no branch a save may push: nothing was committed or sent").WithRetryable(false)
	case strings.HasPrefix(st.Branch, "HEAD ("):
		return res, fault.New(gitws.CodeNoBranch, "the tree is on no branch (its head is detached), so there is no branch to save").WithRetryable(false)
	case st.Branch != e.d.Branch:
		return res, fault.New(CodeSaveBranch, fmt.Sprintf("the tree's head is on the branch %s and this workspace's branch is %s: nothing was committed or sent, and a save pushes the workspace's own branch only", st.Branch, e.d.Branch)).WithRetryable(false)
	}
	left := func(string) bool { return false }
	cp, cerr := g.Checkpoint(ctx, e.root, e.d.Author, reason)
	if cerr != nil {
		res.CheckpointErr = cerr
	} else {
		res.Checkpoint = cp.Hash != ""
		res.LeftOut, res.LeftOutHidden, res.LeftOutTotal = cp.LeftOut, cp.LeftOutHidden, cp.LeftOutTotal
		left = cp.Left
	}
	st, err = g.Status(ctx, e.root)
	if err != nil {
		return res, err
	}
	res.Head, res.Branch = st.Head, st.Branch

	pctx := gitws.WithOperation(ctx, gitws.OperationPush)
	if err := e.remoteReady(pctx); err != nil {
		return res, err
	}
	remote := e.d.Remote.gitws()
	pushed, perr := g.PushToBranch(pctx, e.root, remote, e.d.SaveBranch)
	if perr != nil {
		if head := gitws.RemoteHeadOf(perr); fault.HasCode(perr, gitws.CodePushRejected) && head != "" {
			// where the two stand, from what is here: nothing is fetched
			if div, derr := g.DivergenceFrom(ctx, e.root, head); derr == nil {
				res.Diverged = &div
			}
		}
		return res, perr
	}
	res.Pushed = !pushed.UpToDate
	res.Branch = pushed.Branch
	if e.d.SaveBranch != "" {
		// the branch stays the workspace's own: the save went to the ref its own name says
		res.Branch, res.SaveBranch = st.Branch, pushed.Branch
	}
	res.BranchSaved = cerr == nil
	// what the tree holds now: a process that was running, or another call,
	// may have written since the checkpoint
	if after, serr := g.Status(ctx, e.root); serr == nil {
		for _, f := range after.Files {
			if !left(f.Path) {
				res.ChangedDuring++
			}
		}
	}
	// saved says everything the tree held is on the remote: not while a path
	// was left out, which a host that is lost takes with it, nor while the
	// tree holds what no commit has
	res.Saved = res.BranchSaved && res.LeftOutTotal == 0 && res.ChangedDuring == 0
	return res, cerr
}

// saveTurn waits for the save that is running, if one is, and says that it
// waits; the release it answers lets the next one in.
func (e *Engine) saveTurn(ctx context.Context) (release func(), err error) {
	release = func() { <-e.save }
	select {
	case e.save <- struct{}{}:
		return release, nil
	default:
	}
	e.d.Logger.InfoContext(ctx, "engine: a save waits for the one that is running")
	select {
	case e.save <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, fault.Unavailable("a save is running and this one did not get its turn", ctx.Err())
	}
}

// CodeSaveBranch is a save of a tree whose head is on another branch than
// the workspace's own.
const CodeSaveBranch = "conflict.git_save_branch"

// SaveResult is what a save did.
type SaveResult struct {
	// Branch is the workspace's branch and Head the commit the tree is at
	// after the save's checkpoint: what the remote's branch is at when Saved.
	Branch, Head string
	// SaveBranch is the ref the save went to where the workspace has one
	// (Config.SaveBranch), "" where it went to the workspace's branch. BranchSaved,
	// Pushed and Diverged speak of that ref.
	SaveBranch string
	// Checkpoint says a commit was made, Pushed that something was sent. A
	// tree that is clean and already on the remote is neither, and is Saved.
	Checkpoint, Pushed bool
	// BranchSaved says the remote's branch is at Head and the checkpoint,
	// where one was wanted, was made. Saved says more: that nothing was left
	// out either, so the tree holds nothing the remote lacks. A save with
	// paths left out is BranchSaved and not Saved, and an embedder that is
	// about to lose the host reads LeftOut before it does.
	BranchSaved, Saved bool
	// LeftOut are the protected paths the checkpoint did not carry, at most
	// gitws.MaxNamed; LeftOutHidden how many paths it left out that the owner
	// hides from reading, which are never named; and LeftOutTotal how many in
	// all.
	LeftOut       []gitws.ProtectedChange
	LeftOutHidden int
	LeftOutTotal  int
	// ChangedDuring is how many paths the tree holds that no commit has and
	// that were not left out: written after the checkpoint, by a process still
	// running or another call. The save is not Saved while there are any.
	ChangedDuring int
	// Diverged is where the tree and the remote stand when the remote's
	// branch has commits the tree lacks.
	Diverged *gitws.Divergence
	// CheckpointErr is why the checkpoint could not be made, nil when it
	// was or there was nothing to make.
	CheckpointErr error
}

// SaveNeverTravels are the classes of what a workspace holds that a save
// does not carry, in words an embedder may relay: a new host built from the
// remote lacks them.
func SaveNeverTravels() []string {
	return []string{
		"ignored files: whatever git ignores, such as build output and installed dependencies, which a new host makes again",
		"the snapshots of the tree the workspace keeps for restore_files, which stay on this machine",
		"processes that are running and the output they have written",
		"the record of answered call ids, so a call repeated to a new host is done again, not recognised",
	}
}
