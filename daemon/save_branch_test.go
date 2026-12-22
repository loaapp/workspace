package daemon_test

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/tool"
)

// save_branch (docs/decisions/2026-12-19-decision-save-branch.md): a save is
// not reviewed work. Where the setup names a ref for saves, a save writes that
// ref and never the workspace's branch; only the push of the workspace (git_push)
// writes the branch.

const savesRef = "arbor/save/s_1/api"

func withSaveBranch(m map[string]any) { m["save_branch"] = savesRef }

// remoteRef is where ref is on the bare remote, "" where it is not there.
func remoteRef(t *testing.T, bare, ref string) string {
	t.Helper()
	out, err := exec.Command(enginetest.GitBin(t), "-C", bare, "rev-parse", "--verify", "-q", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// A save with a save branch writes the save branch at the checkpoint and leaves
// the workspace's branch absent from the remote; a later git_push writes the branch.
func TestASaveWithASaveBranchWritesThatRefAndNeverTheWorkspacesBranch(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t, withSaveBranch)
	writeNote(t, s.root, "notes.txt")

	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "the host is stopping", "credential": s.credential()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	local := head(t, s.root)
	assert.Equal(t, local, remoteRef(t, s.bare, "refs/heads/"+savesRef), "the save ref is at the checkpoint")
	assert.Empty(t, remoteRef(t, s.bare, "refs/heads/arbor/s_1/api"), "the workspace's branch was never written by a save")
	assert.Equal(t, true, a.json["saved"])
	assert.Equal(t, true, a.json["branch_saved"], "the ref saves go to was written")
	assert.Equal(t, savesRef, a.json["save_branch"], "and the answer says where it went")
	assert.Equal(t, "arbor/s_1/api", a.json["branch"], "branch is still the workspace's own")
	assert.Equal(t, local, a.json["head"])
	assert.Equal(t, true, a.json["pushed"])

	// an approved push writes the branch, and not the save ref again
	session := r.connect(t)
	out, isErr := calledMeta(t, session, "git_push", nil, map[string]any{tool.MetaCredential: s.credential()})
	require.False(t, isErr, out)
	assert.Equal(t, local, remoteRef(t, s.bare, "refs/heads/arbor/s_1/api"), "git_push writes the branch")
	require.NoError(t, r.stop())
}

// Without a save branch a save is what it was: it pushes the workspace's branch, and
// the answer has no save_branch.
func TestASaveWithNoSaveBranchPushesTheWorkspacesBranchAsBefore(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	writeNote(t, s.root, "notes.txt")
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x", "credential": s.credential()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	assert.Equal(t, head(t, s.root), remoteRef(t, s.bare, "refs/heads/arbor/s_1/api"))
	assert.NotContains(t, a.json, "save_branch")
	require.NoError(t, r.stop())
}

// A save branch that is the branch, or is no name git can be given, is refused
// readably on its field; it is part of the spec's identity.
func TestASaveBranchThatIsTheBranchOrNoNameIsRefused(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	for name, v := range map[string]string{"the branch": "arbor/s_1/api", "an option": "-x", "a space": "a b", "refs/heads prefixed branch": "refs/heads/arbor/s_1/api"} {
		a := r.put(t, s.spec(func(m map[string]any) { m["save_branch"] = v }))
		assert.Equal(t, http.StatusBadRequest, a.status, name+": "+a.text)
		assert.Equal(t, "save_branch", refused(t, a, "req.invalid.params").Details["field"], name)
	}
	not := r.put(t, s.spec(func(m map[string]any) { m["save_branch"] = 7 }))
	assert.Equal(t, "save_branch", refused(t, not, "req.invalid.params").Details["field"])
	ref := r.put(t, s.spec(func(m map[string]any) { m["ref"] = "release"; m["save_branch"] = "release" }))
	assert.Equal(t, "save_branch", refused(t, ref, "req.invalid.params").Details["field"], "nor the ref the branch begins from")

	// part of the identity: the same setup again, with another save branch, differs
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec(withSaveBranch)).status)
	r.until(t, "ready")
	same := r.put(t, s.spec(withSaveBranch))
	assert.Equal(t, http.StatusOK, same.status, same.text)
	other := r.put(t, s.spec(func(m map[string]any) { m["save_branch"] = savesRef + "-2" }))
	assert.Equal(t, http.StatusConflict, other.status, other.text)
	assert.Contains(t, refused(t, other, "conflict.setup_differs").Now, "save_branch")
	assert.NotContains(t, other.text, "-2", "names only, never values")
	none := r.put(t, s.spec())
	assert.Equal(t, http.StatusConflict, none.status, "a spec with none is not one that had one: "+none.text)
	require.NoError(t, r.stop())
}

