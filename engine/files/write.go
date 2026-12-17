package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// WriteArgs are write's arguments: Shown is the hash this workspace showed
// of the path ("" none). Call is the call's id, "" for none: a call whose id
// made a change already is answered Repeated. Asked is a hash of what the
// call asked (Asked), "" for none: a call whose id made a change that asked
// something else is refused (OtherCall).
type WriteArgs struct {
	Path, Content, Shown string
	Call, Asked          string
	// Executable, when set, says whether the file may be run: true gives
	// it the executable bits, false takes them away. Nil leaves an
	// existing file's mode as it is, and makes a new file one that is not
	// run.
	Executable *bool
	// Check, when set, is run once the write is made and before it is
	// kept: a check that fails puts the write back (Check).
	Check Check
}

// WriteResult is what a write did: Before and After are hashes (Before ""
// for a new file), Diff the unified diff of before to after, uncapped.
type WriteResult struct {
	Path, Text    string
	Before, After string
	Bytes, Lines  int
	Created       bool
	Diff          string
	// Executable says the file may be run, as it is after the write.
	Executable bool
	// Receipt is the change's receipt, zero where the Tree keeps none.
	Receipt Receipt
}

// withExecutable is mode with its executable bits as on says: every bit
// that may read may run, or none may.
func withExecutable(mode fs.FileMode, on bool) fs.FileMode {
	if !on {
		return mode &^ 0o111
	}
	return mode | (mode&0o444)>>2
}

// SetExecutable says whether the file at path may be run, and changes
// nothing else of it: for a caller whose file holds the content it wants
// already. It is held to the rules of a write (inside the root, not a
// protected path), and made under the change lock. It keeps no receipt: it
// changes no content, so no version, and one chmod is whole by itself. It
// answers whether the mode changed.
func (t *Tree) SetExecutable(ctx context.Context, path string, on bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fault.Unavailable("the change was cancelled", err)
	}
	release, err := t.hold()
	if err != nil {
		return false, err
	}
	defer release()
	abs, rel, err := t.Resolve(path, true)
	if err != nil {
		return false, err
	}
	fi, err := os.Stat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return false, t.missing(ctx, path, rel)
	}
	if err != nil {
		return false, fault.Unavailable("the file could not be looked at", err)
	}
	if fi.IsDir() {
		return false, fault.Invalid(fmt.Sprintf("%s is a directory; give the path of a file", rel), fault.FieldDetail("path", "directory", rel))
	}
	want := withExecutable(fi.Mode().Perm(), on)
	if want == fi.Mode().Perm() {
		return false, nil
	}
	if err := os.Chmod(abs, want); err != nil {
		return false, fault.Unavailable("the file's mode could not be changed", err)
	}
	return true, nil
}

