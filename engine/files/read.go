package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/loaapp/workspace/engine/fault"
)

// The read's caps (docs/coding-tools-design.md §2.1). The research's other
// cap, about 25k tokens, is the 50 KiB cap for practical purposes (a token
// is two to four bytes of code), so only the bytes are counted.
const (
	readLines = 2000
	readBytes = 50 << 10
	lineChars = 2000
	// noticeRoom is kept free under readBytes for the notice.
	noticeRoom = 160
)

// The bounds of a read, for a caller that states them.
const (
	MaxReadLines = readLines
	MaxReadBytes = readBytes
	MaxLineChars = lineChars
)

// ReadArgs are read's arguments: Offset is the first line, 1-based (0 is
// 1), Limit the lines (0 is 2000).
type ReadArgs struct {
	Path          string
	Offset, Limit int
}

// ReadResult is what a read showed.
type ReadResult struct {
	// Path is root-relative.
	Path string
	// Text is what the model reads: `N: text` lines and the notice when
	// capped; a directory's entries.
	Text string
	// Hash is the whole file's bytes' Hash (not only the lines shown), ""
	// for a directory: what the workspace records as shown.
	Hash string
	// Lines is the file's total lines; From and To the lines shown; Next
	// the offset to continue from when capped, 0 when the file ended.
	Lines    int
	From, To int
	Next     int
	Dir      bool
	// Notice is the last line of Text when the read was capped: the line
	// that says which lines are shown and where to go on. A caller that
	// states those facts itself takes it off the end of Text.
	Notice string
	// Image is set for an image file when Options.Images.
	Image *Image
}

// Image is an image file's content, read whole.
type Image struct {
	Mime string
	Data []byte
}

// Read reads a file as numbered lines, bounded (2,000 lines, 50 KiB, a line
// cut at 2,000 characters), or a directory's entries, or an image when the
// model carries images. A missing file names the nearest paths.
func (t *Tree) Read(ctx context.Context, a ReadArgs) (ReadResult, error) {
	if err := ctx.Err(); err != nil {
		return ReadResult{}, fault.Unavailable("the read was cancelled", err)
	}
	if a.Offset < 0 || a.Limit < 0 {
		return ReadResult{}, fault.Invalid("offset and limit are 0 or more (offset is 1-based; leave both out to read from the top)",
			fault.FieldDetail("offset", "min", "0 or more"))
	}
	abs, rel, err := t.Resolve(a.Path, false)
	if err != nil {
		return ReadResult{}, err
	}
	b, fi, err := t.load(abs, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return ReadResult{}, t.missing(ctx, a.Path, rel)
	}
	if err != nil {
		return ReadResult{}, err
	}
	if fi.IsDir() {
		return t.readDir(abs, rel)
	}
	if mime := imageMime(b); mime != "" {
		if !t.o.Images {
			return ReadResult{}, fault.New("req.invalid.image", fmt.Sprintf(
				"%s is an image (%s), and this model cannot see images; describe what you need from it to a person, or use the shell to read its metadata", rel, mime))
		}
		return ReadResult{Path: rel, Text: fmt.Sprintf("%s: an image, %s, %d bytes\n", rel, mime, len(b)),
			Hash: Hash(b), Image: &Image{Mime: mime, Data: b}}, nil
	}
	if binary(b) {
		return ReadResult{}, fault.New("req.invalid.binary_file", fmt.Sprintf(
			"%s is a binary file (a NUL byte in its first 8 KiB); use the shell (file, xxd, strings) to inspect it", rel))
	}
	return ReadBytes(rel, b, a)
}

