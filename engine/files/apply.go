package files

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// The apply step (docs/design.md §5, "The change set"): the files of one
// change written, deleted and moved together, so that either every
// operation is applied or the tree is as it was. What each path was is held
// before the first operation; a failure puts back every path an operation
// touched, and every directory the change made, and answers the failure.
// The operations come verified: their paths resolved under the tree's rules
// and their versions checked. This step checks one thing again, as it holds
// each path: that the path is still at the version the verification found
// (fileOp.expect), so that a command that wrote it since is not overwritten
// unseen. A create and a move never replace what appeared at their path
// after that: the rename that puts the file in place refuses to replace,
// where the filesystem offers such a rename (renameNoReplace).

// The kinds of a fileOp.
const (
	opWrite  = "write"
	opDelete = "delete"
	opMove   = "move"
)

// absent is the version of a path that does not exist, as a receipt names
// it (state.Absent).
const absent = state.Absent

// fileOp is one operation of a change, verified: a write of content with
// mode at abs, a delete of abs, or a move of abs to to. rel and toRel are
// the paths as a model reads them. expect is the version the verification
// found at abs (a Hash, or absent), "" where it says none; a move's to is
// always expected absent. movedTo, on a delete, says the delete is the
// path a move left, whose file a write of the same change put at movedTo:
// a move whose content changes too, as a patch makes one, which the
// receipt records as a move.
type fileOp struct {
	kind      string
	abs, rel  string
	to, toRel string
	content   []byte
	mode      fs.FileMode
	expect    string
	movedTo   string
}

// held is what a path was before a change touched it: absent, or a file's
// content and mode.
type held struct {
	abs, rel string
	absent   bool
	content  []byte
	mode     fs.FileMode
}

// Disk is what a change does to the filesystem. OSDisk is the real one; a
// test's may fail where it is told to (an embedder's test hands one in
// through Options.Disk).
type Disk interface {
	// Write puts content at abs with mode, atomically, making its parents.
	// The file's content is durable when it answers; the entries it added
	// to directories are made durable by SyncDir, which a change calls once
	// for each directory after its last operation, and so does not pay for
	// twice. Create, Remove and Rename are the same.
	Write(abs string, content []byte, mode fs.FileMode) error
	// Create is Write where nothing is at abs: something there is an error
	// that is fs.ErrExist, and is left as it is.
	Create(abs string, content []byte, mode fs.FileMode) error
	// Remove removes the file at abs; one already gone is no failure.
	Remove(abs string) error
	// Rename moves the file at from to to, making to's parents. Something
	// at to is an error that is fs.ErrExist, and is left as it is.
	Rename(from, to string) error
	// RemoveDir removes the empty directory at abs; one already gone, or a
	// path that is not a directory, is no failure, and is left as it is.
	RemoveDir(abs string) error
	// SyncDir makes the entries of the directory at abs durable.
	SyncDir(abs string) error
}

// OSDisk is the machine's filesystem.
type OSDisk struct {
	// synced, when set, is told of each directory the disk syncs: for a
	// test that counts them.
	synced func(dir string)
}

// sync syncs dir, and says so to synced.
func (d OSDisk) sync(dir string) error {
	if d.synced != nil {
		d.synced(dir)
	}
	return syncDir(dir)
}

func (OSDisk) Write(abs string, content []byte, mode fs.FileMode) error {
	return atomicWrite(abs, content, mode, false, nil)
}

func (OSDisk) Create(abs string, content []byte, mode fs.FileMode) error {
	return atomicWrite(abs, content, mode, true, nil)
}

func (OSDisk) Remove(abs string) error {
	if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (OSDisk) Rename(from, to string) error {
	if err := makeDirs(filepath.Dir(to), nil); err != nil {
		return err
	}
	return renameNoReplace(from, to)
}

func (OSDisk) RemoveDir(abs string) error {
	// rmdir, not remove: a file a command put where the change made a
	// directory is not the change's to remove
	if err := syscall.Rmdir(abs); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return &os.PathError{Op: "rmdir", Path: abs, Err: err}
	}
	return nil
}

