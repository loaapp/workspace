package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/loaapp/workspace/engine/fault"
)

// CodeCheckFailed is a change that a check rejected: the edit gate of the
// policy's coding.check.<lang>, before anything was written, or the check
// a change carries, after the change was put back (the engine's
// CodeCheckFailed is this).
const CodeCheckFailed = "conflict.check_failed"

// DetailCheckApplied says, on a CodeCheckFailed failure, whether the change
// was applied; its Value is CheckNotApplied or CheckPutBack.
const DetailCheckApplied = "check_applied"

const (
	// CheckNotApplied: the edit gate rejected the change before anything
	// was written, so no file was touched.
	CheckNotApplied = "no"
	// CheckPutBack: the change was written, its check failed, and every file
	// was put back.
	CheckPutBack = "put_back"
)

// CheckGateRejected says err is a CodeCheckFailed of the edit gate, which
// ran before anything was written.
func CheckGateRejected(err error) bool {
	e := fault.As(err)
	if e == nil || e.Code != CodeCheckFailed {
		return false
	}
	for _, d := range e.Details {
		if d.Code == DetailCheckApplied {
			return d.Value == CheckNotApplied
		}
	}
	return false
}

// The edit's tiers (EditResult.Tier), tried in order; each must itself
// match once (or replace_all), never falling to the next on several.
const (
	TierExact              = "exact"
	TierTrailingWhitespace = "trailing_whitespace"
	TierNormalized         = "normalized"
)

const (
	// editContext is the lines shown either side of an edited region.
	editContext = 4
	// regionLines caps the lines an edit's result shows.
	regionLines = 200
	// checkOutputBytes caps a check's output carried in a reason.
	checkOutputBytes = 8 << 10
)

// EditArgs are edit's arguments: Old must occur once in the file, or
// ReplaceAll; Shown is the hash this workspace showed of the path. Call and
// Asked are the call's id and what it asked, as a write's (WriteArgs).
type EditArgs struct {
	Path, Old, New string
	ReplaceAll     bool
	Shown          string
	Call, Asked    string
}

// EditResult is what an edit did.
type EditResult struct {
	// Text is the region after the edit, four lines of context either
	// side, numbered; plus notes. Region is the region alone.
	Path, Text    string
	Region        string
	Before, After string
	Replaced      int
	// Tier is the tier that matched: TierExact, TierTrailingWhitespace or
	// TierNormalized.
	Tier string
	// Drifted is a file that changed since it was shown and still matched.
	Drifted bool
	Diff    string
	// CheckOutput is a passing check's output, if any.
	CheckOutput string
	// Receipt is the change's receipt, zero where the Tree keeps none.
	Receipt Receipt
}

