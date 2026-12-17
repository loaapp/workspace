package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// The patch (docs/coding-tools-design.md §2.10): Codex's apply_patch
// grammar (docs/research/coding-tools-2026-11-09/codex-gemini-amp-cursor.md
// §1.2), the format GPT models are trained on, applied to the work tree under
// the same path rules as write and edit:
//
//	*** Begin Patch
//	*** Add File: <path>         then + lines: the new file
//	*** Delete File: <path>
//	*** Update File: <path>      then, optionally, *** Move to: <path>
//	@@ [anchor line]             then ' ', '-', '+' lines; *** End of File
//	*** End Patch
//
// No line numbers: a chunk's context and removed lines locate it, after the
// anchor line when the @@ names one, matched exact, then ignoring trailing
// whitespace, then ignoring leading and trailing whitespace (Codex's
// seek_sequence tiers), never by edit distance. Every hunk is verified (and
// every check run) before anything is written: all resolve or nothing
// changes.

// The hunks' kinds (PatchHunk.Op).
const (
	PatchAdd    = "add"
	PatchDelete = "delete"
	PatchUpdate = "update"
)

// TierTrimmed is the patch's third tier: leading and trailing whitespace
// ignored per line.
const TierTrimmed = "trimmed"

// The patch's codes.
const (
	CodePatchInvalid      = "req.invalid.patch"
	CodePatchVerification = "req.invalid.patch_verification"
)

const (
	beginPatch = "*** Begin Patch"
	endPatch   = "*** End Patch"
	addFile    = "*** Add File: "
	deleteFile = "*** Delete File: "
	updateFile = "*** Update File: "
	moveTo     = "*** Move to: "
	endOfFile  = "*** End of File"
)

// PatchLine is one line of a chunk: Kind ' ' (context), '-' (removed) or
// '+' (added), and its text.
type PatchLine struct {
	Kind byte
	Text string
}

// PatchChunk is one @@ section of an update: the patch's line it starts on,
// its anchor (the @@ line's text, "" for none), its lines, and whether it
// is anchored at the end of the file.
type PatchChunk struct {
	Line   int
	Anchor string
	Lines  []PatchLine
	EOF    bool
}

// Old is the chunk's lines as the file holds them now: context and removed.
func (c PatchChunk) Old() []string { return c.side('-') }

// New is the chunk's lines as the file will hold them: context and added.
func (c PatchChunk) New() []string { return c.side('+') }

func (c PatchChunk) side(k byte) []string {
	out := []string{}
	for _, l := range c.Lines {
		if l.Kind == ' ' || l.Kind == k {
			out = append(out, l.Text)
		}
	}
	return out
}

// PatchHunk is one file of a patch: its kind, the path it names, the
// patch's line of its header, an add's whole content, an update's move (and
// the line of its *** Move to:) and chunks.
type PatchHunk struct {
	Op       string
	Path     string
	Line     int
	Add      string
	MoveTo   string
	MoveLine int
	Chunks   []PatchChunk
}

// PatchArgs are patch's arguments: the patch text.
type PatchArgs struct {
	Patch string
	// Call and Asked are the call's id and what it asked, and Check the
	// check the patch carries, as a write's (WriteArgs).
	Call, Asked string
	Check       Check
}

// PatchFile is one file a patch changed: A, M, D or R (a move, its
// content changed or not); its path (a move's destination) and From (a
// move's source); the hashes before (A: "") and
// after (D: ""); the diff; the tier each chunk matched at.
type PatchFile struct {
	Op     string   `json:"op"`
	Path   string   `json:"path"`
	From   string   `json:"from,omitempty"`
	Before string   `json:"before,omitempty"`
	After  string   `json:"after,omitempty"`
	Diff   string   `json:"diff,omitempty"`
	Tiers  []string `json:"tiers,omitempty"`
}

// PatchResult is what a patch did: Codex's success text and each file.
type PatchResult struct {
	Text  string      `json:"text"`
	Files []PatchFile `json:"files"`
	// Receipt is the change's receipt, zero where the Tree keeps none.
	Receipt Receipt `json:"-"`
}

func patchInvalid(line int, why string) error {
	reason := why
	if line > 0 {
		reason = fmt.Sprintf("Invalid patch hunk on line %d: %s", line, why)
	}
	return fault.New(CodePatchInvalid, reason+". The patch is *** Begin Patch, then for each file *** Add File: <path> with + lines, "+
		"*** Delete File: <path>, or *** Update File: <path> (optionally *** Move to: <path>) with @@ sections of ' ', '-' and '+' lines, then *** End Patch").
		WithDetails(fault.FieldDetail("patch", "grammar", why))
}

