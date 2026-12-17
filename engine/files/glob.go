package files

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// The glob's caps (docs/coding-tools-design.md §2.5).
const (
	globDefault = 100
	globMax     = 500
)

// GlobArgs are glob's arguments: Pattern (`*`, `?`, `[...]`, `**` any
// number of segments, `{a,b}` alternatives; one without a `/` matches at
// any depth), under Path when given, at most Limit (0 is 100, at most 500).
type GlobArgs struct {
	Pattern, Path string
	Limit         int
	// Offset is how many of the matches, in their order, to pass over
	// (0-based).
	Offset int
}

// GlobResult is the matching files, root-relative, newest first (ties by
// path); Total is how many matched, Truncated that Paths stops short.
type GlobResult struct {
	Text      string
	Paths     []string
	Total     int
	Truncated bool
	// Next is the offset of the next page, 0 when this one is the last.
	Next int
}

// Glob lists the files of the file list matching a pattern, newest first.
// A deny_read path and anything under .git never appear.
func (t *Tree) Glob(ctx context.Context, a GlobArgs) (GlobResult, error) {
	if a.Pattern == "" {
		return GlobResult{}, fault.Invalid("pattern is required: a glob such as **/*.go or src/*.{ts,tsx}",
			fault.FieldDetail("pattern", "required", "a glob"))
	}
	limit, err := capLimit(a.Limit, globDefault, globMax)
	if err != nil {
		return GlobResult{}, err
	}
	re, err := compileGlob(strings.TrimPrefix(a.Pattern, "/"), false, !strings.Contains(a.Pattern, "/"))
	if err != nil {
		return GlobResult{}, fault.New("req.invalid.pattern", fmt.Sprintf("the glob %q does not parse: %v", a.Pattern, err)).
			WithDetails(fault.FieldDetail("pattern", "glob", err.Error()))
	}
	base, err := t.dir(ctx, a.Path)
	if err != nil {
		return GlobResult{}, err
	}
	list, err := t.visible(ctx)
	if err != nil {
		return GlobResult{}, err
	}
	type hit struct {
		path  string
		mtime int64
	}
	var hits []hit
	for _, p := range under(list, base) {
		if !re.MatchString(relTo(p, base)) {
			continue
		}
		fi, err := os.Lstat(t.abs(p))
		if err != nil {
			continue
		}
		hits = append(hits, hit{p, fi.ModTime().UnixNano()})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].mtime != hits[j].mtime {
			return hits[i].mtime > hits[j].mtime
		}
		return hits[i].path < hits[j].path
	})
	r := GlobResult{Total: len(hits)}
	if a.Offset < 0 {
		return GlobResult{}, fault.Invalid("offset is 0 or more", fault.FieldDetail("offset", "min", "0 or more"))
	}
	hits = hits[min(a.Offset, len(hits)):]
	if len(hits) > limit {
		hits, r.Truncated = hits[:limit], true
		r.Next = a.Offset + limit
	}
	var b strings.Builder
	for _, h := range hits {
		r.Paths = append(r.Paths, h.path)
		b.WriteString(h.path + "\n")
	}
	switch {
	case r.Total == 0:
		fmt.Fprintf(&b, "no files match %s", a.Pattern)
		if base != "." {
			fmt.Fprintf(&b, " under %s", base)
		}
		b.WriteString("\n")
	case r.Truncated:
		fmt.Fprintf(&b, "[showing %d of %d files, newest first; %d more: narrow the pattern or path, or raise limit (at most %d)]\n",
			len(hits), r.Total, r.Total-a.Offset-len(hits), globMax)
	}
	r.Text = b.String()
	return r, nil
}

// capLimit is a limit argument with its default and its ceiling.
func capLimit(n, def, max int) (int, error) {
	switch {
	case n < 0:
		return 0, fault.Invalid(fmt.Sprintf("limit %d is negative; leave it out for %d", n, def),
			fault.FieldDetail("limit", "min", "0 or more"))
	case n == 0:
		return def, nil
	case n > max:
		return max, nil
	}
	return n, nil
}

