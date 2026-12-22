package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/state"
)

// The workspace's operations (docs/coding-tools-design.md §2), each a
// method the workspace actor calls from its receive as a recorded call
// (ctx.use('coding').call(op, args)), and a message kind it takes.
const (
	OpRead     = "read"
	OpWrite    = "write"
	OpEdit     = "edit"
	OpList     = "list"
	OpGlob     = "glob"
	OpGrep     = "grep"
	OpStatus   = "status"
	OpDiff     = "diff"
	OpLog      = "log"
	OpCommit   = "commit"
	OpCheckout = "checkout"
	OpPush     = "push"
	OpShell    = "shell"
	OpPatch    = "patch"
	OpOutline  = "outline"
)

// The process operation is OpProcess (process.go).

// The facts the workspace emits on its outbox, one per operation that
// changed or showed something (docs/coding-tools-design.md §4).
const (
	FactOpen       = "coding.open"
	FactRead       = "coding.read"
	FactWrite      = "coding.write"
	FactEdit       = "coding.edit"
	FactCommit     = "coding.commit"
	FactCheckout   = "coding.checkout"
	FactPush       = "coding.push"
	FactCheckpoint = "coding.checkpoint"
	FactClose      = "coding.close"
	FactExec       = "coding.exec"
)

// MaxInlineDiff is the most of a diff a fact or a result carries inline;
// the whole of a longer one is kept in the state, by its digest.
const MaxInlineDiff = 64 << 10

// Reply is what every method of the workspace answers: the result the
// asking agent reads (or the operation's error, which it reads instead),
// the fact the workspace emits, and what its state keeps. An operation's
// refusal is a reply, never a method error: a method fails only when the
// node does (a store down), and then the workspace's step is retried.
type Reply struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ReplyError     `json:"error,omitempty"`
	Fact   *Fact           `json:"fact,omitempty"`
	// Facts are more facts, after Fact: an operation that changed several
	// files (a patch) emits one per file.
	Facts []Fact     `json:"facts,omitempty"`
	State StateDelta `json:"state"`
	// Cost is what the operation cost the tenant, a remote provider's word
	// (workspace.Cost, docs/workspace-protocol.md §5 "Cost"), kept raw so a
	// malformed one never fails the reply; the module on the node sends
	// none.
	Cost json.RawMessage `json:"cost,omitempty"`
}

// ReplyError is an operation's refusal as the asking agent reads it.
type ReplyError struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
	// Details are the refusal's structured parts, for a layer in front to
	// act on without reading the reason: the field at fault, or what an
	// approval is for.
	Details []fault.Detail `json:"details,omitempty"`
}

// Fact is an outbox entry the workspace emits.
type Fact struct {
	Kind string          `json:"kind"`
	Body json.RawMessage `json:"body"`
}

// StateDelta is what the workspace's state takes from a reply: where the
// branch stands, whether the tree is dirty, the content hashes it showed
// (Shown, by path; ClearShown first forgets every one, after a checkout).
type StateDelta struct {
	Repo       string            `json:"repo,omitempty"`
	Local      bool              `json:"local,omitempty"`
	Branch     string            `json:"branch,omitempty"`
	Head       string            `json:"head,omitempty"`
	Dirty      *bool             `json:"dirty,omitempty"`
	Shown      map[string]string `json:"shown,omitempty"`
	ClearShown bool              `json:"clear_shown,omitempty"`
	Checkpoint string            `json:"checkpoint,omitempty"`
	// Processes are the workspace's background processes, for its
	// projection (absent: unchanged).
	Processes []ProcessView `json:"processes,omitempty"`
}

func Refusal(err error) (Reply, error) {
	e := fault.As(err)
	if e == nil {
		return Reply{}, err
	}
	if e.Retryable && (strings.HasPrefix(e.Code, "unavailable") || strings.HasPrefix(e.Code, "internal")) && e.Code != CodeGitUnavailable {
		return Reply{}, err // the node's failure: the step is tried again
	}
	return Reply{Error: &ReplyError{Code: e.Code, Reason: e.Reason, Details: e.Details}}, nil
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

func Yes(b bool) *bool { return &b }

// tree is the workspace's work tree under its policy, its changes made
// under the engine's change lock and kept in its receipts (change.go).
func (e *Engine) tree() (*files.Tree, error) { return e.treeWith(journal{e: e}) }

// treeWith is tree with the journal its changes are made under.
func (e *Engine) treeWith(j files.Journal) (*files.Tree, error) {
	g, err := e.GitOrRefusal()
	if err != nil {
		return nil, err
	}
	p := e.policy
	check := e.d.Check
	if check == nil {
		check = e.checkRunner()
	}
	return files.Open(files.Options{Root: e.root, DenyRead: p.DenyRead, Checks: p.Check, Check: check, Quota: e.d.Quota, Protected: e.d.Protected,
		Journal: j, Disk: e.d.Disk, Verified: e.d.Verified,
		Files:   func(ctx context.Context) ([]string, error) { return g.Files(ctx, e.root) },
		Ignored: func(ctx context.Context) ([]string, error) { return g.Ignored(ctx, e.root) }})
}

// capDiff is d as a fact or a result carries it: at most MaxInlineDiff
// inline, the whole kept in the state past it.
func (e *Engine) capDiff(ctx context.Context, d string) (map[string]any, error) {
	added, removed := diffLines(d)
	out := map[string]any{"diff": d, "added": added, "removed": removed}
	if len(d) <= MaxInlineDiff {
		return out, nil
	}
	out["diff"], out["diff_truncated"] = d[:MaxInlineDiff], true
	ref, err := e.d.State.PutBlob(ctx, []byte(d))
	if err != nil {
		return nil, err
	}
	out["diff_ref"] = ref
	return out, nil
}

// diffLines is a unified diff's lines added and removed (its file headers
// not counted): what a fact says of a change without its content.
func diffLines(d string) (added, removed int) {
	for _, line := range strings.Split(d, "\n") {
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		case strings.HasPrefix(line, "+"):
			added++
		case strings.HasPrefix(line, "-"):
			removed++
		}
	}
	return added, removed
}