// ParsePatch reads a patch in Codex's grammar: its hunks in order. Blank
// lines around it, a final newline's absence and a blank line inside a
// chunk (an empty context line) are tolerated; anything else outside the
// grammar is req.invalid.patch naming its line.
func ParsePatch(text string) ([]PatchHunk, error) {
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	first, last := 0, len(raw)-1
	for first <= last && strings.TrimSpace(raw[first]) == "" {
		first++
	}
	for last >= first && strings.TrimSpace(raw[last]) == "" {
		last--
	}
	if first > last || strings.TrimSpace(raw[first]) != beginPatch {
		return nil, patchInvalid(0, "The first line of the patch must be '*** Begin Patch'")
	}
	if strings.TrimSpace(raw[last]) != endPatch {
		return nil, patchInvalid(0, "The last line of the patch must be '*** End Patch'")
	}
	var hunks []PatchHunk
	seen := map[string]int{}
	name := func(n int, line, prefix string) (string, error) {
		p := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if p == "" {
			return "", patchInvalid(n, fmt.Sprintf("%q names no path", strings.TrimSpace(prefix)))
		}
		return p, nil
	}
	named := func(n int, p string) error {
		k := path.Clean(filepath.ToSlash(p))
		if first, ok := seen[k]; ok {
			return patchInvalid(n, fmt.Sprintf("%s is named by two hunks (first on line %d); give each file one hunk", p, first))
		}
		seen[k] = n
		return nil
	}
	i := first + 1
	for i < last {
		n, line := i+1, raw[i]
		switch {
		case strings.HasPrefix(line, addFile):
			p, err := name(n, line, addFile)
			if err != nil {
				return nil, err
			}
			if err := named(n, p); err != nil {
				return nil, err
			}
			h := PatchHunk{Op: PatchAdd, Path: p, Line: n}
			var b strings.Builder
			i++
			added := 0
			for i < last && !strings.HasPrefix(raw[i], "*** ") {
				l := raw[i]
				switch {
				case strings.HasPrefix(l, "+"):
					b.WriteString(l[1:] + "\n")
				case l == "":
					b.WriteString("\n")
				default:
					return nil, patchInvalid(i+1, fmt.Sprintf("a line of an added file starts with +, not %q", l))
				}
				added++
				i++
			}
			if added == 0 {
				return nil, patchInvalid(n, "an added file has at least one + line")
			}
			h.Add = strings.TrimRight(b.String(), "\n") + "\n"
			hunks = append(hunks, h)
		case strings.HasPrefix(line, deleteFile):
			p, err := name(n, line, deleteFile)
			if err != nil {
				return nil, err
			}
			if err := named(n, p); err != nil {
				return nil, err
			}
			hunks = append(hunks, PatchHunk{Op: PatchDelete, Path: p, Line: n})
			i++
		case strings.HasPrefix(line, updateFile):
			p, err := name(n, line, updateFile)
			if err != nil {
				return nil, err
			}
			if err := named(n, p); err != nil {
				return nil, err
			}
			h := PatchHunk{Op: PatchUpdate, Path: p, Line: n}
			i++
			if i < last && strings.HasPrefix(raw[i], moveTo) {
				if h.MoveTo, err = name(i+1, raw[i], moveTo); err != nil {
					return nil, err
				}
				h.MoveLine = i + 1
				i++
			}
			var cur *PatchChunk
			flush := func() {
				if cur == nil {
					return
				}
				// bare blank lines at a chunk's end are the gap before the next header
				for len(cur.Lines) > 0 && cur.Lines[len(cur.Lines)-1] == (PatchLine{Kind: ' ', Text: "\x00blank"}) {
					cur.Lines = cur.Lines[:len(cur.Lines)-1]
				}
				for j, l := range cur.Lines {
					if l.Text == "\x00blank" {
						cur.Lines[j].Text = ""
					}
				}
				h.Chunks = append(h.Chunks, *cur)
				cur = nil
			}
			for i < last {
				l := raw[i]
				if strings.HasPrefix(l, "*** ") && strings.TrimSpace(l) != endOfFile {
					break
				}
				switch {
				case strings.TrimSpace(l) == endOfFile:
					if cur == nil {
						return nil, patchInvalid(i+1, "*** End of File follows a chunk's lines")
					}
					cur.EOF = true
					flush()
				case l == "@@" || strings.HasPrefix(l, "@@ "):
					flush()
					cur = &PatchChunk{Line: i + 1, Anchor: strings.TrimSpace(strings.TrimPrefix(l, "@@"))}
				case l == "":
					if cur == nil {
						cur = &PatchChunk{Line: i + 1}
					}
					cur.Lines = append(cur.Lines, PatchLine{Kind: ' ', Text: "\x00blank"})
				case l[0] == ' ' || l[0] == '+' || l[0] == '-':
					if cur == nil {
						cur = &PatchChunk{Line: i + 1}
					}
					cur.Lines = append(cur.Lines, PatchLine{Kind: l[0], Text: l[1:]})
				default:
					return nil, patchInvalid(i+1, fmt.Sprintf("a chunk's line starts with ' ', '-' or '+' (or is @@), not %q", l))
				}
				i++
			}
			flush()
			kept := h.Chunks[:0]
			for _, c := range h.Chunks {
				if len(c.Lines) > 0 || c.Anchor != "" {
					kept = append(kept, c)
				}
			}
			h.Chunks = kept
			if len(h.Chunks) == 0 && h.MoveTo == "" {
				return nil, patchInvalid(n, fmt.Sprintf("the update of %s changes nothing: give @@ sections of ' ', '-' and '+' lines", p))
			}
			if h.MoveTo != "" {
				if err := named(h.MoveLine, h.MoveTo); err != nil {
					return nil, err
				}
			}
			hunks = append(hunks, h)
		case strings.TrimSpace(line) == "":
			i++
		default:
			return nil, patchInvalid(n, fmt.Sprintf("%q is not a file's header ('*** Add File: ', '*** Delete File: ' or '*** Update File: ')", line))
		}
	}
	if len(hunks) == 0 {
		return nil, patchInvalid(0, "the patch names no file")
	}
	return hunks, nil
}