// Write creates a file with its parents, or overwrites one this workspace
// was shown in its current state. Content holding an omission placeholder
// is refused. The write is atomic (a temporary file beside it, renamed),
// keeps an existing file's mode and writes line endings as given. It is a
// change of the change set (change.go).
func (t *Tree) Write(ctx context.Context, a WriteArgs) (WriteResult, error) {
	if err := ctx.Err(); err != nil {
		return WriteResult{}, fault.Unavailable("the write was cancelled", err)
	}
	if a.Path == "" {
		return WriteResult{}, fault.Invalid("path is required: the file to write, relative to the workspace's root",
			fault.FieldDetail("path", "required", "a file path"))
	}
	release, err := t.holdFor(ctx, a.Call, a.Asked)
	if err != nil {
		return WriteResult{}, err
	}
	defer release()
	abs, rel, err := t.Resolve(a.Path, true)
	if err != nil {
		return WriteResult{}, err
	}
	if line, text, ok := placeholder(a.Content); ok {
		return WriteResult{}, fault.New("req.invalid.placeholder", fmt.Sprintf(
			"the content's line %d (%q) stands for code left out; write the whole file, every line of it, or use edit to change a part (a line that must be only `...` in Python can be `pass`)",
			line, strings.TrimSpace(text))).WithDetails(fault.FieldDetail("content", "placeholder", fmt.Sprintf("line %d", line)))
	}
	if strings.HasPrefix(a.Content, "gitdir:") {
		return WriteResult{}, protectedError(rel, "its content would make it a gitdir: pointer file (a link to a repository)")
	}
	before, fi, err := t.load(abs, rel)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return WriteResult{}, err
	}
	if exists && fi.IsDir() {
		return WriteResult{}, fault.Invalid(fmt.Sprintf("%s is a directory; give the path of a file", rel),
			fault.FieldDetail("path", "directory", rel))
	}
	mode := fs.FileMode(0o644)
	r := WriteResult{Path: rel, Created: !exists}
	if exists {
		r.Before = Hash(before)
		if err := readFirst(rel, a.Shown, r.Before); err != nil {
			return WriteResult{}, err
		}
		mode = fi.Mode().Perm()
	}
	if a.Executable != nil {
		mode = withExecutable(mode, *a.Executable)
	}
	r.Executable = mode&0o111 != 0
	after := []byte(a.Content)
	if err := t.quota(ctx, int64(len(after))-int64(len(before))); err != nil {
		return WriteResult{}, err
	}
	expect := absent
	if exists {
		expect = r.Before
	}
	if r.Receipt, err = t.change(ctx, a.Call, a.Asked, []fileOp{{kind: opWrite, abs: abs, rel: rel, content: after, mode: mode, expect: expect}}, a.Check); err != nil {
		return WriteResult{}, err
	}
	r.After, r.Bytes, r.Lines = Hash(after), len(after), len(textLines(after))
	if exists {
		r.Diff = Diff(rel, before, after)
	} else {
		r.Diff = Diff(rel, nil, after)
	}
	verb := "overwrote"
	if r.Created {
		verb = "created"
	}
	r.Text = fmt.Sprintf("%s %s: %d bytes, %d lines\n", verb, rel, r.Bytes, r.Lines)
	return r, nil
}

// readFirst is the read-before-write rule for an overwrite: the workspace
// must have been shown the file, in its current state.
func readFirst(rel, shown, current string) error {
	if shown == "" {
		return fault.Conflict("conflict.unread_overwrite", fmt.Sprintf(
			"%s exists and this workspace has not shown it; read it first with read, then write or edit it", rel)).WithRetryable(false)
	}
	if shown != current {
		return fault.Conflict("conflict.stale_read", fmt.Sprintf(
			"%s changed since you read it; read it again, then make the change against what it holds now", rel)).WithRetryable(false)
	}
	return nil
}

// The names of the engine's temporary files beside their targets: a
// write's (.<name><WriteTemporaryInfix><random>) and an edit's syntax
// check's candidate (<CheckTemporaryPrefix><random><ext>). A snapshot, a
// diff of the tree and a commit leave files of these names out, so a
// write in flight never fails one (engine/gitws, changing.go, which names
// the same two; a test of the engine's holds them to each other). Each is
// particular to the engine, so that no person's file is taken for one. A
// temporary file a crash left behind is in no snapshot and is not removed.
const (
	WriteTemporaryInfix  = ".workspace-write-"
	CheckTemporaryPrefix = ".workspace-check-"
)

// atomicWrite writes content to a temporary file in abs's directory (made
// with its parents), syncs it, renames it over abs and syncs the directory
// with sync, so that a crash leaves the old file or the new one. A nil sync
// syncs no directory: the caller syncs each once, after the last entry it
// adds to it (apply). create renames it
// only where nothing is at abs: something there is an error that is
// fs.ErrExist, and is left as it is.
func atomicWrite(abs string, content []byte, mode fs.FileMode, create bool, sync func(string) error) error {
	dir := filepath.Dir(abs)
	if err := makeDirs(dir, sync); err != nil {
		return fault.Unavailable(fmt.Sprintf("the directory %s could not be made", filepath.Base(dir)), err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(abs)+WriteTemporaryInfix+"*")
	if err != nil {
		return fault.Unavailable("the file could not be written", err)
	}
	tmp := f.Name()
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return fault.Unavailable("the file could not be written", err)
	}
	if _, err := f.Write(content); err != nil {
		return fail(err)
	}
	if err := f.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fault.Unavailable("the file could not be written", err)
	}
	rename := os.Rename
	if create {
		rename = renameNoReplace
	}
	if err := rename(tmp, abs); err != nil {
		os.Remove(tmp)
		if errors.Is(err, fs.ErrExist) {
			return err
		}
		return fault.Unavailable("the file could not be written", err)
	}
	if sync == nil {
		return nil
	}
	if err := sync(dir); err != nil {
		return fault.Unavailable("the file was written, and its directory could not be synced, so it may not survive a crash", err)
	}
	return nil
}