func (d OSDisk) SyncDir(abs string) error { return d.sync(abs) }

// applyAll applies ops, verified, under root: every one of them, or, on any
// failure, none. A failure answers the error it met, after every path an
// operation touched is put back as it was (its content and mode, or absent)
// and every directory the change made is removed. A path that could not be
// put back is named in the error.
func applyAll(root string, ops []fileOp, d Disk) error {
	c, err := holdAll(root, ops)
	if err != nil {
		return err
	}
	return c.apply(d)
}

// pending is a change between its hold and its end: what each path was
// before it, in the order the operations name them, the directories it
// will make, and, by path, each version an operation has put there so far
// (an operation that failed counted: it may have written before it failed).
type pending struct {
	root  string
	ops   []fileOp
	was   map[string]held
	order []string
	made  []string
	left  map[string]map[string]bool
}

// holdAll reads what each path of ops is before the change: its content
// and mode, or that it is absent. A path an operation expects at a version
// (fileOp.expect) and finds at another is refused here, before anything is
// written: something outside the change wrote it since it was verified.
func holdAll(root string, ops []fileOp) (*pending, error) {
	c := &pending{root: root, ops: ops, was: map[string]held{}, left: map[string]map[string]bool{}}
	hold := func(abs, rel, expect string) error {
		h, ok := c.was[abs]
		if !ok {
			h = held{abs: abs, rel: rel}
			fi, err := os.Lstat(abs)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				h.absent = true
			case err != nil:
				return fault.Unavailable(fmt.Sprintf("%s could not be looked at", rel), err)
			case !fi.Mode().IsRegular():
				if expect == absent {
					return movedOnto(rel)
				}
				return fault.Internal(fmt.Sprintf("%s is not a regular file, and a change works on files", rel), nil)
			default:
				b, err := os.ReadFile(abs)
				if err != nil {
					return fault.Unavailable(fmt.Sprintf("%s could not be read", rel), err)
				}
				h.content, h.mode = b, fi.Mode().Perm()
			}
			c.was[abs] = h
			c.order = append(c.order, abs)
		}
		switch {
		case expect == "" || expect == h.version():
		case expect == absent:
			return movedOnto(rel)
		default:
			return fault.Conflict("conflict.stale_read", fmt.Sprintf(
				"%s changed while the change was being made (something outside the file tools wrote it); read it again, then make the change against what it holds now", rel)).WithRetryable(false).
				WithDetails(fault.FieldDetail("path", "changed", rel))
		}
		return nil
	}
	// what the change will make: each missing directory a file goes into
	madeSet := map[string]bool{}
	for _, op := range ops {
		var err error
		switch op.kind {
		case opWrite:
			err = hold(op.abs, op.rel, op.expect)
			missingDirs(root, filepath.Dir(op.abs), madeSet)
		case opDelete:
			err = hold(op.abs, op.rel, op.expect)
		case opMove:
			if err = hold(op.abs, op.rel, op.expect); err == nil {
				err = hold(op.to, op.toRel, absent)
			}
			missingDirs(root, filepath.Dir(op.to), madeSet)
		default:
			err = fault.Internal(fmt.Sprintf("a change has an operation of no known kind (%q)", op.kind), nil)
		}
		if err != nil {
			return nil, err
		}
	}
	c.made = make([]string, 0, len(madeSet))
	for dir := range madeSet {
		c.made = append(c.made, dir)
	}
	// deepest first: a directory is removed after what is in it
	sort.Slice(c.made, func(i, j int) bool {
		if len(c.made[i]) != len(c.made[j]) {
			return len(c.made[i]) > len(c.made[j])
		}
		return c.made[i] < c.made[j]
	})
	return c, nil
}