// planned is one file's change, verified and ready to write.
type planned struct {
	file    PatchFile
	abs     string
	fromAbs string
	after   []byte
	mode    fs.FileMode
	delta   int64
}

// patchMiss is a hunk that did not resolve against the file: the error the
// model reads, and whether the hunk's change looks applied already.
type patchMiss struct {
	err     error
	applied bool
}

func verificationFailed(format string, a ...any) *fault.Error {
	return fault.New(CodePatchVerification, "apply_patch verification failed: "+fmt.Sprintf(format, a...)+"; nothing was changed").
		WithRetryable(false)
}

var appliedDetail = fault.Detail{Code: "applied", Message: "every file the patch names holds what it would make"}

// LooksApplied says err refuses a patch that looks applied already: every
// file it names holds what it would make, as after a call sent twice.
func LooksApplied(err error) bool {
	e := fault.As(err)
	if e == nil || e.Code != CodePatchVerification {
		return false
	}
	for _, d := range e.Details {
		if d.Code == appliedDetail.Code {
			return true
		}
	}
	return false
}

// Patch applies a patch in Codex's grammar: every hunk verified first (its
// paths under the rules write and edit apply, its chunks located, the
// checks run on each candidate), then every file written, deleted and moved
// in one step that puts back what it did on a failure. A patch lands whole
// or not at all. A patch that does not apply because it looks applied
// already (a call sent twice) is refused, saying so.
func (t *Tree) Patch(ctx context.Context, a PatchArgs) (PatchResult, error) {
	if err := ctx.Err(); err != nil {
		return PatchResult{}, fault.Unavailable("the patch was cancelled", err)
	}
	hunks, err := ParsePatch(a.Patch)
	if err != nil {
		return PatchResult{}, err
	}
	release, err := t.holdFor(ctx, a.Call, a.Asked)
	if err != nil {
		return PatchResult{}, err
	}
	defer release()
	var plans []planned
	var misses []patchMiss
	// the files the hunks resolve to: two names for one file are one file
	// named twice
	named := map[string]int{}
	twice := func(abs, rel string, line int) error {
		k := abs
		if t.fold {
			k = strings.ToLower(k)
		}
		if first, ok := named[k]; ok {
			return patchInvalid(line, fmt.Sprintf("%s is named by two hunks (first on line %d); give each file one hunk", rel, first))
		}
		named[k] = line
		return nil
	}
	for _, h := range hunks {
		p, miss, err := t.plan(ctx, h)
		if err != nil {
			return PatchResult{}, err
		}
		if miss != nil {
			misses = append(misses, *miss)
			continue
		}
		if p.fromAbs != "" {
			if err := twice(p.fromAbs, p.file.From, h.Line); err != nil {
				return PatchResult{}, err
			}
			if err := twice(p.abs, p.file.Path, h.MoveLine); err != nil {
				return PatchResult{}, err
			}
		} else if err := twice(p.abs, p.file.Path, h.Line); err != nil {
			return PatchResult{}, err
		}
		plans = append(plans, p)
	}
	if len(misses) > 0 {
		// a repeat is told by what the patch made: a delete of a missing
		// file alone is no evidence
		all, evidence := true, false
		for _, m := range misses {
			all = all && m.applied
		}
		for _, h := range hunks {
			evidence = evidence || h.Op != PatchDelete
		}
		if all && evidence && t.appliedAlready(hunks) {
			return PatchResult{}, verificationFailed("the patch looks applied already: every file it names holds what it would make " +
				"(a call sent twice does this). Read the files to see that they are as you want them; if they are, send no patch").WithDetails(appliedDetail)
		}
		return PatchResult{}, misses[0].err
	}
	var delta int64
	for _, p := range plans {
		delta += p.delta
	}
	if err := t.quota(ctx, delta); err != nil {
		return PatchResult{}, err
	}
	for _, p := range plans {
		if p.file.Op == "D" {
			continue
		}
		if _, err := t.check(ctx, p.abs, p.file.Path, p.after, p.file.Diff); err != nil {
			return PatchResult{}, err
		}
	}
	var ops []fileOp
	for _, p := range plans {
		if p.file.Op == "D" {
			ops = append(ops, fileOp{kind: opDelete, abs: p.abs, rel: p.file.Path, expect: p.file.Before})
			continue
		}
		// an add, and a move's destination, is expected absent; an update
		// at the version it was planned against
		expect := p.file.Before
		if p.file.Op == "A" || p.fromAbs != "" {
			expect = absent
		}
		ops = append(ops, fileOp{kind: opWrite, abs: p.abs, rel: p.file.Path, content: p.after, mode: p.mode, expect: expect})
		if p.fromAbs != "" {
			ops = append(ops, fileOp{kind: opDelete, abs: p.fromAbs, rel: p.file.From, expect: p.file.Before, movedTo: p.file.Path})
		}
	}
	rc, err := t.change(ctx, a.Call, a.Asked, ops, a.Check)
	if err != nil {
		return PatchResult{}, err
	}
	out := PatchResult{Files: []PatchFile{}, Receipt: rc}
	var b strings.Builder
	b.WriteString("Success. Updated the following files:\n")
	for _, p := range plans {
		out.Files = append(out.Files, p.file)
		fmt.Fprintf(&b, "%s %s\n", p.file.Op, p.file.Path)
	}
	out.Text = b.String()
	return out, nil
}

