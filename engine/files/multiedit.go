package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// The multi-edit (docs/coding-tools-design.md §2.10): several replacements
// in one file in one call, order-independent (Cline's finding that models
// send blocks out of order): every old string is located against the file
// as it was, by edit's tiers, then each that matches once (or replace_all)
// is applied; one that does not match, matches several times, or overlaps
// another is reported, never guessed at. The file is written once and the
// check gate runs once, on the whole result.

// The outcomes of one edit of a multi-edit (EditOutcome.Status).
const (
	EditApplied   = "applied"
	EditNoMatch   = "no_match"
	EditAmbiguous = "ambiguous"
	EditOverlap   = "overlap"
)

// EditItem is one replacement of a multi-edit.
type EditItem struct {
	Old, New   string
	ReplaceAll bool
}

// MultiEditArgs are a multi-edit's arguments: the file, its replacements and
// the hash this workspace showed of it.
type MultiEditArgs struct {
	Path  string
	Edits []EditItem
	Shown string
	// Require, when set, is the hash the file must be at: at another the
	// edit is refused, conflict.stale_read, and nothing is changed. It is
	// checked under the change lock, with the rest of the verification.
	Require string
	// Call and Asked are the call's id and what it asked, as a write's
	// (WriteArgs).
	Call, Asked string
	// Check, when set, is run once the edits are made and before they are
	// kept (WriteArgs). With a check the edits land all or none: one that
	// does not apply refuses the call, and nothing is changed, since a
	// check over part of a change tests something nobody asked for.
	Check Check
}