// movedOnto is the refusal of a create or a move onto a path where
// something appeared after the change was verified.
func movedOnto(rel string) error {
	return existsError(rel, fmt.Sprintf(
		"something was put at %s while the change was being made (something outside the file tools wrote it), and a change does not replace what it did not expect; look at %s, then make the change again", rel, rel))
}

// apply makes every operation, then makes their directories durable. On a
// failure it puts back what it did and answers the failure.
func (c *pending) apply(d Disk) error {
	now := c.contents()
	for _, op := range c.ops {
		switch op.kind {
		case opWrite:
			b := op.content
			now[op.abs] = &b
		case opDelete:
			delete(now, op.abs)
		case opMove:
			now[op.to] = now[op.abs]
			delete(now, op.abs)
			c.leave(op.to, versionOf(now[op.to]))
		}
		c.leave(op.abs, versionOf(now[op.abs]))
		var err error
		switch op.kind {
		case opWrite:
			if op.expect == absent {
				err = d.Create(op.abs, op.content, op.mode)
			} else {
				err = d.Write(op.abs, op.content, op.mode)
			}
			if errors.Is(err, fs.ErrExist) {
				err = movedOnto(op.rel)
			}
			err = said(err, "%s could not be written", op.rel)
		case opDelete:
			err = d.Remove(op.abs)
			err = said(err, "%s could not be deleted", op.rel)
		case opMove:
			err = d.Rename(op.abs, op.to)
			if errors.Is(err, fs.ErrExist) {
				err = movedOnto(op.toRel)
			}
			err = said(err, "%s could not be moved to %s", op.rel, op.toRel)
		}
		if err != nil {
			return c.putBack(d, err)
		}
	}
	for _, dir := range dirsOf(c.order, c.made) {
		if err := d.SyncDir(dir); err != nil {
			return c.putBack(d, said(err, "the change could not be made durable"))
		}
	}
	return nil
}

// befores are the paths of the change as a receipt records them before it:
// each path's version, mode and content, and the version the change means
// to leave it at.
func (c *pending) befores() []state.Before {
	out := make([]state.Before, 0, len(c.order))
	intended := c.intended()
	for _, abs := range c.order {
		h := c.was[abs]
		b := state.Before{Path: h.rel, Version: h.version(), Intended: intended[abs]}
		if !h.absent {
			b.Mode, b.Size, b.Content = h.mode, int64(len(h.content)), bytes.NewReader(h.content)
		}
		out = append(out, b)
	}
	return out
}

// afters are the paths of the change as a receipt records them after it:
// each path's version, and where a moved file went.
func (c *pending) afters() []state.After {
	intended := c.intended()
	moved := map[string]string{}
	for _, op := range c.ops {
		switch {
		case op.kind == opMove:
			moved[op.abs] = op.toRel
		case op.kind == opDelete && op.movedTo != "":
			moved[op.abs] = op.movedTo
		}
	}
	out := make([]state.After, 0, len(c.order))
	for _, abs := range c.order {
		out = append(out, state.After{Path: c.was[abs].rel, Version: intended[abs], MovedTo: moved[abs]})
	}
	return out
}

// leave records that an operation may have put version at abs.
func (c *pending) leave(abs, version string) {
	if c.left[abs] == nil {
		c.left[abs] = map[string]bool{}
	}
	c.left[abs][version] = true
}

// contents are the paths' contents before the change, nil where absent.
func (c *pending) contents() map[string]*[]byte {
	now := map[string]*[]byte{}
	for abs, h := range c.was {
		if !h.absent {
			b := h.content
			now[abs] = &b
		}
	}
	return now
}

func versionOf(b *[]byte) string {
	if b == nil {
		return absent
	}
	return Hash(*b)
}