// dir resolves a search's base, root-relative ("." for the root): a
// directory, or one file.
func (t *Tree) dir(ctx context.Context, p string) (string, error) {
	abs, rel, err := t.Resolve(p, false)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", t.missing(ctx, p, rel)
	}
	return rel, nil
}

func (t *Tree) abs(rel string) string { return path.Join(t.root, rel) }

// relTo is p relative to base (both root-relative); p itself when base is
// the root, its base name when p is base.
func relTo(p, base string) string {
	if base == "." || base == "" {
		return p
	}
	if p == base {
		return path.Base(p)
	}
	return strings.TrimPrefix(p, base+"/")
}

// compileGlob compiles a glob into an anchored regular expression:
// `*` and `?` within a segment, `**` across segments, `[...]` a class
// (`[!...]` negated), `{a,b}` alternatives, `\` an escape. anyDepth lets
// it match at any depth (a leading `**/`); fold ignores case.
func compileGlob(g string, fold, anyDepth bool) (*regexp.Regexp, error) {
	body, err := globBody(g)
	if err != nil {
		return nil, err
	}
	expr := "^" + body + "$"
	if anyDepth {
		expr = "^(?:.*/)?" + body + "$"
	}
	if fold {
		expr = "(?i)" + expr
	}
	return regexp.Compile(expr)
}

func globBody(g string) (string, error) {
	var b strings.Builder
	rs := []rune(g)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch c {
		case '*':
			if i+1 < len(rs) && rs[i+1] == '*' {
				atStart := i == 0 || rs[i-1] == '/'
				for i+1 < len(rs) && rs[i+1] == '*' {
					i++
				}
				if atStart && i+1 < len(rs) && rs[i+1] == '/' {
					b.WriteString("(?:.*/)?")
					i++
				} else {
					b.WriteString(".*")
				}
				continue
			}
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		case '\\':
			if i+1 < len(rs) {
				i++
				b.WriteString(regexp.QuoteMeta(string(rs[i])))
			} else {
				b.WriteString(`\\`)
			}
		case '[':
			end := i + 1
			if end < len(rs) && (rs[end] == '!' || rs[end] == '^') {
				end++
			}
			if end < len(rs) && rs[end] == ']' {
				end++
			}
			for end < len(rs) && rs[end] != ']' {
				end++
			}
			if end >= len(rs) {
				b.WriteString(`\[`)
				continue
			}
			class := rs[i+1 : end]
			b.WriteString("[")
			if len(class) > 0 && (class[0] == '!' || class[0] == '^') {
				b.WriteString("^")
				class = class[1:]
			}
			for _, r := range class {
				if r == '\\' || r == '[' || r == ']' {
					b.WriteRune('\\')
				}
				b.WriteRune(r)
			}
			b.WriteString("]")
			i = end
		case '{':
			end, alts := braces(rs, i)
			if end < 0 {
				b.WriteString(`\{`)
				continue
			}
			b.WriteString("(?:")
			for k, alt := range alts {
				if k > 0 {
					b.WriteString("|")
				}
				s, err := globBody(alt)
				if err != nil {
					return "", err
				}
				b.WriteString(s)
			}
			b.WriteString(")")
			i = end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String(), nil
}

// braces finds the `}` closing the `{` at i and the alternatives between,
// split on the commas at their own depth; -1 when it does not close.
func braces(rs []rune, i int) (int, []string) {
	depth, start := 0, i+1
	var alts []string
	for j := i; j < len(rs); j++ {
		switch rs[j] {
		case '\\':
			j++
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return j, append(alts, string(rs[start:j]))
			}
		case ',':
			if depth == 1 {
				alts = append(alts, string(rs[start:j]))
				start = j + 1
			}
		}
	}
	return -1, nil
}

// GlobBody is glob g as the body of a regular expression over a
// `/`-separated path (no anchors, no case folding): `*` and `?` stop at a
// `/`, `**` spans directories, `{a,b}` is a group. The sandbox's Seatbelt
// profile matches the deny_read globs with it.
func GlobBody(g string) (string, error) { return globBody(g) }
