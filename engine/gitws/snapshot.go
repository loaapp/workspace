package gitws

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/loaapp/workspace/engine/fault"
)

// Snapshots of a work tree (docs/decisions/snapshots.md): the files as they
// are, tracked and untracked, written onto hidden refs through an index
// that is the snapshots' own and is kept between them. Nothing of the
// repository's is touched: not its index, not a branch, not the head. A
// snapshot costs about what `git status` costs, because the kept index
// knows which files have not changed. The refs are hidden from a branch's
// log and from `git branch` and `git tag`; a person who asks git for every
// ref (`git log --all`) sees them.

// SnapshotRefs is where snapshots are kept, as <SnapshotRefs><branch>/<n>:
// a workspace's own, under its branch, numbered and kept from one, so that
// removing the workspace (RemoveWorkspaceRefs) removes exactly its snapshots.
const SnapshotRefs = "refs/workspace/snapshots/"

// snapshotPrefix is where a workspace's snapshots are: <SnapshotRefs><key>/.
// The key is the workspace's own branch (SnapshotOptions.Branch, what the
// engine was configured with), so it does not move with the tree's head:
// a snapshot id means one thing for the workspace's life. A workspace that
// has no branch of its own (an engine with no Config.Branch) is keyed by the
// branch its tree is on when it is on one, and by the tree's path otherwise;
// such a workspace has no RemoveWorkspaceRefs, and the ids follow the tree's
// head. A branch that is renamed afterwards leaves its snapshots under the
// name they were taken under.
func (g *Git) snapshotPrefix(ctx context.Context, clone, branch string) (string, error) {
	if err := reservedBranch(branch); err != nil {
		return "", err
	}
	if branch == "" {
		res, err := g.raw(ctx, clone, g.env(), nil, "symbolic-ref", "-q", "HEAD")
		if err != nil {
			return "", err
		}
		if ref := strings.TrimSpace(string(res.Stdout)); res.Exit == 0 && strings.HasPrefix(ref, "refs/heads/") {
			branch = strings.TrimPrefix(ref, "refs/heads/")
		} else {
			sum := sha256.Sum256([]byte(clone))
			branch = unnamedTreePrefix + hex.EncodeToString(sum[:8])
		}
	}
	if err := refArg("branch", branch); err != nil {
		return "", err
	}
	return SnapshotRefs + branch + "/", nil
}

// CodeSnapshotNotFound is a snapshot there is not: never taken, or pruned.
const CodeSnapshotNotFound = "not_found.snapshot"

// DefaultSnapshotsKept is how many snapshots of a repository are kept.
const DefaultSnapshotsKept = 50

// Snapshot is one snapshot of a work tree.
type Snapshot struct {
	// ID names it to a caller: s1, s2, and so on, in the order taken.
	ID string
	// Commit is the hidden commit that holds it, and Tree its tree: two
	// snapshots with one tree hold the same files.
	Commit, Tree string
	// Ref is the ref that keeps it, under the workspace's branch.
	Ref string
	// At is when it was taken, by the clock; Why what it was taken for
	// ("the start", "before p3", "after p3", "before a restore").
	At  time.Time
	Why string
	// LeftOut are the paths the snapshot holds nothing of because git
	// cannot add them: a repository inside the tree with no commit, a file
	// no one may read. Said of the snapshot just taken, every time, and
	// never in the record of one read back.
	LeftOut []string `json:",omitempty"`
}

// maxLeftOutTries is how many times a snapshot's add is made again with
// what git could not add left out.
const maxLeftOutTries = 8