// plan verifies one hunk: its change ready to write, or the miss (a hunk
// that does not resolve against the file); err is a refusal of its paths.
func (t *Tree) plan(ctx context.Context, h PatchHunk) (planned, *patchMiss, error) {
	abs, rel, err := t.Resolve(h.Path, true)
	if err != nil {
		return planned{}, nil, err
	}
	before, fi, err := t.load(abs, rel)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return planned{}, nil, err
	}
	if exists && fi.IsDir() {
		return planned{}, nil, fault.Invalid(fmt.Sprintf("%s is a directory; a patch names files", rel), fault.FieldDetail("patch", "directory", rel))
	}
	switch h.Op {
	case PatchAdd:
		if exists {
			return planned{}, &patchMiss{err: verificationFailed("%s exists already (the hunk on line %d adds it); change it with *** Update File: %s", rel, h.Line, rel),
				applied: string(before) == h.Add}, nil
		}
		if err := placeholderIn(h.Add, h.Line+1); err != nil {
			return planned{}, nil, err
		}
		return planned{file: PatchFile{Op: "A", Path: rel, After: Hash([]byte(h.Add)), Diff: Diff(rel, nil, []byte(h.Add))},
			abs: abs, after: []byte(h.Add), mode: 0o644, delta: int64(len(h.Add))}, nil, nil
	case PatchDelete:
		if !exists {
			return planned{}, &patchMiss{err: verificationFailed("%s does not exist (the hunk on line %d deletes it)", rel, h.Line), applied: true}, nil
		}
		return planned{file: PatchFile{Op: "D", Path: rel, Before: Hash(before), Diff: Diff(rel, before, nil)}, abs: abs, delta: -int64(len(before))}, nil, nil
	}
	// an update
	if !exists {
		return planned{}, &patchMiss{err: verificationFailed("%s does not exist (the hunk on line %d updates it); add it with *** Add File: %s", rel, h.Line, rel)}, nil
	}
	if binary(before) {
		return planned{}, nil, fault.New("req.invalid.binary_file", fmt.Sprintf("%s is a binary file; a patch works on text, so use the shell for it", rel))
	}
	for _, c := range h.Chunks {
		var added strings.Builder
		for _, l := range c.Lines {
			if l.Kind == '+' {
				added.WriteString(l.Text + "\n")
			}
		}
		if err := placeholderIn(added.String(), c.Line); err != nil {
			return planned{}, nil, err
		}
	}
	after, tiers, miss := applyChunks(rel, string(before), h)
	if miss != nil {
		return planned{}, miss, nil
	}
	p := planned{file: PatchFile{Op: "M", Path: rel, Before: Hash(before), After: Hash(after), Tiers: tiers}, abs: abs, after: after,
		mode: fi.Mode().Perm(), delta: int64(len(after)) - int64(len(before))}
	if h.MoveTo != "" {
		dabs, drel, err := t.Resolve(h.MoveTo, true)
		if err != nil {
			return planned{}, nil, err
		}
		if drel != rel {
			if _, err := os.Lstat(dabs); err == nil {
				return planned{}, nil, existsError(drel, fmt.Sprintf("%s exists already (the hunk on line %d moves %s onto it), and a move does not replace a file; move it elsewhere, or delete %s first", drel, h.Line, rel, drel))
			}
			p.fromAbs, p.abs, p.file.From, p.file.Path, p.file.Op = abs, dabs, rel, drel, "R"
		}
	}
	p.file.Diff = Diff(p.file.Path, before, after)
	return p, nil, nil
}