// intended is the version each path is at once every operation is made:
// the operations played over what the paths held before.
func (c *pending) intended() map[string]string {
	now := c.contents()
	for _, op := range c.ops {
		switch op.kind {
		case opWrite:
			b := op.content
			now[op.abs] = &b
		case opDelete:
			delete(now, op.abs)
		case opMove:
			now[op.to] = now[op.abs]
			delete(now, op.abs)
		}
	}
	out := map[string]string{}
	for abs := range c.was {
		out[abs] = versionOf(now[abs])
	}
	return out
}

// version is what a path held, as a receipt names it.
func (h held) version() string {
	if h.absent {
		return absent
	}
	return Hash(h.content)
}

// said is err as the fault a caller reads: a fault as it is, any other
// error as unavailable with the reason given.
func said(err error, format string, a ...any) error {
	if err == nil {
		return nil
	}
	var fe *fault.Error
	if errors.As(err, &fe) {
		return fe
	}
	return fault.Unavailable(fmt.Sprintf(format, a...), err)
}

// putBack puts back each path the change left as it was and removes every
// directory the change made, then answers cause; a path that could not be
// put back is named in the answer.
//
// A path is put back only where it is at a version an operation of the
// change put there: one at its version before needs nothing, and one at
// any other version was written by something else after the change (or the
// change never reached it, as a create that found something in its way),
// so nothing of the change is there, and it is left as it is.
func (c *pending) putBack(d Disk, cause error) error {
	var failed []string
	for i := len(c.order) - 1; i >= 0; i-- {
		h := c.was[c.order[i]]
		if len(c.left[h.abs]) == 0 {
			continue
		}
		now, err := versionAt(h.abs)
		if err != nil {
			failed = append(failed, h.rel)
			continue
		}
		if !c.left[h.abs][now] {
			continue
		}
		if h.absent {
			err = d.Remove(h.abs)
		} else {
			err = d.Write(h.abs, h.content, h.mode)
		}
		if err != nil {
			failed = append(failed, h.rel)
		}
	}
	for _, dir := range c.made {
		if err := d.RemoveDir(dir); err != nil {
			failed = append(failed, relOf(c.root, dir)+"/")
		}
	}
	for _, dir := range dirsOf(c.order, c.made) {
		_ = d.SyncDir(dir) // a put-back that is not durable is still the tree as it was
	}
	return answerPutBack(failed, cause)
}

// putBackAll puts back a change whose check failed: every path of the
// change to what it held before the change, whatever is there now, since
// the check may itself have written, deleted or moved the change's own
// files, and the rule is that the change's files are as they were before
// the call (docs/workspace-1.md §6.3). A path the change left absent that
// the check made a file at is removed; a path whose file the check deleted
// is written again; a path the check made a symbolic link or another
// non-directory at has that removed and its file put back. A path the
// check made a directory at is not put back, and is named: what is in that
// directory is the check's, and the change does not remove it. Each
// directory the change made is removed where it is empty; one the check
// wrote into stays, with what the check wrote, which is not the change's.
// Then it answers cause; a path that could not be put back is named in the
// answer.
func (c *pending) putBackAll(d Disk, cause error) error {
	var failed []string
	for i := len(c.order) - 1; i >= 0; i-- {
		h := c.was[c.order[i]]
		fi, err := os.Lstat(h.abs)
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			if !h.absent {
				err = d.Write(h.abs, h.content, h.mode)
			} else {
				err = nil
			}
		case err != nil:
		case fi.IsDir():
			err = errors.New("a directory is at the path")
		case fi.Mode().IsRegular():
			var now string
			if now, err = versionAt(h.abs); err != nil {
				break
			}
			switch {
			case h.absent:
				err = d.Remove(h.abs)
			case now != h.version() || fi.Mode().Perm() != h.mode:
				err = d.Write(h.abs, h.content, h.mode)
			}
		default:
			// a link or another thing that is not a file: it goes, and the
			// file there before is put back
			if err = d.Remove(h.abs); err == nil && !h.absent {
				err = d.Write(h.abs, h.content, h.mode)
			}
		}
		if err != nil {
			failed = append(failed, h.rel)
		}
	}
	for _, dir := range c.made {
		if err := d.RemoveDir(dir); err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
			failed = append(failed, relOf(c.root, dir)+"/")
		}
	}
	for _, dir := range dirsOf(c.order, c.made) {
		_ = d.SyncDir(dir)
	}
	return answerPutBack(failed, cause)
}

