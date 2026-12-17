package files

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// The list's caps (docs/coding-tools-design.md §2.4).
const (
	listDepth   = 2
	listEntries = 500
)

// MaxListEntries is the most entries one list returns.
const MaxListEntries = listEntries

// ListArgs are list's arguments: the tree from Path (the root when ""),
// Depth levels deep (0 is 2); the entries from Offset (0-based), at most
// Limit (0, or more than 500, is 500).
type ListArgs struct {
	Path          string
	Depth         int
	Offset, Limit int
}

// ListResult is a page of the tree, at most 500 entries (Truncated when
// more follow). Total is every entry there is, Next the offset of the next
// page (0 when this one is the last), and Ignored how many paths the ignore
// rules left out under Path, a directory ignored whole counted once.
type ListResult struct {
	Text      string
	Entries   []Entry
	Truncated bool
	Total     int
	Next      int
	Ignored   int
}

// Entry is one listed path, root-relative: a directory, or a file with its
// size.
type Entry struct {
	Path string
	Dir  bool
	Size int64
	// Executable says a file may be run.
	Executable bool
}

// List is a tree of the file list from the root or Path: directories are
// those that hold a listed file, so it is gitignore-aware when the file
// list is. A deny_read path and anything under .git never appear.
func (t *Tree) List(ctx context.Context, a ListArgs) (ListResult, error) {
	if a.Depth < 0 {
		return ListResult{}, fault.Invalid("depth is 0 or more (leave it out for 2)", fault.FieldDetail("depth", "min", "0 or more"))
	}
	if a.Offset < 0 {
		return ListResult{}, fault.Invalid("offset is 0 or more", fault.FieldDetail("offset", "min", "0 or more"))
	}
	limit, err := capLimit(a.Limit, listEntries, listEntries)
	if err != nil {
		return ListResult{}, err
	}
	depth := a.Depth
	if depth == 0 {
		depth = listDepth
	}
	base, err := t.dir(ctx, a.Path)
	if err != nil {
		return ListResult{}, err
	}
	list, err := t.visible(ctx)
	if err != nil {
		return ListResult{}, err
	}
	seen := make(map[string]bool)
	var entries []Entry
	for _, p := range under(list, base) {
		r := relTo(p, base)
		if p == base {
			r = ""
		}
		segs := strings.Split(r, "/")
		if r == "" {
			segs = nil
		}
		prefix := base
		if prefix == "." {
			prefix = ""
		}
		for i := 0; i < len(segs)-1 && i < depth; i++ {
			prefix = join(prefix, segs[i])
			if !seen[prefix] {
				seen[prefix] = true
				entries = append(entries, Entry{Path: prefix, Dir: true})
			}
		}
		if len(segs) <= depth {
			fi, err := os.Lstat(t.abs(p))
			if err != nil {
				continue
			}
			entries = append(entries, Entry{Path: p, Size: fi.Size(), Executable: fi.Mode().IsRegular() && fi.Mode()&0o111 != 0})
		}
	}
	// Segment by segment, so a/b sorts before a-b (tree order).
	sort.Slice(entries, func(i, j int) bool {
		return strings.ReplaceAll(entries[i].Path, "/", "\x00") < strings.ReplaceAll(entries[j].Path, "/", "\x00")
	})
	total := len(entries)
	r := ListResult{Total: total}
	entries = entries[min(a.Offset, total):]
	if len(entries) > limit {
		entries, r.Truncated = entries[:limit], true
		r.Next = a.Offset + limit
	}
	r.Entries = entries
	if t.o.Ignored != nil {
		ignored, err := t.o.Ignored(ctx)
		if err != nil {
			return ListResult{}, err
		}
		for _, p := range ignored {
			p = strings.TrimSuffix(p, "/")
			if _, denied := t.denied(p); denied || t.underGit(p) {
				continue
			}
			if base == "." || p == base || strings.HasPrefix(p, base+"/") {
				r.Ignored++
			}
		}
	}
	var b strings.Builder
	if base != "." {
		fmt.Fprintf(&b, "%s/\n", base)
	}
	baseDepth := 0
	if base != "." {
		baseDepth = strings.Count(base, "/") + 1
	}
	for _, e := range entries {
		level := strings.Count(e.Path, "/") - baseDepth
		name := e.Path[strings.LastIndex(e.Path, "/")+1:]
		indent := strings.Repeat("  ", level)
		if base != "." {
			indent += "  "
		}
		if e.Dir {
			fmt.Fprintf(&b, "%s%s/\n", indent, name)
		} else {
			fmt.Fprintf(&b, "%s%s (%d bytes)\n", indent, name, e.Size)
		}
	}
	switch {
	case total == 0:
		b.WriteString("(no files)\n")
	case r.Truncated:
		fmt.Fprintf(&b, "[showing %d of %d entries; narrow with path, or a smaller depth, or find files with glob]\n", len(entries), total)
	}
	r.Text = b.String()
	return r, nil
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	return a + "/" + b
}