// Edit replaces Old with New in a file this workspace was shown: exactly,
// then ignoring trailing whitespace per line, then with typographic quotes,
// dashes and non-breaking spaces normalised, never by edit distance. The
// file's line endings are kept. A miss shows the closest real lines; several
// matches name their lines. When the language has a check
// (coding.check.<language>), the candidate is checked before it lands.
func (t *Tree) Edit(ctx context.Context, a EditArgs) (EditResult, error) {
	if err := ctx.Err(); err != nil {
		return EditResult{}, fault.Unavailable("the edit was cancelled", err)
	}
	if a.Path == "" {
		return EditResult{}, fault.Invalid("path is required: the file to edit, relative to the workspace's root",
			fault.FieldDetail("path", "required", "a file path"))
	}
	if a.Old == "" {
		return EditResult{}, fault.Invalid("old_string is empty; give the exact text to replace (to create a file, use write)",
			fault.FieldDetail("old_string", "required", "the text to replace"))
	}
	if a.Old == a.New {
		return EditResult{}, fault.Invalid("old_string and new_string are the same, so the edit changes nothing; give the replacement in new_string",
			fault.FieldDetail("new_string", "different", "differs from old_string"))
	}
	release, err := t.holdFor(ctx, a.Call, a.Asked)
	if err != nil {
		return EditResult{}, err
	}
	defer release()
	abs, rel, err := t.Resolve(a.Path, true)
	if err != nil {
		return EditResult{}, err
	}
	before, fi, err := t.load(abs, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return EditResult{}, t.missing(ctx, a.Path, rel)
	}
	if err != nil {
		return EditResult{}, err
	}
	if fi.IsDir() {
		return EditResult{}, fault.Invalid(fmt.Sprintf("%s is a directory; give the path of a file", rel),
			fault.FieldDetail("path", "directory", rel))
	}
	if binary(before) {
		return EditResult{}, fault.New("req.invalid.binary_file", fmt.Sprintf(
			"%s is a binary file (a NUL byte in its first 8 KiB); edit works on text, so use the shell for it", rel))
	}
	r := EditResult{Path: rel, Before: Hash(before)}
	if a.Shown == "" {
		return EditResult{}, readFirst(rel, "", r.Before)
	}
	r.Drifted = a.Shown != r.Before

	text := string(before)
	crlf := strings.Contains(text, "\r\n")
	old, repl := endings(a.Old, crlf), endings(a.New, crlf)
	spans, tier := match(text, old)
	if len(spans) == 0 {
		return EditResult{}, missEdit(rel, missOf(text, old, repl))
	}
	if len(spans) > 1 && !a.ReplaceAll {
		return EditResult{}, ambiguous(rel, text, spans, tier)
	}
	r.Tier, r.Replaced = tier, len(spans)

	var b strings.Builder
	var changed [][2]int // byte spans of the replacements in the result
	last := 0
	for _, s := range spans {
		b.WriteString(text[last:s[0]])
		start := b.Len()
		b.WriteString(repl)
		changed = append(changed, [2]int{start, b.Len()})
		last = s[1]
	}
	b.WriteString(text[last:])
	after := []byte(b.String())
	region := regionOf(after, changed)

	if err := t.quota(ctx, int64(len(after))-int64(len(before))); err != nil {
		return EditResult{}, err
	}
	out, err := t.check(ctx, abs, rel, after, region)
	if err != nil {
		return EditResult{}, err
	}
	r.CheckOutput = out
	if r.Receipt, err = t.change(ctx, a.Call, a.Asked, []fileOp{{kind: opWrite, abs: abs, rel: rel, content: after, mode: fi.Mode().Perm(), expect: r.Before}}, nil); err != nil {
		return EditResult{}, err
	}
	r.After, r.Region = Hash(after), region
	r.Diff = Diff(rel, before, after)

	var txt strings.Builder
	plural := "s"
	if r.Replaced == 1 {
		plural = ""
	}
	fmt.Fprintf(&txt, "edited %s: %d replacement%s", rel, r.Replaced, plural)
	switch tier {
	case TierTrailingWhitespace:
		txt.WriteString(" (matched ignoring trailing whitespace)")
	case TierNormalized:
		txt.WriteString(" (matched with quotes, dashes and spaces normalised)")
	}
	txt.WriteString("\n" + region)
	if r.Drifted {
		fmt.Fprintf(&txt, "note: %s has other changes since you read it (kept as they are); read it again if they matter to your next edit\n", rel)
	}
	if out != "" {
		fmt.Fprintf(&txt, "the check passed:\n%s\n", strings.TrimRight(out, "\n"))
	}
	r.Text = txt.String()
	return r, nil
}

// endings writes s with the file's line endings.
func endings(s string, crlf bool) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if crlf {
		s = strings.ReplaceAll(s, "\n", "\r\n")
	}
	return s
}

// match finds old in text by the first tier that matches at all: the
// non-overlapping byte spans, and the tier.
func match(text, old string) ([][2]int, string) {
	if s := substrings(text, old, nil); len(s) > 0 {
		return s, TierExact
	}
	if s := lineMatches(text, old, trimRight); len(s) > 0 {
		return s, TierTrailingWhitespace
	}
	norm, idx := normalize(text)
	if s := substrings(norm, normalizeOnly(old), idx); len(s) > 0 {
		return s, TierNormalized
	}
	if s := lineMatches(text, old, func(l string) string { return normalizeOnly(trimRight(l)) }); len(s) > 0 {
		return s, TierNormalized
	}
	return nil, ""
}