func Encode(r Reply, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	return json.Marshal(r)
}

func DecodeArgs(args json.RawMessage, v any) error {
	if len(args) == 0 || string(args) == "null" {
		return nil
	}
	if err := json.Unmarshal(args, v); err != nil {
		return fault.Invalid("the operation's args do not fit it: " + err.Error())
	}
	return nil
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// ---- the file operations ------------------------------------------------------------------------

// ArtifactPrefix names a stored output in read's path (a command's whole
// output, by the handle its result gave).
const ArtifactPrefix = "artifact:"

// readStored shows what the state kept under ref as read shows a file.
func (e *Engine) readStored(ctx context.Context, ref string, a files.ReadArgs) (Reply, error) {
	b, err := e.d.State.GetBlob(ctx, ref)
	if err != nil {
		if fault.HasCode(err, state.CodeBlobNotFound) {
			return Reply{}, fault.New("not_found.artifact", "this workspace keeps no stored output "+ref)
		}
		return Reply{}, err
	}
	r, err := files.ReadBytes(ArtifactPrefix+ref, b, a)
	if err != nil {
		return Reply{}, err
	}
	result := map[string]any{"path": r.Path, "text": r.Text, "lines": r.Lines, "from": r.From, "to": r.To}
	if r.Next > 0 {
		result["next"] = r.Next
	}
	return Reply{Result: mustJSON(result)}, nil
}

func (e *Engine) read(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	if ref, ok := strings.CutPrefix(a.Path, ArtifactPrefix); ok {
		return e.readStored(ctx, ref, files.ReadArgs{Offset: a.Offset, Limit: a.Limit})
	}
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	r, err := t.Read(ctx, files.ReadArgs{Path: a.Path, Offset: a.Offset, Limit: a.Limit})
	if err != nil {
		return Reply{}, err
	}
	result := map[string]any{"path": r.Path, "text": r.Text}
	if !r.Dir {
		result["lines"], result["from"], result["to"] = r.Lines, r.From, r.To
		if r.Next > 0 {
			result["next"] = r.Next
		}
	}
	reply := Reply{Result: mustJSON(result)}
	if r.Hash != "" {
		reply.State.Shown = map[string]string{r.Path: r.Hash}
		reply.Fact = &Fact{Kind: FactRead, Body: mustJSON(map[string]any{"path": r.Path, "hash": r.Hash, "from": r.From, "to": r.To, "lines": r.Lines})}
	}
	return reply, nil
}

func (e *Engine) write(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Shown   string `json:"shown"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	asked, err := askedOf(call, OpWrite, args)
	if err != nil {
		return Reply{}, err
	}
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	r, err := t.Write(ctx, files.WriteArgs{Path: a.Path, Content: a.Content, Shown: a.Shown, Call: call.ID, Asked: asked})
	if rep := (*files.Repeated)(nil); errors.As(err, &rep) {
		// the call made its change already, and nothing is done again
		rel := pathOf(rep.Receipt)
		facts, err := e.repeatFacts(ctx, rep.Receipt, func(path, version string) ([]byte, bool) {
			b := []byte(a.Content)
			return b, files.Hash(b) == version
		})
		if err != nil {
			return Reply{}, err
		}
		reply := Reply{Result: mustJSON(map[string]any{"path": rel, "bytes": len(a.Content), "lines": lineCount(a.Content),
			"text": fmt.Sprintf("wrote %s (%d bytes, %d lines; already written: a repeated call)", rel, len(a.Content), lineCount(a.Content))}),
			State: StateDelta{Dirty: Yes(true), Shown: shownOf(rep.Receipt)}}
		if len(facts) > 0 {
			f := facts[0]
			body := f.diff
			body["path"], body["before"], body["after"], body["created"], body["repeated"] = f.path, f.before, f.after, f.created, true
			if f.content != nil {
				body["bytes"], body["lines"] = len(f.content), lineCount(string(f.content))
			}
			reply.Fact = &Fact{Kind: FactWrite, Body: mustJSON(body)}
		}
		return reply, nil
	}
	if fault.HasCode(err, "conflict.stale_read") {
		// a repeat after a crash (the write landed, its record did not):
		// the file is what this write makes of the content it was shown
		if rel, now, ok := current(t, a.Path); ok && now == files.Hash([]byte(a.Content)) {
			r, err = files.WriteResult{Path: rel, Before: a.Shown, After: now, Bytes: len(a.Content), Lines: lineCount(a.Content),
				Text: fmt.Sprintf("wrote %s (%d bytes, %d lines; already written)", rel, len(a.Content), lineCount(a.Content))}, nil
		}
	}
	if err != nil {
		return Reply{}, err
	}
	body, err := e.capDiff(ctx, r.Diff)
	if err != nil {
		return Reply{}, err
	}
	body["path"], body["before"], body["after"], body["bytes"], body["lines"], body["created"] = r.Path, r.Before, r.After, r.Bytes, r.Lines, r.Created
	return Reply{Result: mustJSON(map[string]any{"path": r.Path, "text": r.Text, "bytes": r.Bytes, "lines": r.Lines}),
		Fact:  &Fact{Kind: FactWrite, Body: mustJSON(body)},
		State: StateDelta{Dirty: Yes(true), Shown: map[string]string{r.Path: r.After}}}, nil
}

// editArgs are edit's arguments: one replacement, or several (edits).
type editArgs struct {
	Path       string `json:"path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
	Edits      []struct {
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	} `json:"edits"`
	Shown string `json:"shown"`
}

// multiEdit applies edit's edits (files.Tree.MultiEdit): one fact with the
// whole diff and each edit's outcome. asked is what the call asked (Asked).
func (e *Engine) multiEdit(ctx context.Context, call Call, asked string, a editArgs) (Reply, error) {
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	items := make([]files.EditItem, len(a.Edits))
	for i, ed := range a.Edits {
		items[i] = files.EditItem{Old: ed.OldString, New: ed.NewString, ReplaceAll: ed.ReplaceAll}
	}
	r, err := t.MultiEdit(ctx, files.MultiEditArgs{Path: a.Path, Edits: items, Shown: a.Shown, Call: call.ID, Asked: asked})
	if rep := (*files.Repeated)(nil); errors.As(err, &rep) {
		return e.repeatedEdit(ctx, t, rep)
	}
	if fault.HasCode(err, "not_found.edit_match") && a.Shown != "" {
		// a repeat after a crash: the file moved off the hash it was shown,
		// and every new string is there; the edits landed
		if rel, now, ok := current(t, a.Path); ok && now != a.Shown {
			if b, rerr := t.Read(ctx, files.ReadArgs{Path: rel}); rerr == nil {
				held := stripNumbers(b.Text)
				all := true
				for _, ed := range a.Edits {
					all = all && strings.Contains(held, ed.NewString)
				}
				if all {
					return Reply{Result: mustJSON(map[string]any{"path": rel, "text": "the edits are applied already (a repeated call): " + rel + " holds every new_string"}),
						State: StateDelta{Dirty: Yes(true), Shown: map[string]string{rel: now}}}, nil
				}
			}
		}
	}
	if err != nil {
		return Reply{}, err
	}
	body, err := e.capDiff(ctx, r.Diff)
	if err != nil {
		return Reply{}, err
	}
	statuses := make([]string, len(r.Edits))
	for i, ed := range r.Edits {
		statuses[i] = ed.Status
	}
	body["path"], body["before"], body["after"], body["replaced"], body["edits"] = r.Path, r.Before, r.After, r.Replaced, statuses
	if r.Drifted {
		body["drifted"] = true
	}
	result := map[string]any{"path": r.Path, "text": r.Text, "replaced": r.Replaced, "applied": r.Applied, "edits": r.Edits}
	return Reply{Result: mustJSON(result), Fact: &Fact{Kind: FactEdit, Body: mustJSON(body)},
		State: StateDelta{Dirty: Yes(true), Shown: map[string]string{r.Path: r.After}}}, nil
}

func (e *Engine) edit(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a editArgs
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	asked, err := askedOf(call, OpEdit, args)
	if err != nil {
		return Reply{}, err
	}
	if len(a.Edits) > 0 {
		if a.OldString != "" || a.NewString != "" {
			return Reply{}, fault.Invalid("give old_string and new_string, or edits, not both", fault.FieldDetail("edits", "conflict", "one form"))
		}
		return e.multiEdit(ctx, call, asked, a)
	}
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	r, err := t.Edit(ctx, files.EditArgs{Path: a.Path, Old: a.OldString, New: a.NewString, ReplaceAll: a.ReplaceAll, Shown: a.Shown, Call: call.ID, Asked: asked})
	if rep := (*files.Repeated)(nil); errors.As(err, &rep) {
		return e.repeatedEdit(ctx, t, rep)
	}
	if fault.HasCode(err, "not_found.edit_match") && a.Shown != "" {
		// a repeat after a crash: the file moved off the hash it was shown,
		// the old string is gone and the new one is there; the edit landed
		if rel, now, ok := current(t, a.Path); ok && now != a.Shown {
			if b, rerr := t.Read(ctx, files.ReadArgs{Path: rel}); rerr == nil && strings.Contains(stripNumbers(b.Text), a.NewString) {
				r, err = files.EditResult{Path: rel, Before: a.Shown, After: now, Replaced: 1, Tier: files.TierExact,
					Text: "the edit is applied already (a repeated call): " + rel + " holds new_string"}, nil
			}
		}
	}
	if err != nil {
		return Reply{}, err
	}
	body, err := e.capDiff(ctx, r.Diff)
	if err != nil {
		return Reply{}, err
	}
	body["path"], body["before"], body["after"], body["replaced"], body["tier"] = r.Path, r.Before, r.After, r.Replaced, r.Tier
	if r.Drifted {
		body["drifted"] = true
	}
	result := map[string]any{"path": r.Path, "text": r.Text, "replaced": r.Replaced}
	return Reply{Result: mustJSON(result), Fact: &Fact{Kind: FactEdit, Body: mustJSON(body)},
		State: StateDelta{Dirty: Yes(true), Shown: map[string]string{r.Path: r.After}}}, nil
}

// patch applies a patch in Codex's grammar (files.Tree.Patch): one
// coding.edit fact per file it changed, every file it wrote shown.
func (e *Engine) patch(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Patch string `json:"patch"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	if strings.TrimSpace(a.Patch) == "" {
		return Reply{}, fault.Invalid("patch is required: the whole patch, from *** Begin Patch to *** End Patch", fault.FieldDetail("patch", "required", "a patch"))
	}
	asked, err := askedOf(call, OpPatch, args)
	if err != nil {
		return Reply{}, err
	}
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	r, err := t.Patch(ctx, files.PatchArgs{Patch: a.Patch, Call: call.ID, Asked: asked})
	if rep := (*files.Repeated)(nil); errors.As(err, &rep) {
		// the call made its change already, and nothing is done again: the
		// answer is the receipt's, its files as they were left
		var b strings.Builder
		b.WriteString("the patch is applied already (a repeated call); it changed:\n")
		for _, f := range rep.Receipt.Files {
			b.WriteString(f.Path + "\n")
		}
		facts, err := e.repeatFacts(ctx, rep.Receipt, nowAt(t))
		if err != nil {
			return Reply{}, err
		}
		reply := Reply{Result: mustJSON(map[string]any{"text": b.String(), "files": len(rep.Receipt.Files)}),
			State: StateDelta{Dirty: Yes(true), Shown: shownOf(rep.Receipt)}}
		for _, f := range facts {
			body := f.diff
			body["path"], body["op"], body["via"], body["repeated"] = f.path, f.op, OpPatch, true
			if f.from != "" {
				body["from"] = f.from
			}
			if f.before != "" {
				body["before"] = f.before
			}
			if f.after != "" {
				body["after"] = f.after
			}
			reply.Facts = append(reply.Facts, Fact{Kind: FactEdit, Body: mustJSON(body)})
		}
		return reply, nil
	}
	if err != nil {
		return Reply{}, err
	}
	return e.patchReply(ctx, call, r)
}

// repeatedEdit is the answer to an edit whose call made its change
// already: nothing is done again, the file is shown as it was left, and the
// fact of the change is said again from its receipt (repeatFacts).
func (e *Engine) repeatedEdit(ctx context.Context, t *files.Tree, rep *files.Repeated) (Reply, error) {
	rel := pathOf(rep.Receipt)
	reply := Reply{Result: mustJSON(map[string]any{"path": rel, "text": "the edit is applied already (a repeated call): " + rel + " is as that call left it"}),
		State: StateDelta{Dirty: Yes(true), Shown: shownOf(rep.Receipt)}}
	facts, err := e.repeatFacts(ctx, rep.Receipt, nowAt(t))
	if err != nil {
		return Reply{}, err
	}
	if len(facts) > 0 {
		f := facts[0]
		body := f.diff
		body["path"], body["before"], body["after"], body["repeated"] = f.path, f.before, f.after, true
		reply.Fact = &Fact{Kind: FactEdit, Body: mustJSON(body)}
	}
	return reply, nil
}

// repeatFile is one file of a change a repeated call made, as its receipt
// records it: where it is now (a move's new path, with from its old), its
// versions before and after as a first answer's fact gives them ("" for
// none), the patch's operation for it, whether the change made it, the
// content it was left with where that can be had, and the diff's fields
// of a fact (capDiff), or diff_unavailable where the diff cannot be had.
type repeatFile struct {
	path, from, before, after, op string
	created                       bool
	content                       []byte
	diff                          map[string]any
}

// repeatFacts are the files of the change a repeated call made, from its
// receipt, for the fact the first answer carried: an embedder whose record
// of the first answer was lost (its node died after the change and before
// its own commit) has the change in its record all the same. Nothing is
// said that cannot be truthfully had now. The diff is made as the first
// answer's was, from the content before where the receipt still keeps it
// and the content after where afterOf can give it at the version the
// receipt says the change left; otherwise the fact carries no diff and says
// so. A moved file is two paths of the receipt and one file here, said at
// its new path with the old as from, as a patch's first answer says it.
func (e *Engine) repeatFacts(ctx context.Context, rec state.Receipt, afterOf func(path, version string) ([]byte, bool)) ([]repeatFile, error) {
	version := func(v string) string {
		if v == state.Absent {
			return ""
		}
		return v
	}
	arrived := map[string]state.ReceiptFile{}
	for _, f := range rec.Files {
		if f.MovedTo != "" {
			for _, g := range rec.Files {
				if g.Path == f.MovedTo {
					arrived[g.Path] = g
				}
			}
		}
	}
	var out []repeatFile
	for _, f := range rec.Files {
		if _, ok := arrived[f.Path]; ok {
			continue // said with the path it came from
		}
		r := repeatFile{path: f.Path, before: version(f.Before), after: version(f.After), op: "M"}
		if f.MovedTo != "" {
			r.path, r.from, r.after, r.op = f.MovedTo, f.Path, version(arrived[f.MovedTo].After), "R"
		}
		switch {
		case r.before == "":
			r.op, r.created = "A", true
		case r.after == "":
			r.op = "D"
		}
		var before, after []byte
		hadBefore, hadAfter := true, true
		if r.before != "" {
			before, hadBefore = e.contentBefore(ctx, rec, f.Path, r.before)
		}
		if r.after != "" {
			if after, hadAfter = afterOf(r.path, r.after); hadAfter {
				r.content = after
			}
		}
		if !hadBefore || !hadAfter {
			r.diff = map[string]any{"diff_unavailable": true}
			out = append(out, r)
			continue
		}
		d, err := e.capDiff(ctx, files.Diff(r.path, before, after))
		if err != nil {
			return nil, err
		}
		r.diff = d
		out = append(out, r)
	}
	return out, nil
}

// contentBefore is what path held before the receipt's change, where the
// receipt still keeps it and it is at the version the receipt says.
func (e *Engine) contentBefore(ctx context.Context, rec state.Receipt, path, version string) ([]byte, bool) {
	if !rec.Kept {
		return nil, false
	}
	rc, err := e.d.State.ReadBefore(ctx, rec.ID, path)
	if err != nil {
		return nil, false
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil || files.Hash(b) != version {
		return nil, false
	}
	return append([]byte{}, b...), true
}

// nowAt gives a file's content as it is now, where it is a regular file
// still at version: the content a change left it with, had truthfully.
func nowAt(t *files.Tree) func(path, version string) ([]byte, bool) {
	return func(path, version string) ([]byte, bool) {
		abs, _, err := t.Resolve(path, false)
		if err != nil {
			return nil, false
		}
		if fi, err := os.Lstat(abs); err != nil || !fi.Mode().IsRegular() || fi.Size() > files.MaxFileBytes {
			return nil, false
		}
		b, err := os.ReadFile(abs)
		if err != nil || files.Hash(b) != version {
			return nil, false
		}
		return append([]byte{}, b...), true
	}
}

// pathOf is a one-file receipt's path.
func pathOf(r state.Receipt) string {
	if len(r.Files) == 0 {
		return ""
	}
	return r.Files[0].Path
}

// shownOf is the version a receipt's change left each path at that it did
// not leave absent, as what the caller is shown.
func shownOf(r state.Receipt) map[string]string {
	out := map[string]string{}
	for _, f := range r.Files {
		if f.After != "" && f.After != state.Absent {
			out[f.Path] = f.After
		}
	}
	return out
}

// patchReply is a patch's reply: Codex's text, a coding.edit fact per file.
func (e *Engine) patchReply(ctx context.Context, call Call, r files.PatchResult) (Reply, error) {
	reply := Reply{State: StateDelta{Dirty: Yes(true), Shown: map[string]string{}}}
	reply.Result = mustJSON(map[string]any{"text": r.Text, "files": len(r.Files)})
	for _, f := range r.Files {
		body, err := e.capDiff(ctx, f.Diff)
		if err != nil {
			return Reply{}, err
		}
		body["path"], body["op"], body["via"] = f.Path, f.Op, OpPatch
		if f.From != "" {
			body["from"] = f.From
		}
		if f.Before != "" {
			body["before"] = f.Before
		}
		if f.After != "" {
			body["after"] = f.After
			reply.State.Shown[f.Path] = f.After
		}
		if len(f.Tiers) > 0 {
			body["tiers"] = f.Tiers
		}
		reply.Facts = append(reply.Facts, Fact{Kind: FactEdit, Body: mustJSON(body)})
	}
	return reply, nil
}

func (e *Engine) list(ctx context.Context, _ Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Path  string `json:"path"`
		Depth int    `json:"depth"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	r, err := t.List(ctx, files.ListArgs{Path: a.Path, Depth: a.Depth})
	if err != nil {
		return Reply{}, err
	}
	return Reply{Result: mustJSON(map[string]any{"text": r.Text, "truncated": r.Truncated})}, nil
}

func (e *Engine) outline(ctx context.Context, _ Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	r, err := t.Outline(ctx, files.OutlineArgs{Path: a.Path})
	if err != nil {
		return Reply{}, err
	}
	return Reply{Result: mustJSON(map[string]any{"text": r.Text, "total": r.Total, "files": r.Files, "truncated": r.Truncated})}, nil
}

func (e *Engine) glob(ctx context.Context, _ Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Limit   int    `json:"limit"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	r, err := t.Glob(ctx, files.GlobArgs{Pattern: a.Pattern, Path: a.Path, Limit: a.Limit})
	if err != nil {
		return Reply{}, err
	}
	return Reply{Result: mustJSON(map[string]any{"text": r.Text, "paths": r.Paths, "total": r.Total, "truncated": r.Truncated})}, nil
}

func (e *Engine) grep(ctx context.Context, _ Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Include string `json:"include"`
		Mode    string `json:"mode"`
		Limit   int    `json:"limit"`
		Offset  int    `json:"offset"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	t, err := e.tree()
	if err != nil {
		return Reply{}, err
	}
	r, err := t.Grep(ctx, files.GrepArgs{Pattern: a.Pattern, Path: a.Path, Include: a.Include, Mode: a.Mode, Limit: a.Limit, Offset: a.Offset})
	if err != nil {
		return Reply{}, err
	}
	result := map[string]any{"text": r.Text, "total": r.Total, "truncated": r.Truncated}
	if r.Next > 0 {
		result["next"] = r.Next
	}
	return Reply{Result: mustJSON(result)}, nil
}

// ---- git ----------------------------------------------------------------------------------------

func (e *Engine) status(ctx context.Context, _ Call, _ json.RawMessage) (Reply, error) {
	g, err := e.GitOrRefusal()
	if err != nil {
		return Reply{}, err
	}
	st, err := g.Status(ctx, e.root)
	if err != nil {
		return Reply{}, err
	}
	// a path the owner hides is counted and never named
	shown, hidden := g.Reveal(st.Files)
	var b strings.Builder
	fmt.Fprintf(&b, "on %s at %s", st.Branch, short(st.Head))
	if !st.Dirty() {
		b.WriteString(", the tree is clean")
	}
	for _, f := range shown {
		fmt.Fprintf(&b, "\n%s %s", f.State, f.Path)
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "\nand %d hidden path(s) that the owner's policy keeps from every tool", hidden)
	}
	return Reply{Result: mustJSON(map[string]any{"text": b.String(), "branch": st.Branch, "head": st.Head, "files": shown, "hidden": hidden, "dirty": st.Dirty()}),
		State: StateDelta{Head: st.Head, Dirty: Yes(st.Dirty())}}, nil
}