// A host built again from saved work begins from the save branch where the remote has it,
// from the branch where it has only that, and from the ref where it has neither; status says
// which ref was used and where it was.
func TestARebuildRestoresFromTheSaveBranchFirst(t *testing.T) {
	// the first host saved to the save ref only
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t, withSaveBranch)
	writeNote(t, s.root, "notes.txt")
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x", "credential": s.credential()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	saved := head(t, s.root)
	require.NoError(t, r.stop())

	// a new host over the same remote: refused without the instruction, which names the save branch
	n := newSetupPlace(t, nil, s, "")
	n.clock, n.deps.Clock = s.clock, s.clock
	rn := n.start(t)
	require.Equal(t, http.StatusAccepted, rn.put(t, n.spec(withSaveBranch)).status)
	failed := rn.until(t, "failed")
	assert.Equal(t, "conflict.branch_exists", failed.json["refusal"].(map[string]any)["code"], "a fresh workspace never adopts a save")
	require.Equal(t, http.StatusAccepted, rn.put(t, n.spec(withSaveBranch, opening)).status)
	ready := rn.until(t, "ready")
	assert.Equal(t, "save_branch", ready.json["opened_from"])
	restored, _ := ready.json["restored"].(map[string]any)
	require.NotNil(t, restored, ready.text)
	assert.Equal(t, savesRef, restored["from"])
	assert.Equal(t, saved, restored["at"])
	assert.Equal(t, saved, head(t, n.root), "the tree is at the save")
	ws := workspaceOf(t, rn.connect(t))
	assert.NotNil(t, ws["restored"])
	raw, err := exec.Command("cat", filepath.Join(n.root, "notes.txt")).Output()
	require.NoError(t, err)
	assert.Equal(t, "made up notes.txt\n", string(raw))
	require.NoError(t, rn.stop())
}

func TestARebuildRestoresFromTheBranchWhereThereIsNoSaveAndFromTheRefWhereThereIsNeither(t *testing.T) {
	// the remote has only the branch (an approved push wrote it)
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t, withSaveBranch)
	writeNote(t, s.root, "notes.txt")
	session := r.connect(t)
	out, isErr := calledMeta(t, session, "git_commit", map[string]any{"message": "work"}, nil)
	require.False(t, isErr, out)
	out, isErr = calledMeta(t, session, "git_push", nil, map[string]any{tool.MetaCredential: s.credential()})
	require.False(t, isErr, out)
	pushed := head(t, s.root)
	// a push moves the save ref too; the remote that has only the branch is one whose save ref was removed
	require.Equal(t, pushed, remoteRef(t, s.bare, "refs/heads/"+savesRef))
	enginetest.Git(t, s.bare, "update-ref", "-d", "refs/heads/"+savesRef)
	require.Empty(t, remoteRef(t, s.bare, "refs/heads/"+savesRef))
	require.NoError(t, r.stop())

	n := newSetupPlace(t, nil, s, "")
	n.clock, n.deps.Clock = s.clock, s.clock
	rn := n.start(t)
	require.Equal(t, http.StatusAccepted, rn.put(t, n.spec(withSaveBranch, opening)).status)
	ready := rn.until(t, "ready")
	assert.Equal(t, "remote_branch", ready.json["opened_from"])
	assert.Equal(t, "arbor/s_1/api", ready.json["restored"].(map[string]any)["from"])
	assert.Equal(t, pushed, ready.json["restored"].(map[string]any)["at"])
	require.NoError(t, rn.stop())

	// neither: a different branch and save branch begin at the ref
	f := newSetupPlace(t, nil, s, "")
	f.clock, f.deps.Clock = s.clock, s.clock
	rf := f.start(t)
	require.Equal(t, http.StatusAccepted, rf.put(t, f.spec(opening, func(m map[string]any) { m["branch"] = "arbor/s_2/other"; m["save_branch"] = "arbor/save/s_2/other" })).status)
	fresh := rf.until(t, "ready")
	assert.Equal(t, "ref", fresh.json["opened_from"])
	assert.NotContains(t, fresh.json, "restored")
	require.NoError(t, rf.stop())
}

