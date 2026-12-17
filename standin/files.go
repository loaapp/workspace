package standin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// The stand-in keeps the contract's bounds (docs/workspace-1.md §3.5, §6.2).
const (
	maxReadLines = contract.ReadLines
	maxTextBytes = contract.TextBytes
	maxLineChars = contract.LineChars
)

// files are the two file tools over one root. One write is made at a time,
// so that the version a call was held to is the version it changed.
type files struct {
	root string
	mu   sync.Mutex
}

func resolveRoot(root string) (string, error) {
	if root == "" {
		return "", errors.New("standin: no root")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("standin: root: %w", err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("standin: root: %w", err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("standin: root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("standin: root %s is not a directory", real)
	}
	return real, nil
}

// resolve turns a caller's path into a real path under the root and the path
// as the caller should see it. The stand-in's rule is simpler than the
// engine's: the deepest existing parent is resolved through symbolic links and
// must still be under the root.
func (f *files) resolve(path string) (real, shown string, err error) {
	outside := &tool.Refusal{
		Code:   contract.CodePath,
		Reason: fmt.Sprintf("%q is outside the workspace", path),
		Now:    "the workspace's root is " + f.root,
		Next:   "name a path relative to the root",
		Retry:  tool.RetryNo,
	}
	if path == "" || strings.ContainsRune(path, 0) {
		return "", "", outside
	}
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(f.root, p)
	}
	p = filepath.Clean(p)
	// Resolve the deepest ancestor that exists; what is below it is taken as
	// written, which is safe because it does not exist yet.
	existing, rest := p, ""
	for {
		if _, statErr := os.Lstat(existing); statErr == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", "", outside
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	resolved, evalErr := filepath.EvalSymlinks(existing)
	if evalErr != nil {
		return "", "", outside
	}
	real = filepath.Join(resolved, rest)
	rel, relErr := filepath.Rel(f.root, real)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", outside
	}
	return real, filepath.ToSlash(rel), nil
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

type readResult struct {
	Path       string `json:"path"`
	Version    string `json:"version"`
	Lines      string `json:"lines"`
	TotalLines int    `json:"total_lines"`
	Cut        bool   `json:"cut"`
	NextOffset int    `json:"next_offset,omitempty"`
	Content    string `json:"content"`
}

// readTool is the contract's `read`, with its text form: over MCP the
// result is a header of facts and the lines (docs/workspace-1.md §3.4).
func (f *files) readTool() tool.Tool {
	def := contract.Read()
	def.Description = fmt.Sprintf("Reads a text file under the workspace's root as numbered lines (`N: text`); the number, the colon and the space are not part of the file. "+
		"Use it in place of cat, head and tail. Returns at most %d lines and %d KiB from `offset` (1-based, default 1); a longer line is cut at %d characters with a marker. "+
		"The answer is a header of facts, a line holding only `---`, then the lines. `version` is the file's version, which write needs to overwrite it; `lines` is the range shown, `0-0` for an empty file, of `total_lines`. "+
		"When `cut` is true, call again with `offset` set to `next_offset`. A missing file, a directory, a file that is not text and an offset past the end are refused, each saying what to do instead.",
		maxReadLines, maxTextBytes>>10, maxLineChars)
	return tool.Tool{
		Def: def,
		Handler: func(_ context.Context, raw json.RawMessage) (any, error) {
			var a readArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			return f.read(a)
		},
	}
}

func (f *files) read(a readArgs) (*readResult, error) {
	real, shown, err := f.resolve(a.Path)
	if err != nil {
		return nil, err
	}
	content, err := os.ReadFile(real)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, &tool.Refusal{
			Code:   contract.CodeNoFile,
			Reason: fmt.Sprintf("there is no file at %s", shown),
			Now:    "nothing was read",
			Next:   "check the path, or create the file with write",
			Retry:  tool.RetryNo,
		}
	case err != nil:
		if info, statErr := os.Stat(real); statErr == nil && info.IsDir() {
			return nil, &tool.Refusal{
				Code:    contract.CodeParams,
				Reason:  fmt.Sprintf("%s is a directory, and read takes a file", shown),
				Now:     "nothing was read; this workspace lists no tool that lists a directory",
				Next:    "run ls through standin_shell to see what is in it, then read a file there",
				Retry:   tool.RetryNo,
				Details: map[string]any{"field": "path"},
			}
		}
		return nil, err
	}
	if bytes.IndexByte(content[:min(len(content), 8<<10)], 0) >= 0 {
		return nil, &tool.Refusal{
			Code:   contract.CodeBinary,
			Reason: fmt.Sprintf("%s is not a text file", shown),
			Now:    fmt.Sprintf("it is %d bytes", len(content)),
			Next:   "inspect it with a command through standin_shell",
			Retry:  tool.RetryNo,
		}
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if len(content) == 0 {
		lines = nil
	}
	total := len(lines)
	offset := max(a.Offset, 1)
	limit := a.Limit
	if limit <= 0 || limit > maxReadLines {
		limit = maxReadLines
	}
	res := &readResult{Path: shown, Version: contract.Version(content), TotalLines: total}
	if offset > total {
		if total == 0 && offset == 1 {
			// An empty file, read from its start: no lines, and a result.
			res.Lines = "0-0"
			return res, nil
		}
		return nil, &tool.Refusal{
			Code:    contract.CodeParams,
			Reason:  fmt.Sprintf("offset %d is past the end of %s", offset, shown),
			Now:     fmt.Sprintf("the file has %d lines, at version %s", total, res.Version),
			Next:    fmt.Sprintf("read %s with an offset of at most %d", shown, max(total, 1)),
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": "offset"},
		}
	}
	var b strings.Builder
	end := offset - 1
	for i := offset; i <= total && i < offset+limit; i++ {
		line := lines[i-1]
		if r := []rune(line); len(r) > maxLineChars {
			line = string(r[:maxLineChars]) + " …[line cut]"
		}
		entry := fmt.Sprintf("%d: %s\n", i, line)
		if b.Len()+len(entry) > maxTextBytes && i > offset {
			break
		}
		b.WriteString(entry)
		end = i
	}
	res.Lines, res.Content = fmt.Sprintf("%d-%d", offset, end), b.String()
	if end < total {
		res.Cut, res.NextOffset = true, end+1
	}
	return res, nil
}

type writeArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Version string `json:"version"`
	// Executable is nil when the caller did not say.
	Executable *bool           `json:"executable"`
	Check      json.RawMessage `json:"check"`
}

// changedFile is one file a change changed, with its versions before and
// after (docs/workspace-1.md §6.3).
type changedFile struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// writeResult is write's result in the form a server without the change set
// answers (§10a): the versions, and no receipt.
type writeResult struct {
	Path       string        `json:"path"`
	Version    string        `json:"version"`
	Files      []changedFile `json:"files"`
	Bytes      int           `json:"bytes"`
	Lines      int           `json:"lines"`
	Executable bool          `json:"executable"`
}

// notOffered says, at the front of an argument's own description, that it
// is listed and not offered here: a model reads an argument's description
// where it does not read a result's (the MCP standard, rule 1.4a).
// The argument stays so that the refusal a caller meets is the contract's
// (docs/workspace-1.md §10a).
func notOffered(def tool.Def, argument string) {
	props, _ := def.Input["properties"].(map[string]any)
	arg, _ := props[argument].(map[string]any)
	if arg == nil {
		return
	}
	said, _ := arg["description"].(string)
	arg["description"] = "(Not offered here: a call that sends it is refused.) " + said
}

// writeTool is the contract's `write` in the reduced form of §10a.
func (f *files) writeTool() tool.Tool {
	def := contract.Write()
	notOffered(def, "check")
	def.Description = fmt.Sprintf("Creates a file under the workspace's root, with its parent directories, or overwrites one. Send the whole content, at most %d KiB: "+
		"a line that is only `...`, or a comment holding only `...`, stands for text left out and is refused. "+
		"To overwrite a file that exists, give `version`: the file's version from read or from the last write's result. "+
		"A file at another version is refused, and the refusal says the version it is at. To create a file, leave `version` out or give `%s`. "+
		"Content the file already holds succeeds and changes nothing, whatever `version` was given. Give `executable` true for a script or a program, false to take that away; "+
		"left out, a new file is not one that is run and an existing file keeps its mode. "+
		"The result gives the file's `version`, `bytes`, `lines` and `executable`, and in `files` its version `before` and `after` (`%s` before, for a file that was created). "+
		"This stand-in keeps no receipt of a change and nothing of what was there before, so no tool here puts a change back; "+
		"and it runs no `check` with a change: one that is sent is refused, so run the command with standin_shell after the write.",
		maxTextBytes>>10, contract.Absent, contract.Absent)
	return tool.Tool{
		Def: def,
		Handler: func(_ context.Context, raw json.RawMessage) (any, error) {
			var a writeArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			return f.write(a)
		},
	}
}

// placeholders are the lines that stand for text left out. The engine knows
// more of them; the stand-in refuses these.
var placeholders = []string{"...", "…", "// ...", "// …", "# ...", "# …", "/* ... */", "/* … */", "<!-- ... -->", "<!-- … -->", "-- ...", "; ..."}

func (f *files) write(a writeArgs) (*writeResult, error) {
	if len(a.Check) > 0 && string(a.Check) != "null" {
		return nil, &tool.Refusal{
			Code:    contract.CodeNoCheck,
			Reason:  "the stand-in does not run a check with a change, and cannot put a change back",
			Now:     "nothing was written; workspace reports checks false",
			Next:    "call write again without check, then run the command with standin_shell",
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": "check"},
		}
	}
	if len(a.Content) > maxTextBytes {
		return nil, &tool.Refusal{
			Code:    contract.CodeTooLarge,
			Reason:  fmt.Sprintf("the content is %d bytes, and one call carries at most %d", len(a.Content), maxTextBytes),
			Now:     "nothing was written",
			Next:    "write the file in parts with a command through standin_shell",
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": "content"},
		}
	}
	real, shown, err := f.resolve(a.Path)
	if err != nil {
		return nil, err
	}
	for i, line := range strings.Split(a.Content, "\n") {
		if slices.Contains(placeholders, strings.TrimSpace(line)) {
			return nil, &tool.Refusal{
				Code:    contract.CodePlaceholder,
				Reason:  fmt.Sprintf("the content's line %d (%q) stands for text left out", i+1, strings.TrimSpace(line)),
				Now:     "nothing was written",
				Next:    "send the whole content, with nothing standing for text left out",
				Retry:   tool.RetryNo,
				Details: map[string]any{"field": "content"},
			}
		}
	}
	if strings.HasPrefix(a.Content, "gitdir:") {
		return nil, &tool.Refusal{
			Code:    contract.CodeForbiddenWrite,
			Reason:  fmt.Sprintf("%s would become a gitdir: pointer file (a link to a repository), which no tool here writes", shown),
			Now:     "nothing was written",
			Next:    "make the change in another file, or ask a person to make this one",
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": "content"},
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	before, mode := contract.Absent, fs.FileMode(0o644)
	info, statErr := os.Stat(real)
	switch {
	case statErr == nil && info.IsDir():
		return nil, &tool.Refusal{
			Code:    contract.CodeParams,
			Reason:  fmt.Sprintf("%s is a directory, and write takes a file", shown),
			Now:     "nothing was written",
			Next:    "give the path of a file",
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": "path"},
		}
	case statErr == nil:
		current, err := os.ReadFile(real)
		if err != nil {
			return nil, err
		}
		before, mode = contract.Version(current), info.Mode().Perm()
	case !errors.Is(statErr, fs.ErrNotExist):
		return nil, statErr
	}
	if a.Executable != nil {
		mode = withExecutable(mode, *a.Executable)
	}
	now := contract.Version([]byte(a.Content))
	switch {
	case before == now:
		// The file holds this content already: a call sent twice is not
		// refused the second time (§3.3). Its mode is still the caller's to say.
		if mode != info.Mode().Perm() {
			if err := os.Chmod(real, mode); err != nil {
				return nil, err
			}
		}
		return f.wrote(shown, before, a.Content, mode), nil
	case before != contract.Absent && a.Version == "":
		return nil, &tool.Refusal{
			Code:    contract.CodeVersionRequired,
			Reason:  shown + " exists, and write overwrites a file only when given the version it is at",
			Now:     shown + " is at version " + before + "; nothing was written",
			Next:    fmt.Sprintf("read %s to see what it holds, then call write with version %s", shown, before),
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": "version"},
		}
	case a.Version != "" && a.Version != before:
		now := shown + " is at version " + before + "; nothing was written"
		next := fmt.Sprintf("read %s, then call write with the version read returns", shown)
		if before == contract.Absent {
			now = "nothing is at " + shown + "; its version is " + contract.Absent
			next = "call write without a version to create it, or find the file you meant"
		}
		return nil, &tool.Refusal{
			Code:    contract.CodeVersion,
			Reason:  fmt.Sprintf("%s is not at version %s", shown, a.Version),
			Now:     now,
			Next:    next,
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": "version"},
		}
	}
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		return nil, err
	}
	// Write beside the file and rename, so a reader never sees half a file.
	tmp, err := os.CreateTemp(filepath.Dir(real), ".standin-write-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(a.Content); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), real); err != nil {
		return nil, err
	}
	return f.wrote(shown, before, a.Content, mode), nil
}

// wrote is the result of a write that left content at path with mode.
func (f *files) wrote(shown, before, content string, mode fs.FileMode) *writeResult {
	lines := strings.Count(content, "\n")
	if content != "" && !strings.HasSuffix(content, "\n") {
		lines++
	}
	now := contract.Version([]byte(content))
	return &writeResult{Path: shown, Version: now, Files: []changedFile{{Path: shown, Before: before, After: now}},
		Bytes: len(content), Lines: lines, Executable: mode&0o100 != 0}
}

// withExecutable is mode with its owner's executable bit set or cleared.
func withExecutable(mode fs.FileMode, on bool) fs.FileMode {
	if on {
		return mode | 0o100
	}
	return mode &^ 0o100
}