func (e *Engine) diff(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Ref  string `json:"ref"`
		Path string `json:"path"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return Reply{}, err
	}
	cmp, err := g.DiffOf(ctx, e.root, a.Ref, a.Path)
	if err != nil {
		return Reply{}, err
	}
	d := cmp.Text
	out, err := e.capDiff(ctx, d)
	if err != nil {
		return Reply{}, err
	}
	text, _ := out["diff"].(string)
	if text == "" {
		text = "no changes"
	} else if out["diff_truncated"] == true {
		text += fmt.Sprintf("\n[the diff is %d bytes; the first %d are shown: narrow it with path]", len(d), MaxInlineDiff)
	}
	if cmp.Hidden > 0 {
		// counted, never named
		out["hidden"] = cmp.Hidden
		if text == "no changes" {
			text = ""
		} else {
			text += "\n"
		}
		text += fmt.Sprintf("[and %d hidden path(s) that the owner's policy keeps from every tool: left out]", cmp.Hidden)
	}
	out["text"] = text
	delete(out, "diff")
	return Reply{Result: mustJSON(out)}, nil
}

func (e *Engine) log(ctx context.Context, _ Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Limit int `json:"limit"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return Reply{}, err
	}
	log, err := g.Log(ctx, e.root, a.Limit)
	if err != nil {
		return Reply{}, err
	}
	var b strings.Builder
	for i, c := range log {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s %s %s (%s)", short(c.Hash), c.At.Format("2006-01-02 15:04"), c.Subject, c.Author)
	}
	return Reply{Result: mustJSON(map[string]any{"text": b.String(), "commits": log})}, nil
}