// substrings are old's non-overlapping occurrences in text, mapped back
// through idx (a normalised text's byte offsets in the original) when set.
func substrings(text, old string, idx []int) [][2]int {
	var out [][2]int
	for from := 0; ; {
		i := strings.Index(text[from:], old)
		if i < 0 {
			return out
		}
		s, e := from+i, from+i+len(old)
		if idx != nil {
			out = append(out, [2]int{idx[s], idx[e]})
		} else {
			out = append(out, [2]int{s, e})
		}
		from = e
	}
}

func trimRight(l string) string { return strings.TrimRight(l, " \t\r") }

// line is one line of a text: where it starts, where its content ends and
// where it ends with its ending.
type line struct{ start, end, next int }

func splitLines(text string) []line {
	var out []line
	for start := 0; start < len(text); {
		i := strings.IndexByte(text[start:], '\n')
		if i < 0 {
			out = append(out, line{start, len(text), len(text)})
			break
		}
		end := start + i
		next := end + 1
		if end > start && text[end-1] == '\r' {
			end--
		}
		out = append(out, line{start, end, next})
		start = next
	}
	return out
}

// lineMatches matches old line by line, each line compared by key: the
// spans run from the first matched line's start to the last's end (with
// its ending when old ends with one).
func lineMatches(text, old string, key func(string) string) [][2]int {
	ol := strings.Split(strings.ReplaceAll(old, "\r\n", "\n"), "\n")
	withEnding := len(ol) > 1 && ol[len(ol)-1] == ""
	if withEnding {
		ol = ol[:len(ol)-1]
	}
	keys := make([]string, len(ol))
	for i, l := range ol {
		keys[i] = key(l)
	}
	ls := splitLines(text)
	var out [][2]int
	for i := 0; i+len(ol) <= len(ls); {
		ok := true
		for j := range ol {
			l := ls[i+j]
			if key(text[l.start:l.end]) != keys[j] {
				ok = false
				break
			}
		}
		if !ok {
			i++
			continue
		}
		lastLine := ls[i+len(ol)-1]
		end := lastLine.end
		if withEnding {
			end = lastLine.next
		}
		out = append(out, [2]int{ls[i].start, end})
		i += len(ol)
	}
	return out
}

// normalizeRune maps the typographic variants to their plain forms.
func normalizeRune(r rune) (rune, bool) {
	switch r {
	case '‘', '’', '‚', '‛':
		return '\'', true
	case '“', '”', '„', '‟':
		return '"', true
	case '–', '—', '‒', '―', '−':
		return '-', true
	case ' ', ' ', ' ':
		return ' ', true
	}
	return r, false
}

func normalizeOnly(s string) string {
	n, _ := normalize(s)
	return n
}

// normalize is text normalised (its other bytes, valid UTF-8 or not, kept
// as they are), and each of its bytes' offset in text (one more entry,
// len(text), at the end).
func normalize(text string) (string, []int) {
	var b strings.Builder
	idx := make([]int, 0, len(text)+1)
	for i := 0; i < len(text); {
		r, w := utf8.DecodeRuneInString(text[i:])
		if n, ok := normalizeRune(r); ok {
			b.WriteRune(n)
			idx = append(idx, i)
		} else {
			b.WriteString(text[i : i+w])
			for k := 0; k < w; k++ {
				idx = append(idx, i+k)
			}
		}
		i += w
	}
	idx = append(idx, len(text))
	return b.String(), idx
}

// lineAt is the 1-based line of a byte offset.
func lineAt(text string, off int) int { return strings.Count(text[:off], "\n") + 1 }