// EditOutcome is what became of one edit: its status, the line it matched
// at (applied), the lines of its matches (ambiguous), the tier, how many it
// replaced, and the reason it was not applied.
type EditOutcome struct {
	Index    int    `json:"index"`
	Status   string `json:"status"`
	Line     int    `json:"line,omitempty"`
	Lines    []int  `json:"lines,omitempty"`
	Tier     string `json:"tier,omitempty"`
	Replaced int    `json:"replaced,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// Miss is what is known of an old string that was not found (no_match).
	Miss *Miss `json:"-"`
}

// NoEditApplied is the cause of the not_found.edit_match a multi-edit
// answers when none of its edits applied, or, where it carries a check,
// when any did not (Checked): each edit's outcome, for a caller that says
// them in its own words.
type NoEditApplied struct {
	Edits   []EditOutcome
	Checked bool
}

func (e *NoEditApplied) Error() string { return "no edit applied" }

// MultiEditResult is a multi-edit's result: the file's (edit's own
// fields: the text, the hashes, the diff of the whole change, the check's
// output), each edit's outcome, and how many applied.
type MultiEditResult struct {
	EditResult
	Edits   []EditOutcome
	Applied int
}

// located is one edit's spans in the original text.
type located struct {
	spans [][2]int
	repl  string
}

// MultiEdit applies each edit that matches the file as it was shown, and
// reports each that does not. Nothing applying is not_found.edit_match with
// every edit's reason; an edit with an empty old string, or one equal to its
// new string, refuses the call.
func (t *Tree) MultiEdit(ctx context.Context, a MultiEditArgs) (MultiEditResult, error) {
	if err := ctx.Err(); err != nil {
		return MultiEditResult{}, fault.Unavailable("the edit was cancelled", err)
	}
	if a.Path == "" {
		return MultiEditResult{}, fault.Invalid("path is required: the file to edit, relative to the workspace's root", fault.FieldDetail("path", "required", "a file path"))
	}
	if len(a.Edits) == 0 {
		return MultiEditResult{}, fault.Invalid("edits is empty: give each replacement as {old_string, new_string}", fault.FieldDetail("edits", "required", "one edit or more"))
	}
	for i, e := range a.Edits {
		switch {
		case e.Old == "":
			return MultiEditResult{}, fault.Invalid(fmt.Sprintf("edit %d's old_string is empty; give the exact text to replace", i+1),
				fault.FieldDetail(fmt.Sprintf("edits[%d].old_string", i), "required", "the text to replace"))
		case e.Old == e.New:
			return MultiEditResult{}, fault.Invalid(fmt.Sprintf("edit %d's old_string and new_string are the same, so it changes nothing", i+1),
				fault.FieldDetail(fmt.Sprintf("edits[%d].new_string", i), "different", "differs from old_string"))
		}
	}
	release, err := t.holdFor(ctx, a.Call, a.Asked)
	if err != nil {
		return MultiEditResult{}, err
	}
	defer release()
	abs, rel, err := t.Resolve(a.Path, true)
	if err != nil {
		return MultiEditResult{}, err
	}
	before, fi, err := t.load(abs, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return MultiEditResult{}, t.missing(ctx, a.Path, rel)
	}
	if err != nil {
		return MultiEditResult{}, err
	}
	if fi.IsDir() {
		return MultiEditResult{}, fault.Invalid(fmt.Sprintf("%s is a directory; give the path of a file", rel), fault.FieldDetail("path", "directory", rel))
	}
	if binary(before) {
		return MultiEditResult{}, fault.New("req.invalid.binary_file", fmt.Sprintf("%s is a binary file; edit works on text, so use the shell for it", rel))
	}
	r := MultiEditResult{EditResult: EditResult{Path: rel, Before: Hash(before)}}
	if a.Shown == "" {
		return MultiEditResult{}, readFirst(rel, "", r.Before)
	}
	if a.Require != "" && a.Require != r.Before {
		return MultiEditResult{}, readFirst(rel, a.Require, r.Before)
	}
	r.Drifted = a.Shown != r.Before

	text := string(before)
	crlf := strings.Contains(text, "\r\n")
	found := make([]*located, len(a.Edits))
	r.Edits = make([]EditOutcome, len(a.Edits))
	for i, e := range a.Edits {
		old, repl := endings(e.Old, crlf), endings(e.New, crlf)
		out := EditOutcome{Index: i + 1}
		spans, tier := match(text, old)
		switch {
		case len(spans) == 0:
			m := missOf(text, old, repl)
			out.Status, out.Miss, out.Reason = EditNoMatch, &m, fault.As(missEdit(rel, m)).Reason
		case len(spans) > 1 && !e.ReplaceAll:
			out.Status, out.Tier = EditAmbiguous, tier
			for _, s := range spans {
				out.Lines = append(out.Lines, lineAt(text, s[0]))
			}
			out.Reason = fault.As(ambiguous(rel, text, spans, tier)).Reason
		default:
			out.Status, out.Tier, out.Replaced, out.Line = EditApplied, tier, len(spans), lineAt(text, spans[0][0])
			found[i] = &located{spans: spans, repl: repl}
		}
		r.Edits[i] = out
	}
	// two that overlap are refused together
	overlaps := map[int][]int{}
	for i := range found {
		for j := i + 1; j < len(found); j++ {
			if found[i] != nil && found[j] != nil && overlap(found[i].spans, found[j].spans) {
				overlaps[i] = append(overlaps[i], j)
				overlaps[j] = append(overlaps[j], i)
			}
		}
	}
	for i, others := range overlaps {
		names := make([]string, len(others))
		for k, j := range others {
			names[k] = fmt.Sprintf("edit %d", j+1)
		}
		r.Edits[i] = EditOutcome{Index: i + 1, Status: EditOverlap, Reason: fmt.Sprintf(
			"its old_string overlaps %s's in %s, so neither was applied; send them again as one edit covering both", strings.Join(names, " and "), rel)}
		found[i] = nil
	}

	type change struct {
		s    [2]int
		repl string
	}
	var changes []change
	for _, f := range found {
		if f == nil {
			continue
		}
		r.Applied++
		for _, s := range f.spans {
			changes = append(changes, change{s: s, repl: f.repl})
		}
		r.Replaced += len(f.spans)
	}
	if r.Applied == 0 {
		return MultiEditResult{}, fault.New("not_found.edit_match", fmt.Sprintf("no edit applied to %s, which is unchanged:\n%s", rel, outcomes(r.Edits))).
			WithCause(&NoEditApplied{Edits: r.Edits, Checked: a.Check != nil})
	}
	if a.Check != nil && r.Applied < len(a.Edits) {
		return MultiEditResult{}, fault.New("not_found.edit_match", fmt.Sprintf("%d of the %d edits to %s did not apply, and with a check the edits land all or none, so %s is unchanged:\n%s",
			len(a.Edits)-r.Applied, len(a.Edits), rel, rel, outcomes(r.Edits))).
			WithCause(&NoEditApplied{Edits: r.Edits, Checked: true})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].s[0] < changes[j].s[0] })
	var b strings.Builder
	var spans [][2]int
	last := 0
	for _, c := range changes {
		b.WriteString(text[last:c.s[0]])
		start := b.Len()
		b.WriteString(c.repl)
		spans = append(spans, [2]int{start, b.Len()})
		last = c.s[1]
	}
	b.WriteString(text[last:])
	after := []byte(b.String())
	region := regionOf(after, spans)
	if err := t.quota(ctx, int64(len(after))-int64(len(before))); err != nil {
		return MultiEditResult{}, err
	}
	checked, err := t.check(ctx, abs, rel, after, region)
	if err != nil {
		return MultiEditResult{}, err
	}
	r.CheckOutput = checked
	if r.Receipt, err = t.change(ctx, a.Call, a.Asked, []fileOp{{kind: opWrite, abs: abs, rel: rel, content: after, mode: fi.Mode().Perm(), expect: r.Before}}, a.Check); err != nil {
		return MultiEditResult{}, err
	}
	r.After, r.Region, r.Diff, r.Tier = Hash(after), region, Diff(rel, before, after), TierExact

	var txt strings.Builder
	fmt.Fprintf(&txt, "edited %s: %d of %d edits applied (%d replacements)\n", rel, r.Applied, len(a.Edits), r.Replaced)
	txt.WriteString(outcomes(r.Edits))
	txt.WriteString(region)
	if r.Drifted {
		fmt.Fprintf(&txt, "note: %s has other changes since you read it (kept as they are); read it again if they matter to your next edit\n", rel)
	}
	if checked != "" {
		fmt.Fprintf(&txt, "the check passed:\n%s\n", strings.TrimRight(checked, "\n"))
	}
	if r.Applied < len(a.Edits) {
		txt.WriteString("The edits not applied changed nothing: send them again, fixed, as their own call.\n")
	}
	r.Text = txt.String()
	return r, nil
}

// outcomes renders each edit's outcome, one line each (a reason indented
// under it).
func outcomes(es []EditOutcome) string {
	var b strings.Builder
	for _, e := range es {
		fmt.Fprintf(&b, "edit %d: %s", e.Index, e.Status)
		switch e.Status {
		case EditApplied:
			fmt.Fprintf(&b, " (line %d", e.Line)
			if e.Replaced > 1 {
				fmt.Fprintf(&b, ", %d replacements", e.Replaced)
			}
			switch e.Tier {
			case TierTrailingWhitespace:
				b.WriteString(", matched ignoring trailing whitespace")
			case TierNormalized:
				b.WriteString(", matched with quotes, dashes and spaces normalised")
			}
			b.WriteString(")\n")
		default:
			b.WriteString(": " + strings.ReplaceAll(strings.TrimRight(e.Reason, "\n"), "\n", "\n    ") + "\n")
		}
	}
	return b.String()
}

// overlap says two edits' spans share a byte.
func overlap(a, b [][2]int) bool {
	for _, x := range a {
		for _, y := range b {
			if x[0] < y[1] && y[0] < x[1] {
				return true
			}
		}
	}
	return false
}
