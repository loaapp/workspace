package toolset

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/tool"
)

// The tools that list: list, glob, grep and outline. Each pages by a cursor
// (docs/workspace-1.md §3.5).

// A cursor is opaque to a caller and good for the engine's life: it holds
// the engine's epoch and how far into the list the next page begins. The
// lists are made afresh at each call, so a cursor is a place in an order and
// not a held result: a file made between two pages may move what a page
// holds, and never makes a cursor wrong.

const cursorMark = "w1"

func (s *server) cursor(offset int) string {
	if offset <= 0 {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString([]byte(cursorMark + "\x00" + s.e.Epoch() + "\x00" + strconv.Itoa(offset)))
}

// offset reads a cursor a caller sent to the tool named name: 0 for none,
// and req.invalid.cursor for one that is not this engine's.
func (s *server) offset(name, cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	bad := func(why string) error {
		return &tool.Refusal{Code: contract.CodeCursor, Reason: "the cursor " + why, Now: "nothing was listed",
			Next: "call " + name + " again with the same arguments and no cursor, and page from the start", Retry: tool.RetryNo,
			Details: map[string]any{"field": "cursor"}}
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, bad("is not one this server made")
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 3 || parts[0] != cursorMark {
		return 0, bad("is not one this server made")
	}
	n, err := strconv.Atoi(parts[2])
	if err != nil || n <= 0 {
		return 0, bad("is not one this server made")
	}
	if parts[1] != s.e.Epoch() {
		return 0, bad("is from an earlier life of this workspace's engine, which has restarted since")
	}
	return n, nil
}

// ---- list ---------------------------------------------------------------------------------------

type listEntry struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	Size *int64 `json:"size,omitempty"`
	// Executable is said, true, of a file that may be run.
	Executable bool `json:"executable,omitempty"`
}

type listResult struct {
	Path       string      `json:"path"`
	Entries    []listEntry `json:"entries"`
	Total      int         `json:"total"`
	Ignored    int         `json:"ignored"`
	Cut        bool        `json:"cut"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

func (s *server) listTool() tool.Tool {
	def := contract.List()
	def.Description = fmt.Sprintf("Lists what is under a directory of the workspace, to a depth (default %d), as entries sorted by path: each a file with its size, or a directory. "+
		"Use it in place of ls and tree to see how the work is laid out. Paths that git ignores (build output, dependencies) are left out, and `ignored` says how many, "+
		"so you know something is there; paths the workspace's configuration hides and `.git` never appear (a name that starts with a dot is listed like any other). At most %d entries a page: when `cut` is true, call again with `cursor` set to `next_cursor`. "+
		"To find files by name use glob; by content, grep.", contract.ListDepth, files.MaxListEntries)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Path   string `json:"path"`
		Depth  int    `json:"depth"`
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}) (*listResult, error) {
		offset, err := s.offset(def.Name, a.Cursor)
		if err != nil {
			return nil, err
		}
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		r, err := t.List(ctx, files.ListArgs{Path: a.Path, Depth: a.Depth, Offset: offset, Limit: a.Limit})
		if err != nil {
			return nil, err
		}
		st, err := t.Stat(ctx, a.Path)
		if err != nil {
			return nil, err
		}
		out := &listResult{Path: st.Path, Entries: []listEntry{}, Total: r.Total, Ignored: r.Ignored, Cut: r.Next > 0, NextCursor: s.cursor(r.Next)}
		for _, e := range r.Entries {
			le := listEntry{Path: e.Path, Kind: "dir"}
			if !e.Dir {
				size := e.Size
				le.Kind, le.Size, le.Executable = "file", &size, e.Executable
			}
			out.Entries = append(out.Entries, le)
		}
		return out, nil
	})}
}

// ---- glob ---------------------------------------------------------------------------------------

type globResult struct {
	Paths      []string `json:"paths"`
	Total      int      `json:"total"`
	Cut        bool     `json:"cut"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

func (s *server) globTool() tool.Tool {
	def := contract.Glob()
	def.Description = fmt.Sprintf("Finds files by the shape of their path: `*`, `?`, `[...]`, `**` for any number of directories, `{a,b}` for alternatives; "+
		"a pattern with no `/` matches at any depth, so `*.go` finds every Go file. Use it in place of find and ls with a wildcard. "+
		"Answers the paths, newest first then by path, %d to a page (ceiling %d), and `total`, the count of all that match. "+
		"When `cut` is true, call again with `cursor` set to `next_cursor`. What git ignores and what the workspace's configuration hides never match; a file whose name starts with a dot is a file like any other, and matches. A pattern that matches nothing is a result with no paths, not a refusal.",
		contract.GlobPage, contract.GlobCeiling)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Limit   int    `json:"limit"`
		Cursor  string `json:"cursor"`
	}) (*globResult, error) {
		offset, err := s.offset(def.Name, a.Cursor)
		if err != nil {
			return nil, err
		}
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		r, err := t.Glob(ctx, files.GlobArgs{Pattern: a.Pattern, Path: a.Path, Limit: a.Limit, Offset: offset})
		if err != nil {
			return nil, err
		}
		out := &globResult{Paths: r.Paths, Total: r.Total, Cut: r.Next > 0, NextCursor: s.cursor(r.Next)}
		if out.Paths == nil {
			out.Paths = []string{}
		}
		return out, nil
	})}
}