// placeholderIn refuses lines of added text that stand for code left out,
// naming the patch's line (first is the line of text's first line).
func placeholderIn(text string, first int) error {
	if n, l, ok := placeholder(text); ok {
		return fault.New("req.invalid.placeholder", fmt.Sprintf(
			"the patch's line %d (%q) stands for code left out; write every line the file will hold", first+n-1, strings.TrimSpace(l))).
			WithDetails(fault.FieldDetail("patch", "placeholder", fmt.Sprintf("line %d", first+n-1)))
	}
	return nil
}

// fileLines splits text into lines without their endings, and says whether
// it uses CRLF and ends with a newline.
func fileLines(text string) (lines []string, crlf, final bool) {
	crlf = strings.Contains(text, "\r\n")
	final = text == "" || strings.HasSuffix(text, "\n")
	t := strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if t == "" && text == "" {
		return []string{}, crlf, final
	}
	return strings.Split(t, "\n"), crlf, final
}

func joinLines(lines []string, crlf, final bool) []byte {
	sep := "\n"
	if crlf {
		sep = "\r\n"
	}
	s := strings.Join(lines, sep)
	if final && len(lines) > 0 {
		s += sep
	}
	return []byte(s)
}

// patchTiers are the comparisons a chunk's lines are located by, in order.
var patchTiers = []struct {
	name string
	key  func(string) string
}{
	{TierExact, func(s string) string { return s }},
	{TierTrailingWhitespace, func(s string) string { return strings.TrimRight(s, " \t\r") }},
	{TierTrimmed, strings.TrimSpace},
}

// seek finds pattern in lines at or after start, by the first tier that
// finds it (at the end first when eof): its index and the tier, -1 when no
// tier does.
func seek(lines, pattern []string, start int, eof bool) (int, string) {
	if len(pattern) == 0 {
		return start, TierExact
	}
	for _, tier := range patchTiers {
		at := func(i int) bool {
			for j, p := range pattern {
				if tier.key(lines[i+j]) != tier.key(p) {
					return false
				}
			}
			return true
		}
		if eof {
			if i := len(lines) - len(pattern); i >= start && i >= 0 && at(i) {
				return i, tier.name
			}
		}
		for i := start; i+len(pattern) <= len(lines); i++ {
			if at(i) {
				return i, tier.name
			}
		}
	}
	return -1, ""
}