// ambiguous is conflict.edit_ambiguous naming the matches' lines.
func ambiguous(rel, text string, spans [][2]int, tier string) error {
	nums := make([]string, len(spans))
	for i, s := range spans {
		nums[i] = fmt.Sprint(lineAt(text, s[0]))
	}
	how := ""
	if tier != TierExact {
		how = fmt.Sprintf(" (tier %s)", tier)
	}
	return fault.Conflict("conflict.edit_ambiguous", fmt.Sprintf(
		"old_string found %d matches in %s%s, starting at lines %s; add more surrounding context (lines before or after) to old_string so it matches exactly once, or set replace_all to change every match",
		len(spans), rel, how, strings.Join(nums, ", "))).WithRetryable(false)
}

// Miss is what is known of an old string that is not in the file: the
// file's lines closest to it (a line vote on where it would start), First
// the number of the first of them, and whether the new string is there
// already, with its line when it is there as written (0 when only with
// quotes, dashes and spaces normalised).
type Miss struct {
	Closest     []string
	First       int
	Present     bool
	PresentLine int
}

func missOf(text, old, repl string) Miss {
	var m Miss
	if repl != "" && (strings.Contains(text, repl) || strings.Contains(normalizeOnly(text), normalizeOnly(repl))) {
		m.Present = true
		if i := strings.Index(text, repl); i >= 0 {
			m.PresentLine = lineAt(text, i)
		}
	}
	ls := textLines([]byte(text))
	ol := strings.Split(strings.ReplaceAll(old, "\r\n", "\n"), "\n")
	if len(ol) > 1 && ol[len(ol)-1] == "" {
		ol = ol[:len(ol)-1]
	}
	if start, ok := vote(ls, ol); ok {
		m.Closest, m.First = ls[start:min(start+len(ol)+2, len(ls))], start+1
	}
	return m
}

// missEdit is not_found.edit_match with the closest real lines and the
// already-applied note.
func missEdit(rel string, m Miss) error {
	var b strings.Builder
	fmt.Fprintf(&b, "old_string was not found in %s (it must match exactly, including whitespace and indentation; leave out the `N: ` prefixes read shows).", rel)
	if m.Present {
		where := ""
		if m.PresentLine > 0 {
			where = fmt.Sprintf(" at line %d", m.PresentLine)
		}
		fmt.Fprintf(&b, " new_string is already in the file%s, so the edit may already be applied; read the file to check.", where)
	}
	if len(m.Closest) > 0 {
		fmt.Fprintf(&b, " The closest lines in the file are:\n%s", numbered(m.Closest, m.First))
		b.WriteString("Copy old_string from these lines, or read the file again.")
	} else {
		b.WriteString(" No line of it is in the file; read the file again and copy old_string from what it holds.")
	}
	return fault.New("not_found.edit_match", b.String())
}

// vote finds where old most likely starts in the file: each of old's
// lines, trimmed and normalised, votes for every start that would align
// it with an equal line; the start with the most votes wins (the earliest
// on a tie), when at least half of old's non-blank lines agree.
func vote(file, old []string) (int, bool) {
	keys := make(map[string][]int)
	for i, l := range file {
		k := normalizeOnly(strings.TrimSpace(l))
		if k != "" {
			keys[k] = append(keys[k], i)
		}
	}
	votes := make(map[int]int)
	want := 0
	for j, l := range old {
		k := normalizeOnly(strings.TrimSpace(l))
		if k == "" {
			continue
		}
		want++
		for _, i := range keys[k] {
			if i-j >= 0 {
				votes[i-j]++
			}
		}
	}
	starts := make([]int, 0, len(votes))
	for s := range votes {
		starts = append(starts, s)
	}
	sort.Ints(starts)
	best, n := -1, 0
	for _, s := range starts {
		if votes[s] > n {
			best, n = s, votes[s]
		}
	}
	if best < 0 || n*2 < want || best >= len(file) {
		return 0, false
	}
	return best, true
}