// ---- grep ---------------------------------------------------------------------------------------

type grepFile struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
}

type grepResult struct {
	Mode         string     `json:"mode"`
	TotalMatches int        `json:"total_matches"`
	TotalFiles   int        `json:"total_files"`
	SkippedFiles int        `json:"skipped_files"`
	Files        []grepFile `json:"files,omitempty"`
	Matches      *string    `json:"matches,omitempty"`
	TooMany      bool       `json:"too_many,omitempty"`
	Cut          bool       `json:"cut"`
	NextCursor   string     `json:"next_cursor,omitempty"`
}

func (s *server) grepTool() tool.Tool {
	def := contract.Grep()
	def.Description = fmt.Sprintf("Searches the workspace's text files for a regular expression in RE2 syntax (no backreferences, no lookaround). Use it in place of grep and rg. "+
		"`mode` is `files` (the default: each file with its count, most matches first), `count` (the totals only) or `content` (the matching lines as `path:line: text`, "+
		"each cut at %d KiB, after a header of facts and a line holding only `---`). Every mode gives `total_matches` and `total_files`. %d items to a page: when `cut` is true, "+
		"call again with `cursor` set to `next_cursor`. A content search that matches more than %d lines answers the files and their counts with `too_many` true: narrow it with "+
		"`path`, `include` or a tighter pattern. Files that are not text or are past 20 MiB are not searched (`skipped_files`); what git ignores and what the workspace's configuration hides is never searched; a file whose name starts with a dot is.",
		contract.GrepLineBytes>>10, contract.GrepPage, contract.GrepContentCap)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Include string `json:"include"`
		Mode    string `json:"mode"`
		Limit   int    `json:"limit"`
		Cursor  string `json:"cursor"`
	}) (*grepResult, error) {
		offset, err := s.offset(def.Name, a.Cursor)
		if err != nil {
			return nil, err
		}
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		mode := a.Mode
		if mode == "" {
			mode = contract.GrepFiles
		}
		if a.Limit > contract.GrepPage {
			a.Limit = contract.GrepPage
		}
		r, err := t.Grep(ctx, files.GrepArgs{Pattern: a.Pattern, Path: a.Path, Include: a.Include, Mode: mode, Limit: a.Limit, Offset: offset,
			ContentCap: contract.GrepContentCap})
		if err != nil {
			return nil, err
		}
		out := &grepResult{Mode: mode, TotalMatches: r.Matches, TotalFiles: r.Files, SkippedFiles: r.Skipped}
		if r.ByFile {
			out.Mode, out.TooMany = contract.GrepFiles, true
		}
		next := r.Next
		switch out.Mode {
		case contract.GrepCount:
			next = 0 // the totals are the whole answer: there is nothing to page
		case contract.GrepFiles:
			out.Files = []grepFile{}
			for _, it := range r.Items {
				out.Files = append(out.Files, grepFile{Path: it.Path, Count: it.Count})
			}
		case contract.GrepContent:
			// the lines of this page, held to the text one call carries: a
			// page of long lines is cut short, and the cursor says where
			var b strings.Builder
			shown := 0
			for _, it := range r.Items {
				line := fmt.Sprintf("%s:%d: %s\n", it.Path, it.Line, it.Text)
				if shown > 0 && b.Len()+len(line) > contract.TextBytes {
					break
				}
				b.WriteString(line)
				shown++
			}
			if shown < len(r.Items) {
				next = offset + shown
			}
			text := b.String()
			out.Matches = &text
		}
		out.Cut, out.NextCursor = next > 0, s.cursor(next)
		return out, nil
	})}
}