// ReadBytes shows b, named name, as Read shows a text file: numbered lines
// from a.Offset up to a.Limit and the read's caps, the notice past them
// (a.Path is not read). The coding module shows a stored output (a
// command's whole output, by its handle) through it.
func ReadBytes(name string, b []byte, a ReadArgs) (ReadResult, error) {
	if a.Offset < 0 || a.Limit < 0 {
		return ReadResult{}, fault.Invalid("offset and limit are 0 or more (offset is 1-based; leave both out to read from the top)",
			fault.FieldDetail("offset", "min", "0 or more"))
	}
	rel := name
	r := ReadResult{Path: rel, Hash: Hash(b)}
	ls := textLines(b)
	r.Lines = len(ls)
	if len(ls) == 0 {
		r.Text = "(the file is empty)\n"
		return r, nil
	}
	from := a.Offset
	if from == 0 {
		from = 1
	}
	if from > len(ls) {
		return ReadResult{}, fault.Invalid(fmt.Sprintf("offset %d is past the end: %s has %d lines; read from an offset of 1 to %d",
			from, rel, len(ls), len(ls)), fault.FieldDetail("offset", "max", fmt.Sprint(len(ls))))
	}
	limit := a.Limit
	if limit == 0 {
		limit = readLines
	}
	end := min(from-1+limit, len(ls))
	shown := make([]string, 0, end-from+1)
	for _, l := range ls[from-1 : end] {
		shown = append(shown, cutLine(l))
	}
	// The numbers' width is the last shown line's, so a line's rendered size
	// is known before it is kept.
	w := len(fmt.Sprint(end))
	size, n := 0, 0
	for _, l := range shown {
		ln := w + 2 + len(l) + 1
		if size+ln > readBytes-noticeRoom && n > 0 {
			break
		}
		size += ln
		n++
	}
	r.From, r.To = from, from+n-1
	var text strings.Builder
	for i, l := range shown[:n] {
		fmt.Fprintf(&text, "%*d: %s\n", w, from+i, l)
	}
	if r.To < len(ls) {
		r.Next = r.To + 1
		r.Notice = fmt.Sprintf("[showing lines %d-%d of %d; continue with offset=%d]\n", r.From, r.To, len(ls), r.Next)
		text.WriteString(r.Notice)
	}
	r.Text = text.String()
	return r, nil
}

// cutLine cuts a line past 2,000 characters, with the marker.
func cutLine(l string) string {
	if utf8.RuneCountInString(l) <= lineChars {
		return l
	}
	n := 0
	for i := range l {
		if n == lineChars {
			return l[:i] + fmt.Sprintf(" … [line cut at %d characters]", lineChars)
		}
		n++
	}
	return l
}

// readDir lists a directory's entries, a deny_read one and .git left out.
func (t *Tree) readDir(abs, rel string) (ReadResult, error) {
	entries, err := os.ReadDir(abs)
	if err != nil {
		return ReadResult{}, fault.Unavailable(fmt.Sprintf("the directory %s could not be listed", rel), err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s/ (a directory; list shows its tree)\n", rel)
	shown := 0
	for _, e := range entries {
		p := path.Join(rel, e.Name())
		if _, denied := t.denied(p); denied || t.underGit(p) {
			continue
		}
		shown++
		if e.IsDir() {
			fmt.Fprintf(&b, "%s/\n", e.Name())
			continue
		}
		var size int64
		if fi, err := e.Info(); err == nil {
			size = fi.Size()
		}
		fmt.Fprintf(&b, "%s (%d bytes)\n", e.Name(), size)
	}
	if shown == 0 {
		b.WriteString("(empty)\n")
	}
	return ReadResult{Path: rel, Text: b.String(), Dir: true}, nil
}

// imageMime names an image's type by its magic bytes: png, jpeg, gif, webp.
func imageMime(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "image/gif"
	case len(b) >= 12 && bytes.HasPrefix(b, []byte("RIFF")) && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

// missing is not_found.file with up to three nearest paths from the file
// list: by base-name distance first, then the whole path's.
func (t *Tree) missing(ctx context.Context, given, rel string) error {
	near := t.nearest(ctx, rel, 3)
	reason := fmt.Sprintf("no file at %s", rel)
	if len(near) > 0 {
		reason += fmt.Sprintf("; the nearest paths are %s. Read one of them, or find the file with glob", strings.Join(near, ", "))
	} else {
		reason += "; find the file with glob or list"
	}
	e := fault.New("not_found.file", reason)
	for _, p := range near {
		e = e.WithDetails(fault.Detail{Field: "path", Code: "nearest", Message: "a nearby path", Value: p})
	}
	return e
}

func (t *Tree) nearest(ctx context.Context, rel string, n int) []string {
	list, err := t.visible(ctx)
	if err != nil {
		return nil
	}
	type cand struct {
		path       string
		base, full int
	}
	want, wantBase := strings.ToLower(rel), strings.ToLower(path.Base(rel))
	cands := make([]cand, 0, len(list))
	for _, p := range list {
		lp := strings.ToLower(p)
		cands = append(cands, cand{p, distance(wantBase, path.Base(lp)), distance(want, lp)})
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.base != b.base {
			return a.base < b.base
		}
		if a.full != b.full {
			return a.full < b.full
		}
		return a.path < b.path
	})
	var out []string
	for _, c := range cands {
		if len(out) == n {
			break
		}
		// A base name with nothing in common is no suggestion.
		if c.base >= max(utf8.RuneCountInString(wantBase), 1) {
			break
		}
		out = append(out, c.path)
	}
	return out
}

// distance is the Levenshtein distance between two strings, by rune.
func distance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