// cannotAdd are the paths git said, in an add that failed, that it cannot
// add: a directory that holds a repository with no commit, or a file it
// cannot read. These are git's words (found on git 2.43.0 and 2.56.0) and
// may change with its version: a form not matched is git's own failure.
func cannotAdd(err error) []string {
	e := fault.As(err)
	if e == nil || e.Code != CodeGit {
		return nil
	}
	var out []string
	for _, line := range strings.Split(e.Reason, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "error: '"); i >= 0 {
			if p, ok := strings.CutSuffix(line[i+len("error: '"):], "' does not have a commit checked out"); ok {
				out = append(out, strings.TrimSuffix(p, "/"))
			}
		}
		if i := strings.Index(line, "error: open(\""); i >= 0 {
			if p, ok := strings.CutSuffix(line[i+len("error: open(\""):], "\"): Permission denied"); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

// SnapshotOptions say how a snapshot is taken.
type SnapshotOptions struct {
	// Ignored takes what git ignores too. It costs the first time, in time
	// and in disk: every ignored file's content is written into the
	// repository's objects.
	Ignored bool
	// Keep is how many snapshots of the workspace are kept (0:
	// DefaultSnapshotsKept); older ones' refs are deleted.
	Keep int
	// Branch is the workspace's own branch, which its snapshots are kept
	// under; "" for a workspace that has none (see snapshotPrefix).
	Branch string
}

// snapshotIdentity is who a snapshot's hidden commit is by. Nobody reads it
// in a log: the refs are hidden.
var snapshotIdentity = Identity{Name: "workspace snapshots", Email: "snapshots@workspace.invalid"}

// snapshotIndex is the snapshots' own index for a work tree, under the
// module's home and never in the tree.
func (g *Git) snapshotIndex(clone string) string {
	sum := sha256.Sum256([]byte(clone))
	return filepath.Join(g.o.Home, "snapshots", hex.EncodeToString(sum[:8]), "index")
}

// snapshotEnv is the environment of a git that works on the snapshots'
// index. The first time, the index is a copy of the repository's own, which
// already knows which files are unchanged, so the first snapshot hashes
// almost nothing; the copy keeps the index's time, as a diff's copy does and
// for the same reason. A lock a stopped git left behind is removed: this
// index has one user, and it holds the tree's lock.
func (g *Git) snapshotEnv(ctx context.Context, clone string) ([]string, error) {
	index := g.snapshotIndex(clone)
	if err := os.MkdirAll(filepath.Dir(index), 0o700); err != nil {
		return nil, fault.Unavailable("gitws: the snapshots' directory", err)
	}
	_ = os.Remove(index + ".lock")
	if _, err := os.Stat(index); errors.Is(err, fs.ErrNotExist) {
		out, err := g.run(ctx, clone, "rev-parse", "--git-path", "index")
		if err != nil {
			return nil, err
		}
		real := strings.TrimSpace(out)
		if !filepath.IsAbs(real) {
			real = filepath.Join(clone, real)
		}
		if err := copyIndex(real, index); err != nil {
			return nil, fault.Unavailable("gitws: the snapshots' index", err)
		}
	}
	return append(g.env(), "GIT_INDEX_FILE="+index), nil
}

// copyIndex copies an index file, keeping its time. An index that is not
// there is copied as none: git makes one.
func copyIndex(from, to string) error {
	src, err := os.Open(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(to), ".index-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, src)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chtimes(tmp.Name(), fi.ModTime(), fi.ModTime())
	}
	if err == nil {
		err = os.Rename(tmp.Name(), to)
	}
	return err
}

// Snapshot takes a snapshot of clone's files as they are, saying why. ctx
// bounds it: a snapshot that is stopped leaves nothing behind but objects
// git will collect, and the next one starts clean.
func (g *Git) Snapshot(ctx context.Context, clone, why string, o SnapshotOptions) (Snapshot, error) {
	defer g.lock("snapshots:" + clone)()
	env, err := g.snapshotEnv(ctx, clone)
	if err != nil {
		return Snapshot{}, err
	}
	return g.snapshot(ctx, clone, env, why, o)
}

// snapshot takes one. The snapshots' own index is no root of git's garbage
// collection, so a prune may have taken blobs only it names (a snapshot
// that was stopped after it added the files, and another workspace's prune
// after that); the next add sees the files unchanged and does not write them
// again, and write-tree cannot build the tree. That one failure, and no
// other, is answered by dropping the private index, copying the
// repository's again and taking the snapshot once more, never a third time.
func (g *Git) snapshot(ctx context.Context, clone string, env []string, why string, o SnapshotOptions) (Snapshot, error) {
	s, err := g.snapshotOnce(ctx, clone, env, why, o)
	if err == nil || !fault.HasCode(err, CodeGit) || !strings.Contains(fault.As(err).Reason, "git-write-tree: error building trees") {
		return s, err
	}
	_ = os.Remove(g.snapshotIndex(clone))
	env, err = g.snapshotEnv(ctx, clone)
	if err != nil {
		return Snapshot{}, err
	}
	return g.snapshotOnce(ctx, clone, env, why, o)
}

func (g *Git) snapshotOnce(ctx context.Context, clone string, env []string, why string, o SnapshotOptions) (Snapshot, error) {
	// the objects made below are referred to only at the end: a prune that
	// ran in between would take them
	prefix, err := g.snapshotPrefix(ctx, clone, o.Branch)
	if err != nil {
		return Snapshot{}, err
	}
	ctx, release, err := g.span(ctx, clone)
	if err != nil {
		return Snapshot{}, err
	}
	defer release()
	add := []string{"add", "-A"}
	if o.Ignored {
		add = append(add, "-f")
	}
	// the engine's temporary files left out, and tried again while a file
	// vanishes under it (changing.go). What git cannot add (a repository
	// inside the tree with no commit, a file no one may read) is left out
	// by name, and taken out of the snapshots' index, where an earlier
	// snapshot may have put it, so that the snapshot holds nothing of it;
	// the snapshot says what it left out
	var leftOut []string
	for try := 0; ; try++ {
		args := append(append([]string{}, add...), overTree()...)
		for _, p := range leftOut {
			args = append(args, ":(exclude,literal)"+p)
		}
		err := g.addOver(ctx, clone, env, args...)
		if err == nil {
			break
		}
		var more []string
		for _, p := range cannotAdd(err) {
			if !slices.Contains(leftOut, p) && !slices.Contains(more, p) {
				more = append(more, p)
			}
		}
		if len(more) == 0 || try == maxLeftOutTries {
			return Snapshot{}, err
		}
		leftOut = append(leftOut, more...)
	}
	if len(leftOut) > 0 {
		sort.Strings(leftOut)
		rm := []string{"--literal-pathspecs", "rm", "-r", "-q", "-f", "--cached", "--ignore-unmatch", "--"}
		if _, err := g.runEnv(ctx, clone, env, append(rm, leftOut...)...); err != nil {
			return Snapshot{}, err
		}
	}
	tree, err := g.runEnv(ctx, clone, env, "write-tree")
	if err != nil {
		return Snapshot{}, err
	}
	tree = strings.TrimSpace(tree)
	have, err := g.Snapshots(ctx, clone, o.Branch)
	if err != nil {
		return Snapshot{}, err
	}
	n := 1
	args := []string{"commit-tree", tree}
	if len(have) > 0 {
		n = number(have[0].ID) + 1
		args = append(args, "-p", have[0].Commit)
	}
	if strings.TrimSpace(why) == "" {
		why = "a snapshot"
	}
	res, err := g.raw(ctx, clone, g.identityEnv(snapshotIdentity), []byte(why), args...)
	if err != nil {
		return Snapshot{}, err
	}
	if res.Exit != 0 {
		return Snapshot{}, failed("commit-tree", res)
	}
	s := Snapshot{ID: "s" + strconv.Itoa(n), Commit: strings.TrimSpace(string(res.Stdout)), Tree: tree, At: g.o.Clock.Now().UTC().Truncate(time.Second), Why: why, LeftOut: leftOut, Ref: prefix + strconv.Itoa(n)}
	if _, err := g.run(ctx, clone, "update-ref", s.Ref, s.Commit); err != nil {
		return Snapshot{}, err
	}
	keep := o.Keep
	if keep <= 0 {
		keep = DefaultSnapshotsKept
	}
	for i := keep - 1; i < len(have); i++ {
		// the newest is have[0], and one was just added: have[keep-1] and
		// older are past what is kept
		if _, err := g.run(ctx, clone, "update-ref", "-d", prefix+strconv.Itoa(number(have[i].ID))); err != nil {
			return Snapshot{}, err
		}
	}
	return s, nil
}

func number(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "s"))
	return n
}