// ---- outline ------------------------------------------------------------------------------------

type outlineEntry struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Line      int    `json:"line"`
	Receiver  string `json:"receiver,omitempty"`
	Signature string `json:"signature"`
}

type outlineFile struct {
	Path string `json:"path"`
	Read string `json:"read"`
}

type outlineResult struct {
	Entries      []outlineEntry `json:"entries"`
	Files        []outlineFile  `json:"files"`
	Total        int            `json:"total"`
	FilesRead    int            `json:"files_read"`
	FilesNotRead bool           `json:"files_not_read,omitempty"`
	Cut          bool           `json:"cut"`
	NextCursor   string         `json:"next_cursor,omitempty"`
}

func (s *server) outlineTool() tool.Tool {
	def := contract.Outline()
	def.Description = fmt.Sprintf("Lists the definitions in a file, or in the code files under a directory: each with its kind, its name, its line, what it is a method of or nested in "+
		"(`receiver`), and its signature cut at %d characters. Use it to learn the shape of code before reading it, in place of grepping for `func` or `class`. "+
		"`files` says how each file was read: `parsed` exactly (Go), `scanned` by its language's shape (TypeScript, JavaScript, Vue, Svelte, Rust, Python), or by its top-level `lines` alone "+
		"(anything else), which can miss or misname a definition. %d definitions to a page: when `cut` is true, call again with `cursor` set to `next_cursor`. "+
		"A directory's outline reads at most %d code files and says so (`files_not_read`) when there are more. "+
		"`files_read` counts the files it read: one read with no definition found at its top level is counted and not listed, so no entries with `files_read` above 0 means none was found, not that nothing was looked at.",
		contract.SignatureChars, files.MaxOutlineEntries, files.MaxOutlineFiles)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Path   string `json:"path"`
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}) (*outlineResult, error) {
		offset, err := s.offset(def.Name, a.Cursor)
		if err != nil {
			return nil, err
		}
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		r, err := t.Outline(ctx, files.OutlineArgs{Path: a.Path, Offset: offset, Limit: a.Limit})
		if err != nil {
			return nil, err
		}
		out := &outlineResult{Entries: []outlineEntry{}, Files: []outlineFile{}, Total: r.Total, FilesRead: r.Files, FilesNotRead: r.Unread > 0, Cut: r.Next > 0, NextCursor: s.cursor(r.Next)}
		for _, e := range r.Entries {
			out.Entries = append(out.Entries, outlineEntry{Path: e.Path, Kind: e.Kind, Name: e.Name, Line: e.Line, Receiver: e.Parent, Signature: e.Text})
		}
		for _, src := range r.Sources {
			out.Files = append(out.Files, outlineFile{Path: src.Path, Read: src.How})
		}
		return out, nil
	})}
}