// versionFirst is the version rule of a delete or a move: the call names
// the version of the file it was shown, and the file is at it. does is what
// the call does to it ("delete", "move").
func versionFirst(rel, shown, current, does string) error {
	if shown == "" {
		return fault.Conflict("conflict.unread_overwrite", fmt.Sprintf(
			"%s exists and the call names no version of it; read it first with read, then %s it naming the version read returns", rel, does)).WithRetryable(false)
	}
	if shown != current {
		return fault.Conflict("conflict.stale_read", fmt.Sprintf(
			"%s changed since you read it; read it again, then %s it naming the version it is at now", rel, does)).WithRetryable(false)
	}
	return nil
}

// quota refuses a change of delta bytes that would take the work tree past
// Options.Quota (.git counted too: it is on the same disk).
func (t *Tree) quota(ctx context.Context, delta int64) error {
	if t.o.Quota <= 0 || delta <= 0 {
		return nil
	}
	var total int64
	err := filepath.WalkDir(t.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	if err != nil {
		return fault.Unavailable("the work tree's size could not be measured", err)
	}
	if total+delta > t.o.Quota {
		return fault.Conflict("conflict.quota", fmt.Sprintf(
			"the work tree would hold %d bytes, past its quota of %d; remove files you made that are not needed (build output, downloads), or write less",
			total+delta, t.o.Quota)).WithRetryable(false)
	}
	return nil
}

// placeholderText is a comment's text that says code was left out.
var placeholderText = regexp.MustCompile(`^(?:\.\.\.|…)?\s*(?:` +
	`(?:the )?(?:rest|remainder)(?: of)?(?: the)?(?: \w+)? (?:is |remains |stays )?(?:unchanged|the same|as before)` +
	`|(?:the )?rest unchanged` +
	`|(?:existing|previous|original|unchanged|remaining|other) (?:code|lines|content|implementation|methods|functions)(?: (?:here|above|below|unchanged|remains?(?: the same)?|as before))?` +
	`|(?:code|lines|content) (?:unchanged|omitted)(?: for brevity)?` +
	`)\s*(?:\.\.\.|…)?\.?$`)

// placeholder finds the first line of content that is an omission
// placeholder: only an ellipsis (in a comment or alone), or a comment
// saying the rest is unchanged.
func placeholder(content string) (int, string, bool) {
	for i, l := range strings.Split(content, "\n") {
		s := strings.TrimSpace(strings.TrimSuffix(l, "\r"))
		switch s {
		case "...", "…", "// ...", "// …", "# ...", "# …", "/* ... */", "/* … */", "<!-- ... -->", "<!-- … -->", "-- ...", "; ...":
			return i + 1, l, true
		}
		body, ok := commentBody(s)
		if !ok {
			continue
		}
		if placeholderText.MatchString(strings.ToLower(body)) {
			return i + 1, l, true
		}
	}
	return 0, "", false
}

// commentBody is a whole-line comment's text without its markers.
func commentBody(s string) (string, bool) {
	for _, m := range [][2]string{{"//", ""}, {"#", ""}, {"/*", "*/"}, {"<!--", "-->"}, {"--", ""}, {";", ""}} {
		if strings.HasPrefix(s, m[0]) {
			body := strings.TrimPrefix(s, m[0])
			if m[1] != "" {
				body = strings.TrimSuffix(body, m[1])
			}
			return strings.TrimSpace(body), true
		}
	}
	return "", false
}