// applyChunks applies an update's chunks to text in order, each located at
// or after where the last one ended (after its anchor line when it names
// one): the new content and each chunk's tier, or the miss.
func applyChunks(rel, text string, h PatchHunk) ([]byte, []string, *patchMiss) {
	lines, crlf, final := fileLines(text)
	type repl struct {
		at, n int
		with  []string
	}
	var rs []repl
	var tiers []string
	cursor := 0
	for _, c := range h.Chunks {
		if c.Anchor != "" {
			i, _ := seek(lines, []string{c.Anchor}, cursor, false)
			if i < 0 {
				return nil, nil, &patchMiss{err: verificationFailed("Failed to find the @@ line %q in %s (the hunk on line %d)%s",
					c.Anchor, rel, c.Line, closest(lines, []string{c.Anchor}))}
			}
			cursor = i + 1
		}
		old := c.Old()
		if len(old) == 0 {
			// a chunk with no old lines adds at the end of the file (Codex's rule)
			rs = append(rs, repl{at: len(lines), n: 0, with: c.New()})
			tiers = append(tiers, TierExact)
			continue
		}
		i, tier := seek(lines, old, cursor, c.EOF)
		if i < 0 {
			return nil, nil, &patchMiss{err: verificationFailed("Failed to find expected lines in %s (the hunk on line %d):\n%s%s",
				rel, c.Line, strings.Join(old, "\n"), closest(lines, old)), applied: chunkApplied(lines, c)}
		}
		// the context lines stay as the file has them; removed ones go, added ones come in
		var with []string
		k := i
		for _, l := range c.Lines {
			switch l.Kind {
			case ' ':
				with = append(with, lines[k])
				k++
			case '-':
				k++
			case '+':
				with = append(with, l.Text)
			}
		}
		rs = append(rs, repl{at: i, n: len(old), with: with})
		tiers = append(tiers, tier)
		cursor = i + len(old)
	}
	for j := len(rs) - 1; j >= 0; j-- {
		r := rs[j]
		next := append(append(append([]string{}, lines[:r.at]...), r.with...), lines[r.at+r.n:]...)
		lines = next
	}
	// a patched file ends with a newline, as Codex writes it
	_ = final
	return joinLines(lines, crlf, true), tiers, nil
}

// closest is a miss's hint: the lines of the file nearest where old would
// start (edit's line vote), numbered.
func closest(lines, old []string) string {
	start, ok := vote(lines, old)
	if !ok {
		return "\nNo line of it is in the file; read the file and copy the hunk's context from it"
	}
	end := min(start+len(old)+2, len(lines))
	return "\nThe closest lines in the file are:\n" + strings.TrimRight(numbered(lines[start:end], start+1), "\n") +
		"\nRead the file and write the hunk's context lines as it holds them"
}

// chunkApplied says a chunk's change looks made: its new lines are in the
// file and, when it removes any, its old lines are not.
func chunkApplied(lines []string, c PatchChunk) bool {
	if i, _ := seek(lines, c.New(), 0, false); i < 0 {
		return false
	}
	removes := false
	for _, l := range c.Lines {
		removes = removes || l.Kind == '-'
	}
	if !removes {
		return true
	}
	i, _ := seek(lines, c.Old(), 0, false)
	return i < 0
}

// appliedAlready says every hunk's change is in the tree: an add's file
// holds its content, a delete's is gone, an update's (at its destination)
// holds every chunk's new lines and none of its removed ones.
func (t *Tree) appliedAlready(hunks []PatchHunk) bool {
	for _, h := range hunks {
		at := h.Path
		if h.MoveTo != "" {
			at = h.MoveTo
		}
		abs, rel, err := t.Resolve(at, true)
		if err != nil {
			return false
		}
		b, _, err := t.load(abs, rel)
		switch h.Op {
		case PatchDelete:
			if !errors.Is(err, fs.ErrNotExist) {
				return false
			}
			continue
		case PatchAdd:
			if err != nil || string(b) != h.Add {
				return false
			}
			continue
		}
		if err != nil {
			return false
		}
		if h.MoveTo != "" {
			if sabs, _, err := t.Resolve(h.Path, true); err != nil || exists(sabs) {
				return false
			}
		}
		lines, _, _ := fileLines(string(b))
		for _, c := range h.Chunks {
			if !chunkApplied(lines, c) {
				return false
			}
		}
	}
	return true
}