// Snapshots are clone's snapshots that are kept, the newest first.
func (g *Git) Snapshots(ctx context.Context, clone, branch string) ([]Snapshot, error) {
	prefix, err := g.snapshotPrefix(ctx, clone, branch)
	if err != nil {
		return nil, err
	}
	out, err := g.run(ctx, clone, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(tree)%00%(committerdate:unix)%00%(subject)%1e", prefix)
	if err != nil {
		return nil, err
	}
	list := []Snapshot{}
	for _, rec := range strings.Split(out, "\x1e") {
		f := strings.Split(strings.TrimLeft(rec, "\n"), "\x00")
		if len(f) < 5 {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(f[0], prefix))
		if err != nil {
			continue // not one of ours: another branch's, deeper in the namespace
		}
		secs, _ := strconv.ParseInt(f[3], 10, 64)
		list = append(list, Snapshot{ID: "s" + strconv.Itoa(n), Commit: f[1], Tree: f[2], At: time.Unix(secs, 0).UTC(), Why: f[4], Ref: f[0]})
	}
	sort.Slice(list, func(i, j int) bool { return number(list[i].ID) > number(list[j].ID) })
	return list, nil
}

// SnapshotOf is the snapshot of that id, or the newest when id is "";
// CodeSnapshotNotFound when there is none.
func (g *Git) SnapshotOf(ctx context.Context, clone, branch, id string) (Snapshot, error) {
	list, err := g.Snapshots(ctx, clone, branch)
	if err != nil {
		return Snapshot{}, err
	}
	if id == "" && len(list) > 0 {
		return list[0], nil
	}
	for _, s := range list {
		if s.ID == id {
			return s, nil
		}
	}
	if id == "" {
		return Snapshot{}, fault.New(CodeSnapshotNotFound, "no snapshot of this repository has been taken")
	}
	oldest := "none are kept"
	if len(list) > 0 {
		oldest = fmt.Sprintf("the snapshots kept are %s to %s", list[len(list)-1].ID, list[0].ID)
	}
	return Snapshot{}, fault.New(CodeSnapshotNotFound, fmt.Sprintf("there is no snapshot %s: it was never taken, or it was pruned (%s)", id, oldest))
}

// Between are the files that differ from one snapshot to another: what
// happened to the tree in between. A file that moved is one removed and one
// added: a caller is told what is at each path now, not what git guesses of
// where its content came from.
func (g *Git) Between(ctx context.Context, clone string, from, to Snapshot) ([]FileStatus, error) {
	if from.Tree == to.Tree {
		return []FileStatus{}, nil
	}
	out, err := g.run(ctx, clone, "diff-tree", "--name-status", "-r", "-z", "--no-renames", from.Commit, to.Commit)
	if err != nil {
		return nil, err
	}
	return nameStatus(out), nil
}

// nameStatus reads git's --name-status -z.
func nameStatus(out string) []FileStatus {
	files := []FileStatus{}
	parts := strings.Split(out, "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		code, path := parts[i], parts[i+1]
		fs := FileStatus{Path: path, State: "modified"}
		switch {
		case code == "A":
			fs.State = "added"
		case code == "D":
			fs.State = "deleted"
		case strings.HasPrefix(code, "R") && i+2 < len(parts):
			fs.State, fs.From, fs.Path = "renamed", path, parts[i+2]
			i++
		}
		files = append(files, fs)
	}
	return files
}

// Restored is what a restore did.
type Restored struct {
	// Before is the snapshot taken of the tree as it was, so that the
	// restore can itself be put back; To the snapshot the tree now holds.
	Before, To Snapshot
	// Files are the files put back or removed, as what happened to each
	// going from the tree as it was to the snapshot.
	Files []FileStatus
	// Hidden is how many files the restore touched that the owner hides from
	// reading; the engine counts them and leaves them out of Files.
	Hidden int
}

// RestoreSnapshot puts clone's files back to a snapshot: files the snapshot
// holds are written back, files made since are removed, and what git
// ignores is left alone (unless snapshots take ignored files). It first
// takes a snapshot of the tree as it is. No ref of the repository's moves
// and its index is not touched: a commit made since stays and shows as a
// difference, and what was staged stays staged.
func (g *Git) RestoreSnapshot(ctx context.Context, clone, id string, o SnapshotOptions) (Restored, error) {
	defer g.lock("snapshots:" + clone)()
	to, err := g.SnapshotOf(ctx, clone, o.Branch, id)
	if err != nil {
		return Restored{}, err
	}
	env, err := g.snapshotEnv(ctx, clone)
	if err != nil {
		return Restored{}, err
	}
	// the tree as it is, which also brings the snapshots' index up to what
	// is on disk: read-tree then knows every file it may have to remove
	before, err := g.snapshot(ctx, clone, env, "before a restore to "+to.ID, o)
	if err != nil {
		return Restored{}, err
	}
	out := Restored{Before: before, To: to}
	if out.Files, err = g.Between(ctx, clone, before, to); err != nil {
		return Restored{}, err
	}
	if before.Tree == to.Tree {
		return out, nil
	}
	if _, err := g.runEnv(ctx, clone, env, "read-tree", "--reset", "-u", to.Commit); err != nil {
		return Restored{}, err
	}
	return out, nil
}