// answerPutBack is cause as the failure of a change that was put back:
// whole, or with the paths in failed named as not put back.
func answerPutBack(failed []string, cause error) error {
	if len(failed) == 0 {
		return putBackWhole(cause)
	}
	sort.Strings(failed)
	tail := fmt.Sprintf("; putting the change back failed too, and these paths are not as they were: %s", strings.Join(failed, ", "))
	e := &fault.Error{Code: fault.CodeUnavailable, Reason: "the change could not be made", Cause: cause}
	var fe *fault.Error
	if errors.As(cause, &fe) {
		c := *fe
		c.Details = append([]fault.Detail{}, fe.Details...)
		e = &c
	}
	e.Reason += tail
	e.Retryable = false
	for _, p := range failed {
		e.Details = append(e.Details, fault.Detail{Field: "path", Code: "not_put_back", Value: p})
	}
	return e
}

// putBackWhole is cause marked as the failure of a change that was put
// back whole (PutBackWhole): nothing of it is left in the tree.
func putBackWhole(cause error) error {
	e := fault.As(cause)
	if e == nil {
		return fault.Unavailable("the change could not be made", cause).WithDetails(putBackDetail)
	}
	return e.WithDetails(putBackDetail)
}

var putBackDetail = fault.Detail{Code: "put_back", Message: "every path of the change was put back as it was"}

// PutBackWhole says err is the failure of a change that was put back
// whole: every path it touched is as it was before, and the same call may
// be sent again.
func PutBackWhole(err error) bool {
	e := fault.As(err)
	if e == nil {
		return false
	}
	for _, d := range e.Details {
		if d.Code == putBackDetail.Code {
			return true
		}
	}
	return false
}

// versionAt is the version of the path at abs as a receipt names it: a
// regular file's Hash, absent, or "" for anything else (a directory, a
// link), which no change of the engine's leaves.
func versionAt(abs string) (string, error) {
	fi, err := os.Lstat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		// a path under something that is not a directory is not there
		return absent, nil
	case err != nil:
		return "", err
	case !fi.Mode().IsRegular():
		return "", nil
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	return Hash(b), nil
}

// missingDirs adds to set each directory from dir up that does not exist,
// stopping at root.
func missingDirs(root, dir string, set map[string]bool) {
	for d := dir; d != root && len(d) > len(root) && !exists(d); d = filepath.Dir(d) {
		set[d] = true
	}
}

// dirsOf is the directories a change's entries are in: each path's and
// each made directory's parent, those that exist, once each.
func dirsOf(paths, made []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range append(append([]string{}, paths...), made...) {
		dir := filepath.Dir(p)
		if seen[dir] || !exists(dir) {
			continue
		}
		seen[dir] = true
		out = append(out, dir)
	}
	sort.Strings(out)
	return out
}

func relOf(root, abs string) string {
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(rel)
}

// makeDirs makes dir with its missing parents, and makes each new one
// durable in the directory it is in with sync; nil syncs nothing, for a
// caller that syncs each directory once itself.
func makeDirs(dir string, sync func(string) error) error {
	var missing []string
	for d := dir; !exists(d); d = filepath.Dir(d) {
		missing = append(missing, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if sync == nil {
		return nil
	}
	for _, d := range missing {
		if err := sync(filepath.Dir(d)); err != nil {
			return err
		}
	}
	return nil
}

// syncDir makes the entries of a directory durable: a file renamed into it,
// or removed from it, survives a crash. A filesystem that cannot sync a
// directory is no failure.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		return nil
	}
	return err
}
