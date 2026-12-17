package toolset

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/tool"
)

// The changing tools (docs/workspace-1.md §6.3): each change is made by the
// engine under its change lock and kept as a receipt, whose id the result
// carries; a check is refused (§10a: piece by piece, a server may keep
// receipts and run no check). The tools' own changes (write, edit and
// restore_files) wait for each other in a queue of the tools' own
// (queue.go), so that several sent at once, as a model sends several edits
// in one turn, are made in turn, in the order they arrived, and none is
// refused while the queue has room. The engine verifies the version a call
// is held to under its lock, so the version a call was held to is the
// version it changed. unavailable.busy is also left for a holder of the
// engine's lock from outside the queue: a check, an embedder's own call. A
// command writing the same file at the same moment is not held by either.
//
// A call's id (§3.7) is recorded on the receipt of the change it made, as
// the tool's name and the id, so that an id is one call of one tool, as
// the answers the command tools remember are, and with it a hash of the
// call's arguments (files.Asked), so that an id is one call with its
// arguments. A call sent again, the same id with the same arguments, is
// answered from that receipt before anything is looked at, and nothing is
// done twice; the same id with other arguments is refused, and nothing is
// done (repeatOf).

const (
	// regionBytes is the most of an edit's region one result carries.
	regionBytes = 48 << 10
	// closestLines and closestChars bound the lines a refusal quotes.
	closestLines = 6
	closestChars = 200
	// saidBytes bounds what a refusal says of the edits that did not apply.
	saidBytes = 4 << 10
	// leftPaths is how many paths the server remembers the version its last
	// change left, for `drifted`.
	leftPaths = 100
)

// changes is what the changing tools share: the queue their changes wait
// in, and the version the last change left each of the paths lately
// changed, which mu guards.
type changes struct {
	queue queue

	mu    sync.Mutex
	left  map[string]string
	order []string
}

// leftAt says the version the last change by a tool left path at, when it
// is remembered.
func (c *changes) leftAt(path string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.left[path]
	return v, ok
}

// leave records the version a change left path at.
func (c *changes) leave(path, version string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.left == nil {
		c.left = map[string]string{}
	}
	if i := slices.Index(c.order, path); i >= 0 {
		c.order = slices.Delete(c.order, i, i+1)
	}
	c.order = append(c.order, path)
	c.left[path] = version
	if len(c.order) > leftPaths {
		delete(c.left, c.order[0])
		c.order = c.order[1:]
	}
}

type changedFile struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// changeCall is the id a change is recorded under for the call of the tool
// name whose id is id: "" for a call that gave none.
func changeCall(name, id string) string {
	if id == "" {
		return ""
	}
	return name + "/" + id
}

// repeatOf is the receipt of the change this call made already, when it
// carried an id that made one that is still kept and asked what this call
// asks: the call sent again, to be answered from the receipt. The same id
// with other arguments (asked, the hash of this call's) is another call,
// refused (files.OtherCall, said by otherCall), and nothing is done. It is
// the one rule of every changing tool.
func (s *server) repeatOf(ctx context.Context, name, asked string) (state.Receipt, bool, error) {
	r, ok, err := s.e.MadeBy(ctx, changeCall(name, tool.CallOf(ctx).ID))
	if err != nil || !ok {
		return state.Receipt{}, false, err
	}
	if !files.SameCall(r, asked) {
		return state.Receipt{}, false, &files.OtherCall{Receipt: r}
	}
	return r, true, nil
}

// askedOf is the hash of what the call of the tool name asks: its
// arguments as the handler decoded them (files.Asked), "" for a call that
// gave no id, which no receipt is looked up by.
func askedOf(ctx context.Context, name string, args any) (string, error) {
	if tool.CallOf(ctx).ID == "" {
		return "", nil
	}
	return files.Asked(name, args)
}

// beforeKept is what a result says of a receipt's content before: false
// where it was not kept, nothing where it was.
func beforeKept(kept bool) *bool {
	if kept {
		return nil
	}
	no := false
	return &no
}