// regionOf renders the edited regions of after (byte spans), four lines of
// context either side, numbered, windows that touch merged, a long line cut
// as read cuts it.
func regionOf(after []byte, changed [][2]int) string {
	text := string(after)
	ls := textLines(after)
	if len(ls) == 0 {
		return "(the file is now empty)\n"
	}
	var wins [][2]int // 0-based line ranges, inclusive
	for _, c := range changed {
		s := lineAt(text, min(c[0], len(text))) - 1
		e := s
		if c[1] > c[0] {
			e = lineAt(text, c[1]-1) - 1
		}
		s, e = max(0, s-editContext), min(len(ls)-1, e+editContext)
		if n := len(wins); n > 0 && s <= wins[n-1][1]+1 {
			wins[n-1][1] = max(wins[n-1][1], e)
			continue
		}
		wins = append(wins, [2]int{s, e})
	}
	for i, l := range ls {
		ls[i] = cutLine(l) // a region is held to read's bound on a line
	}
	var b strings.Builder
	shown := 0
	width := len(fmt.Sprint(wins[len(wins)-1][1] + 1))
	for i, w := range wins {
		if shown >= regionLines {
			fmt.Fprintf(&b, "[%d more edited regions not shown; read the file to see them]\n", len(wins)-i)
			break
		}
		if i > 0 {
			b.WriteString("--\n")
		}
		e := min(w[1], w[0]+regionLines-shown-1)
		b.WriteString(numberedWidth(ls[w[0]:e+1], w[0]+1, width))
		shown += e - w[0] + 1
	}
	return b.String()
}

// check runs coding.check.<language> on the candidate, written to a
// temporary file beside the real one: its output when it passes.
func (t *Tree) check(ctx context.Context, abs, rel string, candidate []byte, region string) (string, error) {
	lang := LanguageOf(rel)
	command := t.o.Checks[lang]
	if lang == "" || command == "" {
		return "", nil
	}
	if t.o.Check == nil {
		return "", fault.New("unavailable.check", fmt.Sprintf(
			"coding.check.%s is set (%q), but this node runs no checks, so %s was not changed; ask a person to clear coding.check.%s, or make the change another way",
			lang, command, rel, lang))
	}
	// A file in a directory that is not there yet is checked in it all the
	// same: the directories are made for the check and removed after it,
	// deepest first, whatever its result. A change that goes on makes them
	// again, so that a failed check, or a failure later in the change,
	// leaves no directory behind.
	madeSet := map[string]bool{}
	missingDirs(t.root, filepath.Dir(abs), madeSet)
	if len(madeSet) > 0 {
		made := make([]string, 0, len(madeSet))
		for dir := range madeSet {
			made = append(made, dir)
		}
		sort.Slice(made, func(i, j int) bool { return len(made[i]) > len(made[j]) })
		defer func() {
			for _, dir := range made {
				_ = os.Remove(dir) // empty once the candidate is gone, or not ours to remove
			}
		}()
		if err := makeDirs(filepath.Dir(abs), syncDir); err != nil {
			return "", fault.Unavailable("the candidate for the check could not be written", err)
		}
	}
	f, err := os.CreateTemp(filepath.Dir(abs), CheckTemporaryPrefix+"*"+filepath.Ext(abs))
	if err != nil {
		return "", fault.Unavailable("the candidate for the check could not be written", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.Write(candidate)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fault.Unavailable("the candidate for the check could not be written", err)
	}
	ok, out, err := t.o.Check(ctx, command, lang, tmp, rel)
	if err != nil {
		why := ""
		if de := fault.As(err); de != nil {
			why = " (" + de.Reason + ")"
		}
		return "", fault.New("unavailable.check", fmt.Sprintf(
			"the check coding.check.%s (%q) could not run%s, so %s was not changed; try again, or ask a person to look at the check", lang, command, why, rel)).WithCause(err)
	}
	if !ok {
		if len(out) > checkOutputBytes {
			out = out[:checkOutputBytes] + "\n[output cut]"
		}
		return "", fault.New(CodeCheckFailed, fmt.Sprintf(
			"the check coding.check.%s (%q) rejected the edit, and %s is unchanged; fix the edit and try again. The check said:\n%s\nThe edit would have left:\n%s",
			lang, command, rel, strings.TrimRight(out, "\n"), region)).
			WithDetails(fault.Detail{Code: DetailCheckApplied, Value: CheckNotApplied})
	}
	return out, nil
}