// A save ref that is the remote's default branch is refused at the clone, with nothing cloned:
// saves are never written there.
func TestASaveBranchThatIsTheRemotesDefaultBranchFailsThePlacement(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec(func(m map[string]any) { m["save_branch"] = "main" })).status)
	failed := r.until(t, "failed")
	refusal := failed.json["refusal"].(map[string]any)
	assert.Equal(t, "req.invalid.params", refusal["code"])
	assert.Equal(t, "save_branch", refusal["details"].(map[string]any)["field"])
	assert.Empty(t, rootEntries(t, s.root), "nothing was cloned")
	require.NoError(t, r.stop())
}

// An approved push also moves the save ref to the pushed commit, so a rebuild never begins from
// a tree older than a push: the save ref is always at least the newest state.
func TestAPushAfterASaveMovesTheSaveRefAndARebuildBeginsAtThePushedCommit(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t, withSaveBranch)
	writeNote(t, s.root, "notes.txt")
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x", "credential": s.credential()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	saved := head(t, s.root)
	require.Equal(t, saved, remoteRef(t, s.bare, "refs/heads/"+savesRef))

	// more work, committed and pushed with the approved tool, and no save after it
	writeNote(t, s.root, "later.txt")
	session := r.connect(t)
	out, isErr := calledMeta(t, session, "git_commit", map[string]any{"message": "later"}, nil)
	require.False(t, isErr, out)
	pushed := head(t, s.root)
	require.NotEqual(t, saved, pushed)
	out, isErr = calledMeta(t, session, "git_push", nil, map[string]any{tool.MetaCredential: s.credential()})
	require.False(t, isErr, out)
	assert.Equal(t, pushed, remoteRef(t, s.bare, "refs/heads/arbor/s_1/api"), "the branch is at the push")
	assert.Equal(t, pushed, remoteRef(t, s.bare, "refs/heads/"+savesRef), "and so is the save ref: a fast-forward")
	assert.Contains(t, out, "save_moved", "the result says so")
	require.NoError(t, r.stop())

	// a new host begins at the pushed commit, from the save ref
	n := newSetupPlace(t, nil, s, "")
	n.clock, n.deps.Clock = s.clock, s.clock
	rn := n.start(t)
	require.Equal(t, http.StatusAccepted, rn.put(t, n.spec(withSaveBranch, opening)).status)
	ready := rn.until(t, "ready")
	assert.Equal(t, "save_branch", ready.json["opened_from"])
	assert.Equal(t, pushed, ready.json["restored"].(map[string]any)["at"])
	assert.Equal(t, pushed, head(t, n.root))
	require.NoError(t, rn.stop())
}

// A save ref that has diverged from what was pushed (a save does not make that happen) is left
// alone: the push still succeeds and its result says the ref was left.
func TestAPushLeavesADivergedSaveRefAloneAndSucceeds(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t, withSaveBranch)
	writeNote(t, s.root, "notes.txt")
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x", "credential": s.credential()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	// somebody else's commit lands on the save ref
	tree := strings.TrimSpace(enginetest.Git(t, s.bare, "rev-parse", "refs/heads/"+savesRef+"^{tree}"))
	other := strings.TrimSpace(enginetest.Git(t, s.bare, "-c", "user.name=x", "-c", "user.email=x@example.invalid", "commit-tree", tree, "-m", "elsewhere"))
	enginetest.Git(t, s.bare, "update-ref", "refs/heads/"+savesRef, other)

	writeNote(t, s.root, "later.txt")
	session := r.connect(t)
	out, isErr := calledMeta(t, session, "git_commit", map[string]any{"message": "later"}, nil)
	require.False(t, isErr, out)
	pushed := head(t, s.root)
	out, isErr = calledMeta(t, session, "git_push", nil, map[string]any{tool.MetaCredential: s.credential()})
	require.False(t, isErr, "the push succeeds: "+out)
	assert.Equal(t, pushed, remoteRef(t, s.bare, "refs/heads/arbor/s_1/api"))
	assert.Equal(t, other, remoteRef(t, s.bare, "refs/heads/"+savesRef), "the save ref was left alone")
	assert.Contains(t, out, "save_left_alone")
	assert.Contains(t, out, "diverged")
	require.NoError(t, r.stop())
}