func (e *Engine) commit(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Message string   `json:"message"`
		Paths   []string `json:"paths"`
		At      string   `json:"at"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return Reply{}, err
	}
	h, changed, err := g.Commit(ctx, e.root, e.d.Author, a.Message, a.Paths)
	if err != nil {
		return Reply{}, err
	}
	if !changed && a.At != "" && h != a.At {
		// a repeat after a crash: the head moved off the one the workspace
		// recorded, by a commit of this message
		if log, lerr := g.Log(ctx, e.root, 1); lerr == nil && len(log) == 1 && log[0].Subject == strings.SplitN(a.Message, "\n", 2)[0] {
			changed = true
		}
	}
	st, err := g.Status(ctx, e.root)
	if err != nil {
		return Reply{}, err
	}
	if !changed {
		return Reply{Result: mustJSON(map[string]any{"text": "nothing to commit: the tree has no changes", "hash": h, "committed": false}),
			State: StateDelta{Head: h, Dirty: Yes(st.Dirty())}}, nil
	}
	branch := e.branch(ctx)
	body := map[string]any{"hash": h, "message": a.Message, "branch": branch}
	if len(a.Paths) > 0 {
		body["paths"] = a.Paths
	}
	return Reply{Result: mustJSON(map[string]any{"text": fmt.Sprintf("committed %s on %s", short(h), branch), "hash": h, "committed": true}),
		Fact: &Fact{Kind: FactCommit, Body: mustJSON(body)}, State: StateDelta{Head: h, Dirty: Yes(st.Dirty())}}, nil
}

// Checkout moves the branch the tree is on to ref (a commit, a branch, a
// tag, a checkpoint) and puts the tree there, as the operation OpCheckout
// does: a dirty tree is committed first as a checkpoint, a tree with a
// protected change in it is refused, the commits the branch moves off are
// kept under a ref, and a snapshot is refused (gitws.Git.Checkout). It is
// done under the change lock, so that no change lands in the middle of it.
func (e *Engine) Checkout(ctx context.Context, ref string) (gitws.CheckoutResult, error) {
	if e.isClosed() {
		return gitws.CheckoutResult{}, errClosed()
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return gitws.CheckoutResult{}, err
	}
	release, err := e.holdChange()
	if err != nil {
		return gitws.CheckoutResult{}, err
	}
	defer release()
	// the branch the tree is on is the workspace's own, as a save requires:
	// otherwise the move would reset another branch, or none, and a
	// checkpoint would be made first; refused before it
	st, err := g.Status(ctx, e.root)
	if err != nil {
		return gitws.CheckoutResult{}, err
	}
	switch {
	case strings.HasPrefix(st.Branch, "HEAD ("):
		return gitws.CheckoutResult{}, fault.New(gitws.CodeNoBranch, "the tree is on no branch (its head is detached), so there is no branch to move: nothing was committed or moved").WithRetryable(false)
	case e.d.Branch != "" && st.Branch != e.d.Branch:
		return gitws.CheckoutResult{}, fault.New(CodeCheckoutBranch, fmt.Sprintf(
			"the tree's head is on the branch %s and this workspace's branch is %s: nothing was committed or moved, and a checkout moves the workspace's own branch only", st.Branch, e.d.Branch)).WithRetryable(false)
	}
	// and no process runs that would write into files the move rewrites
	rows, err := e.d.State.ListProcesses(ctx)
	if err != nil {
		return gitws.CheckoutResult{}, err
	}
	var running []string
	for _, r := range rows {
		if !r.Ended() {
			running = append(running, r.ID)
		}
	}
	if len(running) > 0 {
		return gitws.CheckoutResult{}, fault.Conflict(CodeProcessRunning, fmt.Sprintf(
			"the branch was not moved, because %s still running and would write into the tree as it is", listOf(running))).
			WithRetryable(false).WithDetails(fault.Detail{Code: "running", Message: "the processes running", Value: strings.Join(running, " ")})
	}
	return g.Checkout(ctx, e.root, e.d.Author, ref, "before checkout "+ref)
}

// CodeCheckoutBranch is a checkout of a tree whose head is on another branch
// than the workspace's own.
const CodeCheckoutBranch = "conflict.git_checkout_branch"

func (e *Engine) checkout(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a struct {
		Ref string `json:"ref"`
	}
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	res, err := e.Checkout(ctx, a.Ref)
	if err != nil {
		return Reply{}, err
	}
	branch := e.branch(ctx)
	text := fmt.Sprintf("the tree is at %s on %s", short(res.Head), branch)
	if res.Checkpoint != "" {
		text += fmt.Sprintf("; the dirty tree was committed first as checkpoint %s", short(res.Checkpoint))
	}
	body := map[string]any{"ref": a.Ref, "head": res.Head, "branch": branch}
	if res.Checkpoint != "" {
		body["checkpoint"] = res.Checkpoint
	}
	if res.Saved != "" {
		body["saved"] = res.Saved
	}
	result := map[string]any{"text": text, "head": res.Head}
	if res.Checkpoint != "" {
		result["checkpoint"] = res.Checkpoint
	}
	return Reply{Result: mustJSON(result), Fact: &Fact{Kind: FactCheckout, Body: mustJSON(body)},
		State: StateDelta{Head: res.Head, Dirty: Yes(false), ClearShown: true}}, nil
}

// CodePushRefused is a push the policy does not allow, or one of a
// workspace that was given no branch to push.
const CodePushRefused = "auth.forbidden.coding_push"

func (e *Engine) push(ctx context.Context, call Call, _ json.RawMessage) (Reply, error) {
	g, branch, cred, err := e.pushOf(ctx)
	if err != nil {
		return Reply{}, err
	}
	if e.d.Local {
		h, err := g.Resolve(ctx, e.root, "refs/heads/"+branch)
		if err != nil {
			return Reply{}, err
		}
		text := fmt.Sprintf("a local workspace's branch %s is in your clone already (at %s): push it with your own git", branch, short(h))
		return Reply{Result: mustJSON(map[string]any{"text": text, "branch": branch, "head": h, "local": true})}, nil
	}
	res, err := g.Push(ctx, e.root, branch, cred)
	if err != nil {
		return Reply{}, err
	}
	body := map[string]any{"branch": res.Branch, "head": res.Head}
	return Reply{Result: mustJSON(map[string]any{"text": fmt.Sprintf("pushed %s at %s", res.Branch, short(res.Head)), "branch": res.Branch, "head": res.Head}),
		Fact: &Fact{Kind: FactPush, Body: mustJSON(body)}}, nil
}

// pushOf is what the push operation pushes: the branch, and the credential
// it is pushed with. A local workspace's branch is the one its tree is on,
// and it is given no credential: its push pushes nothing. A policy that
// pushes nothing, and a workspace given no branch, are refused.
func (e *Engine) pushOf(ctx context.Context) (*gitws.Git, string, gitws.Credential, error) {
	g, err := e.GitOrRefusal()
	if err != nil {
		return nil, "", gitws.Credential{}, err
	}
	branch := e.d.Branch
	if e.d.Local {
		if branch == "" {
			branch = e.branch(ctx)
		}
		return g, branch, gitws.Credential{}, nil
	}
	if e.policy.PushOf() == PushNone {
		return nil, "", gitws.Credential{}, fault.New(CodePushRefused, "this workspace's policy sets push to none: its branch is not pushed from here").WithRetryable(false)
	}
	if branch == "" {
		return nil, "", gitws.Credential{}, fault.New(CodePushRefused, "this workspace was given no branch of its own to push: nothing is pushed from here").WithRetryable(false)
	}
	cred, err := e.credential(ctx)
	if err != nil {
		return nil, "", gitws.Credential{}, err
	}
	return g, branch, cred, nil
}

// PushPlan is what the push operation (OpPush) would send (gitws.PushPlan),
// made by the code its guard is, without pushing.
type PushPlan struct {
	gitws.PushPlan
	// Local says the workspace is beside a person's clone, whose push
	// pushes nothing: the plan holds the branch and its head, and nothing
	// is read from a remote.
	Local bool
}

// PushPlan is the plan of the push operation: what it would send, read and
// judged as the push reads and judges it (the remote's refs read from the
// remote now, with the push's credential), so a caller can show a person
// what a push would do and see, once he has answered, that Head has not
// moved. It is refused where the push is (a policy that pushes nothing, no
// branch), and fails where the remote cannot be read; a local workspace's
// plan is Local, as its push pushes nothing.
func (e *Engine) PushPlan(ctx context.Context) (PushPlan, error) {
	if e.isClosed() {
		return PushPlan{}, errClosed()
	}
	g, branch, cred, err := e.pushOf(ctx)
	if err != nil {
		return PushPlan{}, err
	}
	if e.d.Local {
		h, err := g.Resolve(ctx, e.root, "refs/heads/"+branch)
		if err != nil {
			return PushPlan{}, err
		}
		return PushPlan{PushPlan: gitws.PushPlan{Branch: branch, Head: h, Commits: []string{}, Files: []gitws.PlannedFile{}}, Local: true}, nil
	}
	p, err := g.PlanPush(ctx, e.root, branch, cred)
	return PushPlan{PushPlan: p}, err
}

// current is the path's root-relative name and the hash of what it holds
// now; ok false when it cannot be read.
func current(t *files.Tree, path string) (string, string, bool) {
	abs, rel, err := t.Resolve(path, false)
	if err != nil {
		return "", "", false
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return "", "", false
	}
	return rel, files.Hash(b), true
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// stripNumbers is a read's text without its "N: " line prefixes.
func stripNumbers(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if _, rest, ok := strings.Cut(l, ": "); ok && strings.TrimSpace(strings.TrimLeft(l[:strings.Index(l, ": ")], " 0123456789")) == "" {
			lines[i] = rest
		}
	}
	return strings.Join(lines, "\n")
}