// otherCall refuses a call whose id was used for another call: an id names
// one call with its arguments, and the same id with other arguments is not
// the call sent again (§3.7).
func otherCall(name string, r state.Receipt) *tool.Refusal {
	reason := fmt.Sprintf("this call's id (`_meta`, %s) was used for another call: an earlier %s with other arguments; an id names one call with its arguments", tool.MetaCall, name)
	if r.Asked == "" {
		reason = fmt.Sprintf("this call's id (`_meta`, %s) was used for an earlier %s, made before this server kept a call's arguments, so this call cannot be told to be that one", tool.MetaCall, name)
	}
	return &tool.Refusal{Code: contract.CodeParams, Reason: reason,
		Now:   "nothing was changed; receipt " + r.ID + " holds the change the id's first call made",
		Next:  "send this " + name + " with an id of its own, or with none",
		Retry: tool.RetryNo, Details: map[string]any{"field": "_meta." + tool.MetaCall}}
}

// keptSize says a bound on content in the unit that says it exactly.
func keptSize(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// kept is what the descriptions of the changing tools (write, edit, patch,
// change) say of what a change keeps and of the queue, in sentences the four
// share: only what a model needs before it calls. What it needs at a refusal
// (that one refused unavailable.busy changed nothing and is sent again, how
// many calls may wait and how long one waits; that a check is not run here,
// and to run the command after) is said by that refusal (enqueue, the
// engine's busy row, noCheck), and `check`'s own description says the rest
// of a check (checkSaid). A call sent again with its id (§3.7) is not said:
// the id is put in `_meta` by a client, not by a model, as shell's
// description does not say it of a command.
func (s *server) kept() string {
	reverts := "no tool here reads or reverts one"
	if s.revert != "" {
		reverts = "no tool here reads one; " + s.revert + " reverts one"
	}
	return fmt.Sprintf("`receipt` names what the change kept of the files before it (`before_kept` false: past %s, not kept); %s. "+
		"Calls sent together are made in the order received.", keptSize(s.e.Receipts().Bytes), reverts)
}

// noCheck refuses a check: this server runs none with a change yet.
func (s *server) noCheck(name string) *tool.Refusal {
	next := "call " + name + " again without check"
	if s.lists(contract.ToolShell) {
		next += ", then run the command with shell"
	} else {
		next += "; this workspace lists no tool that runs a command"
	}
	return &tool.Refusal{Code: contract.CodeNoCheck, Reason: "this workspace does not run a check with a change",
		Now: "nothing was changed; workspace reports checks false", Next: next, Retry: tool.RetryNo, Details: map[string]any{"field": "check"}}
}

// tooLarge refuses text past the bound one call carries.
func tooLarge(field string, size int, next string) *tool.Refusal {
	return &tool.Refusal{Code: contract.CodeTooLarge, Reason: fmt.Sprintf("%s is %d bytes, and one call carries at most %d", field, size, contract.TextBytes),
		Now: "nothing was changed", Next: next, Retry: tool.RetryNo, Details: map[string]any{"field": field}}
}

// notAtVersion refuses a call held to a version the file is not at.
func notAtVersion(name, path, named, current string) *tool.Refusal {
	ref := &tool.Refusal{Code: contract.CodeVersion, Reason: fmt.Sprintf("%s is not at version %s", path, named),
		Now: path + " is at version " + current, Next: fmt.Sprintf("read %s, then call %s with the version read returns", path, name),
		Retry: tool.RetryNo, Details: map[string]any{"field": "version"}}
	if current == contract.Absent {
		ref.Now = "nothing is at " + path + "; its version is " + contract.Absent
		ref.Next = "call write without a version to create it, or find the file you meant"
	}
	return ref
}

func lineCount(content string) int {
	n := strings.Count(content, "\n")
	if content != "" && !strings.HasSuffix(content, "\n") {
		n++
	}
	return n
}

// ---- write --------------------------------------------------------------------------------------

type writeResult struct {
	Path    string        `json:"path"`
	Version string        `json:"version"`
	Files   []changedFile `json:"files"`
	Bytes   int           `json:"bytes"`
	Lines   int           `json:"lines"`
	// Executable says the file may be run, as it is now.
	Executable bool `json:"executable"`
	// Receipt is the id of the change's receipt, "" where the call changed
	// no content; BeforeKept is false where what the file held before was
	// not kept, nil otherwise.
	Receipt    string `json:"receipt,omitempty"`
	BeforeKept *bool  `json:"before_kept,omitempty"`
	// Check is what the check the call carried came to, where it ran and
	// passed.
	Check *checkResult `json:"check,omitempty"`
}

// notOffered says, at the front of an argument's own description, that it
// is listed and not offered here: a model reads an argument's description
// where it does not read a result's (the MCP standard, rule 1.4a).
// The argument stays so that the refusal a caller meets is the contract's
// (docs/workspace-1.md §10a). What the argument would do is not said, nor
// what its fields are: the list has a budget (§5), and a model needs here
// only that it is refused.
func notOffered(def tool.Def, argument string) {
	props, _ := def.Input["properties"].(map[string]any)
	arg, _ := props[argument].(map[string]any)
	if arg == nil {
		return
	}
	arg["description"] = "(Not offered here: a call that sends it is refused.)"
	undescribed(arg)
}

// undescribed takes the descriptions off an object argument's fields, where
// the argument's own description says what they are.
func undescribed(arg map[string]any) {
	fields, _ := arg["properties"].(map[string]any)
	for _, f := range fields {
		if f, ok := f.(map[string]any); ok {
			delete(f, "description")
		}
	}
}

// checkSaid is `check` as each changing tool lists it (§6.3): where no check
// is run, not offered (notOffered); where one is, said in full once, on
// change, and shortly on write, edit and patch, which name change's for the
// rest. What a failed check does is in both: it is what a model about to
// send one must know. edit adds what is its own: with a check, its edits
// land all or none.
func (s *server) checkSaid(def tool.Def) {
	if !s.checks {
		notOffered(def, "check")
		return
	}
	props, _ := def.Input["properties"].(map[string]any)
	arg, _ := props["check"].(map[string]any)
	if arg == nil {
		return
	}
	undescribed(arg)
	switch def.Name {
	case contract.ToolChange:
		arg["description"] = fmt.Sprintf("`{command, timeout?}`: a command, as shell takes it, run against the tree once the change is made, for at most `timeout` seconds (default and most %d); what it starts ends with it. "+
			"Exit non-zero and the change is put back and the call refused, `%s`, with the command's output; what the command itself wrote stays. "+
			"Passed, the result's `check` gives its `process`, `exit` and `output`. Other changes wait while it runs.",
			checkSeconds(s.cmd.bound), contract.CodeCheckFailed)
	case contract.ToolEdit:
		arg["description"] = "A command run once the change is made: exit non-zero and the change is put back and the call refused, as change's `check` says. With it, the edits land all or none."
	default:
		arg["description"] = "A command run once the change is made: exit non-zero and the change is put back and the call refused, as change's `check` says."
	}
}

// checkSeconds is the longest a check may run: the call bound less two
// seconds, since the change's lock is held while it runs (§6.3).
func checkSeconds(bound time.Duration) int {
	return max(1, seconds(bound)-2)
}

func (s *server) writeTool() tool.Tool {
	def := contract.Write()
	s.checkSaid(def)
	def.Description = fmt.Sprintf("Creates a file, with its parent directories, or overwrites one. Send the whole content, at most %d KiB: "+
		"a line standing for text left out (`...`, `// rest unchanged`) is refused. To change part of a file use edit. "+
		"To overwrite a file that exists, give its `version`: a file at another version is refused. Content the file already holds succeeds and changes nothing, whatever `version` was given. "+
		"There is no chmod: give `executable`. It is not part of the version, so the same content with it changes the mode alone. "+
		"The result gives the file's version before and after (`%s` before, for a file that was created). ", contract.TextBytes>>10, contract.Absent) + s.kept()
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Version string `json:"version"`
		// Executable is nil when the caller did not say.
		Executable *bool     `json:"executable"`
		Check      *checkArg `json:"check"`
	}) (*writeResult, error) {
		if a.Check != nil && !s.checks {
			return nil, s.noCheck(def.Name)
		}
		asked, err := askedOf(ctx, def.Name, a)
		if err != nil {
			return nil, err
		}
		if len(a.Content) > contract.TextBytes {
			return nil, tooLarge("content", len(a.Content), "write a first part of the file, then add the rest with edit")
		}
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		if a.Path == "" {
			_, err := t.Write(ctx, files.WriteArgs{}) // the engine's own words for a missing path
			return nil, err
		}
		_, rel, err := t.Resolve(a.Path, true)
		if err != nil {
			return nil, err
		}
		release, err := s.enqueue(ctx, def.Name)
		if err != nil {
			return nil, err
		}
		defer release()
		// a call sent again is answered from its receipt before anything is
		// looked at: the file may have changed since, and nothing is done twice
		made, ok, err := s.repeatOf(ctx, def.Name, asked)
		if err != nil {
			return nil, err
		}
		if ok {
			return repeatedWrite(ctx, made, a.Content, a.Executable)
		}
		// a look before the change, for the refusals it can say well; the
		// engine holds the write to what it was shown again, under its lock
		st, err := t.Stat(ctx, a.Path)
		if err != nil {
			return nil, err
		}
		shown := ""
		switch {
		case st.Exists && !st.Dir:
			current := contract.VersionOfHash(st.Hash)
			switch {
			case files.Hash([]byte(a.Content)) == st.Hash && a.Check != nil && a.Executable != nil && *a.Executable != st.Executable:
				// the mode changes: a change, made with its check as any is
				shown = st.Hash
			case files.Hash([]byte(a.Content)) == st.Hash:
				// the file holds this content already. It may hold it because
				// this call's change was made since the look up above, by
				// another way in to the same engine: then the call is the
				// repeat, and is answered as one
				if made, ok, err := s.repeatOf(ctx, def.Name, asked); err != nil || ok {
					if err != nil {
						return nil, err
					}
					return repeatedWrite(ctx, made, a.Content, a.Executable)
				}
				// otherwise a call sent twice is not refused the second time
				// (§3.3)
				s.changes.leave(st.Path, current)
				out := &writeResult{Path: st.Path, Version: current, Files: []changedFile{{Path: st.Path, Before: current, After: current}},
					Bytes: len(a.Content), Lines: lineCount(a.Content), Executable: st.Executable}
				if a.Check != nil {
					// the call asks that the file hold this and be checked: it
					// holds it, so the check is run, and nothing is put back
					if out.Check, err = s.checkAlone(ctx, def.Name, a.Check, st.Path); err != nil {
						return nil, err
					}
					return out, nil
				}
				// its mode is still the caller's to say: a script written
				// without `executable` is made one by the same call again
				executable := st.Executable
				if a.Executable != nil {
					if _, err := t.SetExecutable(ctx, a.Path, *a.Executable); err != nil {
						return nil, err
					}
					executable = *a.Executable
				}
				return &writeResult{Path: st.Path, Version: current, Files: []changedFile{{Path: st.Path, Before: current, After: current}},
					Bytes: len(a.Content), Lines: lineCount(a.Content), Executable: executable}, nil
			case a.Version == "":
				return nil, &tool.Refusal{Code: contract.CodeVersionRequired,
					Reason: st.Path + " exists, and write overwrites a file only when given the version it is at",
					Now:    st.Path + " is at version " + current,
					Next:   fmt.Sprintf("read %s to see what it holds, then call write with version %s; or change part of it with edit", st.Path, current),
					Retry:  tool.RetryNo, Details: map[string]any{"field": "version"}}
			case a.Version != current:
				return nil, notAtVersion(def.Name, st.Path, a.Version, current)
			}
			shown = st.Hash
		case !st.Exists && a.Version != "" && a.Version != contract.Absent:
			return nil, notAtVersion(def.Name, st.Path, a.Version, contract.Absent)
		}
		chk, err := s.checkOf(ctx, def.Name, a.Check)
		if err != nil {
			return nil, err
		}
		defer chk.end()
		if s.looked != nil {
			s.looked(def.Name)
		}
		r, err := t.Write(ctx, files.WriteArgs{Path: a.Path, Content: a.Content, Shown: shown, Executable: a.Executable,
			Call: changeCall(def.Name, tool.CallOf(ctx).ID), Asked: asked, Check: chk.files()})
		if rep := (*files.Repeated)(nil); errors.As(err, &rep) {
			// the same call, made by another way in since the look above
			return repeatedWrite(ctx, rep.Receipt, a.Content, a.Executable)
		}
		if fault.HasCode(err, "conflict.stale_read") {
			// something outside the tools changed it between the look and the write
			if now, serr := t.Stat(ctx, a.Path); serr == nil && now.Exists {
				return nil, notAtVersion(def.Name, now.Path, a.Version, contract.VersionOfHash(now.Hash))
			}
		}
		if err != nil {
			return nil, s.changeFailed(ctx, def.Name, chk, err, []string{rel})
		}
		out := &writeResult{Path: r.Path, Version: contract.VersionOfHash(r.After), Bytes: r.Bytes, Lines: r.Lines, Executable: r.Executable,
			Receipt: r.Receipt.ID}
		if out.Check, err = s.passed(ctx, chk); err != nil {
			return nil, err
		}
		if r.Receipt.ID != "" {
			out.BeforeKept = beforeKept(r.Receipt.Kept)
		}
		before := contract.Absent
		if !r.Created {
			before = contract.VersionOfHash(r.Before)
		}
		out.Files = []changedFile{{Path: r.Path, Before: before, After: out.Version}}
		s.changes.leave(r.Path, out.Version)
		return out, nil
	})}
}

