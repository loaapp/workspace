package files

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// The grep's modes and caps (docs/coding-tools-design.md §2.6).
const (
	GrepFiles   = "files"
	GrepContent = "content"
	GrepCount   = "count"

	grepDefault = 100
	grepMax     = 500
	grepLine    = 2 << 10
)

// GrepArgs are grep's arguments: Pattern is RE2 (Go's regexp), searched
// under Path, in files whose base name or path matches the Include glob;
// Mode is files (the default), content or count; at most Limit items (0
// is 100) from Offset (0-based).
type GrepArgs struct {
	Pattern, Path, Include, Mode string
	Limit, Offset                int
	// ContentCap, when it is more than 0, is the most matching lines a
	// search in content mode shows at all: past it the result is each file
	// with its count, as files mode gives them, and ByFile says so. A search
	// that matches that much is narrowed before its lines are worth reading.
	ContentCap int
}

// GrepResult is a page of items; Total is every item, Next the offset of
// the next page (0 when this one is the last).
type GrepResult struct {
	Text      string
	Items     []GrepItem
	Total     int
	Truncated bool
	Next      int
	// Matches is every matching line, and Files every file with one,
	// whatever the mode and the page. Skipped is how many files were not
	// searched because they are not text or are past the size the file
	// operations read. ByFile says a content search passed its ContentCap and
	// the items are files with their counts.
	Matches int
	Files   int
	Skipped int
	ByFile  bool
}

// GrepItem is one item: a file with its count (files, count) or one
// matching line (content).
type GrepItem struct {
	Path  string
	Line  int
	Text  string
	Count int
}

// Grep searches the file list's text files for a regular expression. Binary
// files, files over 20 MiB, a deny_read path and anything under .git are
// never searched; a file that resolves outside the root is skipped.
func (t *Tree) Grep(ctx context.Context, a GrepArgs) (GrepResult, error) {
	if a.Pattern == "" {
		return GrepResult{}, fault.Invalid("pattern is required: a regular expression (RE2, Go's regexp)",
			fault.FieldDetail("pattern", "required", "a regular expression"))
	}
	mode := a.Mode
	if mode == "" {
		mode = GrepFiles
	}
	if mode != GrepFiles && mode != GrepContent && mode != GrepCount {
		return GrepResult{}, fault.Invalid(fmt.Sprintf("mode %q is not one of files, content or count", a.Mode),
			fault.FieldDetail("mode", "enum", "files, content or count"))
	}
	if a.Offset < 0 {
		return GrepResult{}, fault.Invalid("offset is 0 or more", fault.FieldDetail("offset", "min", "0 or more"))
	}
	limit, err := capLimit(a.Limit, grepDefault, grepMax)
	if err != nil {
		return GrepResult{}, err
	}
	re, err := regexp.Compile(a.Pattern)
	if err != nil {
		return GrepResult{}, fault.New("req.invalid.pattern", fmt.Sprintf(
			"the pattern is not valid RE2 (Go's regexp: no lookaround, no backreferences): %v; rewrite it, or escape the special characters for a literal search", err)).
			WithDetails(fault.FieldDetail("pattern", "re2", err.Error()))
	}
	var include *regexp.Regexp
	if a.Include != "" {
		include, err = compileGlob(strings.TrimPrefix(a.Include, "/"), false, !strings.Contains(a.Include, "/"))
		if err != nil {
			return GrepResult{}, fault.New("req.invalid.pattern", fmt.Sprintf("the include glob %q does not parse: %v", a.Include, err)).
				WithDetails(fault.FieldDetail("include", "glob", err.Error()))
		}
	}
	base, err := t.dir(ctx, a.Path)
	if err != nil {
		return GrepResult{}, err
	}
	list, err := t.visible(ctx)
	if err != nil {
		return GrepResult{}, err
	}
	var items, byFile []GrepItem
	matches, files, skipped := 0, 0, 0
	for _, p := range under(list, base) {
		if err := ctx.Err(); err != nil {
			return GrepResult{}, fault.Unavailable("the search was cancelled", err)
		}
		if include != nil && !include.MatchString(relTo(p, base)) {
			continue
		}
		abs, rel, err := t.Resolve(p, false)
		if err != nil {
			continue
		}
		b, fi, err := t.load(abs, rel)
		if err != nil {
			if fault.HasCode(err, "req.invalid.file_too_large") {
				skipped++
			}
			continue
		}
		if fi.IsDir() {
			continue
		}
		if binary(b) {
			skipped++
			continue
		}
		count := 0
		for i, l := range textLines(b) {
			if !re.MatchString(l) {
				continue
			}
			count++
			if mode == GrepContent {
				items = append(items, GrepItem{Path: rel, Line: i + 1, Text: cutBytes(l, grepLine)})
			}
		}
		if count == 0 {
			continue
		}
		matches += count
		files++
		if mode != GrepContent {
			items = append(items, GrepItem{Path: rel, Count: count})
		} else if a.ContentCap > 0 {
			byFile = append(byFile, GrepItem{Path: rel, Count: count})
		}
	}
	over := mode == GrepContent && a.ContentCap > 0 && matches > a.ContentCap
	if over {
		items, mode = byFile, GrepFiles
	}
	if mode == GrepFiles {
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].Count != items[j].Count {
				return items[i].Count > items[j].Count
			}
			return items[i].Path < items[j].Path
		})
	}
	r := GrepResult{Total: len(items), Matches: matches, Files: files, Skipped: skipped, ByFile: over}
	if a.Offset < len(items) {
		end := min(a.Offset+limit, len(items))
		r.Items = items[a.Offset:end]
		if end < len(items) {
			r.Next, r.Truncated = end, true
		}
	}
	var b strings.Builder
	for _, it := range r.Items {
		switch mode {
		case GrepFiles:
			fmt.Fprintf(&b, "%s (%d)\n", it.Path, it.Count)
		case GrepContent:
			fmt.Fprintf(&b, "%s:%d: %s\n", it.Path, it.Line, it.Text)
		case GrepCount:
			fmt.Fprintf(&b, "%s: %d\n", it.Path, it.Count)
		}
	}
	switch {
	case r.Total == 0:
		fmt.Fprintf(&b, "no matches for %s\n", a.Pattern)
	case mode == GrepCount:
		fmt.Fprintf(&b, "total: %d matches in %d files\n", matches, files)
	case a.Offset >= r.Total:
		fmt.Fprintf(&b, "[offset %d is past the last of %d items]\n", a.Offset, r.Total)
	}
	if over {
		fmt.Fprintf(&b, "[%d lines match in %d files, past the %d a search shows: these are the files with their counts; narrow with path, include or a more specific pattern]\n",
			matches, files, a.ContentCap)
	}
	if r.Truncated {
		fmt.Fprintf(&b, "[showing items %d-%d of %d; continue with offset=%d, or narrow with path, include or a more specific pattern]\n",
			a.Offset+1, r.Next, r.Total, r.Next)
	}
	r.Text = b.String()
	return r, nil
}

// cutBytes cuts a line past n bytes, on a rune boundary, with the marker.
func cutBytes(l string, n int) string {
	if len(l) <= n {
		return l
	}
	i := n
	for i > 0 && !utf8Start(l[i]) {
		i--
	}
	return l[:i] + " … [line cut at 2 KiB]"
}

func utf8Start(c byte) bool { return c&0xC0 != 0x80 }