// repeatedWrite answers a write sent again whose id made its change
// already (repeatOf): the first call's answer, from the change's receipt
// and the call's own content, which is the content that change wrote, since
// the call is the same. Nothing is done again, and nothing is looked at:
// the file may have changed since.
func repeatedWrite(ctx context.Context, r state.Receipt, content string, executable *bool) (*writeResult, error) {
	if len(r.Files) != 1 {
		return nil, fault.Internal(fmt.Sprintf("the receipt %s of a write holds %d files", r.ID, len(r.Files)), nil)
	}
	f := r.Files[0]
	after := contract.VersionOfHash(f.After)
	// the mode the write left: the one said, or the file's own before it,
	// or, for a file it created, not one that is run
	runs := f.Before != state.Absent && f.Mode&0o111 != 0
	if executable != nil {
		runs = *executable
	}
	tool.CallOf(ctx).Repeat()
	return &writeResult{Path: f.Path, Version: after, Files: []changedFile{{Path: f.Path, Before: contract.VersionOfHash(f.Before), After: after}},
		Bytes: len(content), Lines: lineCount(content), Executable: runs, Receipt: r.ID, BeforeKept: beforeKept(r.Kept)}, nil
}

// ---- edit ---------------------------------------------------------------------------------------

type editOutcome struct {
	Status string `json:"status"`
	Line   int    `json:"line,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type editResult struct {
	Path    string        `json:"path"`
	Version string        `json:"version"`
	Files   []changedFile `json:"files"`
	// Edits and Region are left out of the answer to a call sent again,
	// which the receipt answers and does not hold.
	Edits  []editOutcome `json:"edits,omitempty"`
	Region *string       `json:"region,omitempty"`
	// Drifted is nil where the server does not know: the caller named a
	// version, or the server does not remember changing the path, or the
	// call was sent again.
	Drifted    *bool        `json:"drifted,omitempty"`
	Receipt    string       `json:"receipt,omitempty"`
	BeforeKept *bool        `json:"before_kept,omitempty"`
	Check      *checkResult `json:"check,omitempty"`
}

func (s *server) editTool() tool.Tool {
	def := contract.Edit()
	s.checkSaid(def)
	def.Description = fmt.Sprintf("Replaces text in a file: each of `edits` is {old, new}, and `old` must occur once, or set `replace_all`. "+
		"It is matched exactly, then ignoring trailing whitespace on each line, then with typographic quotes, dashes and non-breaking spaces made plain. "+
		"An `old` found twice or not at all is refused, with the lines it is at or the closest. "+
		"With several edits, each is located in the file as it was before the call, those that match are applied, and `edits` says what became of each; "+
		"when none applies nothing is changed. "+
		"The result gives the file's version before and after, and `region`, the changed lines as read numbers them with %d lines either side, at most %d. "+
		"`drifted` true: something other than write, edit, patch and change changed the file since one of them last did; false: nothing did; left out when you named a version or this server has not changed the file lately. ",
		contract.RegionContext, contract.RegionLines) + s.kept()
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Path  string `json:"path"`
		Edits []struct {
			Old        string `json:"old"`
			New        string `json:"new"`
			ReplaceAll bool   `json:"replace_all"`
		} `json:"edits"`
		Version string    `json:"version"`
		Check   *checkArg `json:"check"`
	}) (*editResult, error) {
		if a.Check != nil && !s.checks {
			return nil, s.noCheck(def.Name)
		}
		asked, err := askedOf(ctx, def.Name, a)
		if err != nil {
			return nil, err
		}
		items, size := make([]files.EditItem, len(a.Edits)), 0
		for i, e := range a.Edits {
			switch {
			case e.Old == "":
				return nil, badArgument(def.Name, fmt.Sprintf("edits[%d].old", i), fmt.Sprintf("edit %d's old is empty", i+1),
					"give the text to replace, exactly as the file holds it; to create a file call write")
			case e.Old == e.New:
				return nil, badArgument(def.Name, fmt.Sprintf("edits[%d].new", i), fmt.Sprintf("edit %d's old and new are the same, so it changes nothing", i+1),
					"give in new the text that replaces old")
			}
			items[i] = files.EditItem{Old: e.Old, New: e.New, ReplaceAll: e.ReplaceAll}
			size += len(e.Old) + len(e.New)
		}
		if size > contract.TextBytes {
			return nil, tooLarge("edits", size, "send fewer or smaller edits in one call")
		}
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		rel := ""
		if a.Path != "" {
			if _, rel, err = t.Resolve(a.Path, true); err != nil {
				return nil, err
			}
		}
		// the old string that occurs once is the evidence the caller knows the
		// file (§3.3): the edit is made against the file as it is, and a
		// caller that names a version is held to it, by a look first for the
		// refusal it can say well, and by the engine under its lock
		release, err := s.enqueue(ctx, def.Name)
		if err != nil {
			return nil, err
		}
		defer release()
		// a call sent again is answered from its receipt, as a write's is
		if a.Path != "" {
			r, ok, err := s.repeatOf(ctx, def.Name, asked)
			if err != nil {
				return nil, err
			}
			if ok {
				return repeatedEdit(ctx, r)
			}
		}
		shown, require := "-", ""
		if a.Path != "" {
			st, err := t.Stat(ctx, a.Path)
			if err != nil {
				return nil, err
			}
			if st.Exists && !st.Dir {
				current := contract.VersionOfHash(st.Hash)
				if a.Version != "" && a.Version != current {
					return nil, notAtVersion(def.Name, st.Path, a.Version, current)
				}
				if a.Version != "" {
					require = st.Hash
				}
				shown = st.Hash
			}
		}
		chk, err := s.checkOf(ctx, def.Name, a.Check)
		if err != nil {
			return nil, err
		}
		defer chk.end()
		r, err := t.MultiEdit(ctx, files.MultiEditArgs{Path: a.Path, Edits: items, Shown: shown, Require: require,
			Call: changeCall(def.Name, tool.CallOf(ctx).ID), Asked: asked, Check: chk.files()})
		if rep := (*files.Repeated)(nil); errors.As(err, &rep) {
			return repeatedEdit(ctx, rep.Receipt)
		}
		if none := (*files.NoEditApplied)(nil); errors.As(err, &none) {
			return nil, noEdit(none.Edits, none.Checked)
		}
		if fault.HasCode(err, "conflict.stale_read") && a.Version != "" {
			// something changed it between the look and the lock
			if now, serr := t.Stat(ctx, a.Path); serr == nil {
				current := contract.Absent
				if now.Exists {
					current = contract.VersionOfHash(now.Hash)
				}
				return nil, notAtVersion(def.Name, now.Path, a.Version, current)
			}
		}
		if err != nil {
			return nil, s.changeFailed(ctx, def.Name, chk, err, []string{rel})
		}
		// drifted is of the file as the engine found it under the lock
		var drifted *bool
		if left, ok := s.changes.leftAt(r.Path); ok && a.Version == "" {
			d := left != contract.VersionOfHash(r.Before)
			drifted = &d
		}
		region := bounded(r.Region)
		out := &editResult{Path: r.Path, Version: contract.VersionOfHash(r.After), Region: &region, Drifted: drifted, Edits: make([]editOutcome, len(r.Edits)),
			Receipt: r.Receipt.ID}
		if r.Receipt.ID != "" {
			out.BeforeKept = beforeKept(r.Receipt.Kept)
		}
		if out.Check, err = s.passed(ctx, chk); err != nil {
			return nil, err
		}
		out.Files = []changedFile{{Path: r.Path, Before: contract.VersionOfHash(r.Before), After: out.Version}}
		for i, e := range r.Edits {
			out.Edits[i] = editOutcome{Status: e.Status, Line: e.Line}
			if e.Status != files.EditApplied {
				out.Edits[i].Reason = said(e)
			}
		}
		s.changes.leave(r.Path, out.Version)
		return out, nil
	})}
}

// repeatedEdit answers an edit sent again whose id made its change
// already (repeatOf), from the change's receipt: the file, its versions
// before and after, the receipt. What the receipt does not hold (each
// edit's outcome, the region, drifted) is left out, not made up. Nothing is
// done again, and nothing is looked at.
func repeatedEdit(ctx context.Context, r state.Receipt) (*editResult, error) {
	if len(r.Files) != 1 {
		return nil, fault.Internal(fmt.Sprintf("the receipt %s of an edit holds %d files", r.ID, len(r.Files)), nil)
	}
	f := r.Files[0]
	tool.CallOf(ctx).Repeat()
	after := contract.VersionOfHash(f.After)
	return &editResult{Path: f.Path, Version: after, Files: []changedFile{{Path: f.Path, Before: contract.VersionOfHash(f.Before), After: after}},
		Receipt: r.ID, BeforeKept: beforeKept(r.Kept)}, nil
}

// noEdit refuses an edit none of whose edits applied, or, with a check
// (checked), one any of whose edits did not: with a check the edits land
// all or none. One edit that occurs more than once is the contract's own
// code for that; anything else is that nothing matched, with every edit's
// reason.
func noEdit(edits []files.EditOutcome, checked bool) *tool.Refusal {
	ref := &tool.Refusal{Code: contract.CodeNoEditMatch, Retry: tool.RetryNo, Details: map[string]any{"field": "edits"}}
	missed := 0
	for _, e := range edits {
		if e.Status != files.EditApplied {
			missed++
		}
	}
	if checked && missed < len(edits) {
		parts := []string{}
		for _, e := range edits {
			if e.Status != files.EditApplied {
				parts = append(parts, fmt.Sprintf("edit %d: %s", e.Index, said(e)))
			}
		}
		ref.Reason = fmt.Sprintf("%d of the %d edits did not apply, and with a check the edits land all or none, so the file is unchanged and the check did not run", missed, len(edits))
		ref.Now = cut(strings.Join(parts, "; "), saidBytes)
		ref.Next = "read the file, then send the edits again with each old copied from what it holds"
		return ref
	}
	if len(edits) == 1 {
		e := edits[0]
		ref.Now = "the file is unchanged"
		switch {
		case e.Status == files.EditAmbiguous:
			ref.Code = contract.CodeEditAmbiguous
			ref.Reason = fmt.Sprintf("old occurs %d times in the file, and an edit replaces one occurrence", len(e.Lines))
			ref.Now = "old starts at lines " + joinInts(e.Lines) + matchedHow(e.Tier) + "; the file is unchanged"
			ref.Next = "send an old with more of the lines around it, so that it occurs once, or set replace_all to replace every occurrence"
		default:
			ref.Reason = "old was not found in the file: it must match exactly, including whitespace and indentation, without the `N: ` prefixes read shows"
			ref.Now = cut(nowOf(e)+"; the file is unchanged", saidBytes)
			ref.Next = "copy old from the closest lines, or read the file and copy it from there"
			if e.Miss == nil || len(e.Miss.Closest) == 0 {
				ref.Next = "read the file, then send an old copied from what it holds"
			}
		}
		return ref
	}
	parts := make([]string, len(edits))
	for i, e := range edits {
		parts[i] = fmt.Sprintf("edit %d: %s", e.Index, said(e))
	}
	ref.Reason = fmt.Sprintf("none of the %d edits applied, and the file is unchanged", len(edits))
	ref.Now = cut(strings.Join(parts, "; "), saidBytes)
	ref.Next = "read the file, then send the edits again with each old copied from what it holds"
	return ref
}

// said is why one edit was not applied, in one line.
func said(e files.EditOutcome) string {
	switch e.Status {
	case files.EditNoMatch:
		return "old was not found; " + nowOf(e)
	case files.EditAmbiguous:
		return fmt.Sprintf("old occurs %d times, starting at lines %s%s; add lines around it so that it occurs once, or set replace_all",
			len(e.Lines), joinInts(e.Lines), matchedHow(e.Tier))
	default:
		// the engine's words, which name the arguments as its own operation does
		return oneLine(strings.NewReplacer("old_string", "old", "new_string", "new").Replace(e.Reason))
	}
}

// nowOf says what the file holds where an old string was looked for: the
// closest lines, each quoted so that its whitespace is exact, and whether
// the new string is there already.
func nowOf(e files.EditOutcome) string {
	m := e.Miss
	if m == nil {
		return "no line of it is in the file"
	}
	var b strings.Builder
	if len(m.Closest) == 0 {
		b.WriteString("no line of it is in the file")
	} else {
		b.WriteString("the closest lines are ")
		for i, l := range m.Closest {
			if i == closestLines {
				b.WriteString(" …")
				break
			}
			if i > 0 {
				b.WriteString(" | ")
			}
			fmt.Fprintf(&b, "%d: %s", m.First+i, strconv.Quote(cut(l, closestChars)))
		}
	}
	if m.Present {
		b.WriteString("; new is already in the file")
		if m.PresentLine > 0 {
			fmt.Fprintf(&b, " at line %d", m.PresentLine)
		}
		b.WriteString(", so the edit may already be applied")
	}
	return b.String()
}

func matchedHow(tier string) string {
	switch tier {
	case files.TierTrailingWhitespace:
		return " (matched ignoring trailing whitespace)"
	case files.TierNormalized:
		return " (matched with quotes, dashes and spaces made plain)"
	}
	return ""
}

func joinInts(ns []int) string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = strconv.Itoa(n)
	}
	return strings.Join(out, ", ")
}

// cut is s held to max bytes, on a rune's boundary, with a mark when it was
// longer.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max] + " …"
}

// bounded is an edit's region held to what one result carries: whole lines,
// and a last line saying it was cut.
func bounded(region string) string {
	if len(region) <= regionBytes {
		return region
	}
	i := strings.LastIndex(region[:regionBytes], "\n")
	return region[:i+1] + "[the region is cut here; read the file to see the rest]\n"
}
