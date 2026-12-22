// Package files is the coding module's file operations over one work tree
// (docs/coding-tools-design.md §2.1 to §2.6): read, write, edit, list, glob
// and grep, and the path rule every one of them applies first (§3 "Paths"):
// a path resolves inside the root or is refused, the protected list is never
// written, a deny_read path is never read, written or shown. Every result is
// bounded and says how to narrow; every failure is a *fault.Error whose
// reason is written for the model that reads it, so it says what to do next.
//
// It imports domain and the standard library only. It holds no clock, no
// ids and no randomness: the caller hands it the file list (the
// gitignore-aware set) and the check runner.
package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode"

	"github.com/loaapp/workspace/engine/fault"
)

// Options open a Tree.
type Options struct {
	// Root is the clone's work tree, an absolute path.
	Root string
	// DenyRead are globs (gitignore-like: `*.pem`, `secrets/**`, `.env*`) the
	// operations may not read, write or create, added to the built-in list
	// (DefaultDenyRead). A glob without a `/` matches a base name at any
	// depth (any segment of the path, so a denied directory denies what is
	// under it); one with a `/` matches the root-relative path or a
	// directory above it.
	DenyRead []string
	// Protected are names of files and directories no operation writes, at
	// any depth, beside the built-in list (ProtectedNames): the embedder's
	// own, each with why, as a refusal says it ("": the owner protects it).
	Protected map[string]string
	// Files lists the work tree's files, root-relative with `/` separators,
	// the gitignore-aware set (the caller runs `git ls-files -co
	// --exclude-standard`). nil: a walk of every file under Root but `.git`.
	// list, glob and grep read it, and a miss's nearest paths; read and
	// write do not.
	Files func(ctx context.Context) ([]string, error)
	// Ignored lists what the work tree's ignore rules leave out of Files,
	// root-relative, a directory that is ignored whole named once (the caller
	// runs `git ls-files -o -i --exclude-standard --directory`). nil: nothing
	// is known to be ignored. list counts them, so that a caller is told
	// something is there that it was not shown.
	Ignored func(ctx context.Context) ([]string, error)
	// Checks are coding.check.<language> by language ("go", "python",
	// "typescript", ...); Check runs one. A language with a command and no
	// Check refuses the edit with "unavailable.check".
	Checks map[string]string
	Check  CheckRunner
	// Images says the asking model carries images (read returns an image).
	Images bool
	// Quota is the bytes the work tree may hold (0: no limit); a write or
	// edit that would pass it is refused ("conflict.quota").
	Quota int64
	// Journal is the change set's lock and receipts (change.go), which the
	// engine hands in. Nil: no lock is taken and no receipt kept.
	Journal Journal
	// Disk is what a change does to the filesystem. Nil: the machine's
	// (OSDisk). A test hands in one that fails where it says.
	Disk Disk
	// Verified, when set, is told when a change has been verified and is
	// about to be held and applied (change), with the paths it names: for a
	// test that writes one of them in between, as a command may.
	Verified func(paths []string)
}

// CheckRunner runs a check command on a candidate file content: path is
// root-relative, abs the file the candidate was written to (a temporary file
// beside the real one, removed after); ok false rejects the edit with output.
type CheckRunner func(ctx context.Context, command, language, abs, path string) (ok bool, output string, err error)

// Tree is one work tree's file operations, opened over its root. It holds
// no state between calls beyond its options: what a workspace was shown is
// the caller's to keep (the hashes in the results).
type Tree struct {
	o    Options
	root string
	// fold is a case-insensitive volume: paths compare case-folded.
	fold bool
	deny []denyRule
	// disk is what a change does to the filesystem (apply.go).
	disk Disk
}

// The caps (docs/coding-tools-design.md §2).
const (
	// maxFileBytes is the largest file read, written or searched.
	maxFileBytes = 20 << 20
	// sniffBytes is how much of a file is looked at for a NUL.
	sniffBytes = 8 << 10
)

// MaxFileBytes is the largest file read, written or searched, for an
// embedder that reads a file of the tree beside the Tree's own reads.
const MaxFileBytes = maxFileBytes

// DefaultDenyRead is the built-in deny_read list every Tree applies before
// Options.DenyRead: environment files, keys and certificates.
func DefaultDenyRead() []string { return []string{".env*", "*.pem", "*.key", "id_*"} }

// Open opens a Tree over o.Root, refused (req.invalid) unless the root is an
// absolute path to an existing directory or a deny_read glob does not parse.
func Open(o Options) (*Tree, error) {
	if !filepath.IsAbs(o.Root) {
		return nil, fault.Invalid(fmt.Sprintf("the work tree's root %q is not an absolute path", o.Root),
			fault.FieldDetail("root", "absolute", "an absolute path"))
	}
	root, err := filepath.EvalSymlinks(filepath.Clean(o.Root))
	if err != nil {
		return nil, fault.Invalid(fmt.Sprintf("the work tree's root %q does not exist", o.Root),
			fault.FieldDetail("root", "exists", "an existing directory"))
	}
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() {
		return nil, fault.Invalid(fmt.Sprintf("the work tree's root %q is not a directory", o.Root),
			fault.FieldDetail("root", "directory", "an existing directory"))
	}
	return build(o, root, caseInsensitive(root, fi))
}

// build is Open past the root's checks, with the volume's case folding
// decided: the deny rules are compiled with it, so a Tree folds everywhere
// or nowhere.
func build(o Options, root string, fold bool) (*Tree, error) {
	t := &Tree{o: o, root: root, fold: fold, disk: o.Disk}
	if t.disk == nil {
		t.disk = OSDisk{}
	}
	for _, g := range append(DefaultDenyRead(), o.DenyRead...) {
		r, err := compileDeny(g, t.fold)
		if err != nil {
			return nil, fault.Invalid("a deny_read glob does not parse: "+err.Error(),
				fault.FieldDetail("deny_read", "glob", "a glob the engine reads"))
		}
		t.deny = append(t.deny, r)
	}
	return t, nil
}

// caseInsensitive stats the root under a case-swapped name: the deepest
// component with a letter in it, its case swapped, naming the same
// directory is a case-insensitive volume.
func caseInsensitive(root string, fi os.FileInfo) bool {
	for p := root; ; p = filepath.Dir(p) {
		base := filepath.Base(p)
		swapped := swapCase(base)
		if swapped != base {
			rest, _ := filepath.Rel(p, root)
			other, err := os.Stat(filepath.Join(filepath.Dir(p), swapped, rest))
			return err == nil && os.SameFile(fi, other)
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

func swapCase(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, s)
}

// Hash is a content's hash as the operations show it: "sha256:" and hex.
func Hash(content []byte) string {
	s := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(s[:])
}

// LanguageOf names a path's language by its extension (go, python,
// typescript, javascript, rust, ruby, java, shell, ...), "" when unknown:
// the key of Options.Checks.
func LanguageOf(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".go":
		return "go"
	case ".py", ".pyi":
		return "python"
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".rs":
		return "rust"
	case ".rb":
		return "ruby"
	case ".java":
		return "java"
	case ".kt", ".kts":
		return "kotlin"
	case ".sh", ".bash", ".zsh":
		return "shell"
	case ".c", ".h":
		return "c"
	case ".cc", ".cpp", ".cxx", ".hpp", ".hh":
		return "cpp"
	case ".cs":
		return "csharp"
	case ".swift":
		return "swift"
	case ".php":
		return "php"
	case ".scala":
		return "scala"
	case ".lua":
		return "lua"
	case ".ex", ".exs":
		return "elixir"
	case ".hs":
		return "haskell"
	case ".json":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".toml":
		return "toml"
	case ".sql":
		return "sql"
	case ".md":
		return "markdown"
	case ".css", ".scss":
		return "css"
	case ".html", ".htm":
		return "html"
	case ".vue":
		return "vue"
	case ".svelte":
		return "svelte"
	case ".tf":
		return "terraform"
	case ".proto":
		return "protobuf"
	}
	return ""
}

// files is the work tree's file list, root-relative with `/` separators,
// without anything under .git: Options.Files, or a walk of the root.
func (t *Tree) files(ctx context.Context) ([]string, error) {
	var list []string
	if t.o.Files != nil {
		got, err := t.o.Files(ctx)
		if err != nil {
			if de := fault.As(err); de != nil {
				return nil, de
			}
			return nil, fault.Unavailable("the work tree's file list could not be read; try again", err)
		}
		list = got
	} else {
		err := filepath.WalkDir(t.root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				if d.Name() == ".git" && p != t.root {
					return filepath.SkipDir
				}
				return nil
			}
			rel, _ := filepath.Rel(t.root, p)
			list = append(list, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			return nil, fault.Unavailable("the walk of the work tree was cut short", err)
		}
	}
	out := make([]string, 0, len(list))
	for _, p := range list {
		p = path.Clean(filepath.ToSlash(p))
		if p == "." || strings.HasPrefix(p, "../") || p == ".." || path.IsAbs(p) || t.underGit(p) {
			continue
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// visible is the file list without what a search may never show: a
// deny_read path (anything under .git is already gone).
func (t *Tree) visible(ctx context.Context) ([]string, error) {
	list, err := t.files(ctx)
	if err != nil {
		return nil, err
	}
	out := list[:0]
	for _, p := range list {
		if _, denied := t.denied(p); !denied {
			out = append(out, p)
		}
	}
	return out, nil
}

// under keeps the paths at or below base ("." is everything), base
// root-relative.
func under(list []string, base string) []string {
	if base == "." || base == "" {
		return list
	}
	var out []string
	for _, p := range list {
		if p == base || strings.HasPrefix(p, base+"/") {
			out = append(out, p)
		}
	}
	return out
}

// opened is a file opened with the last component never followed and
// checked again after the open: the descriptor and a stat of the resolved
// path are the same file, and it has no other names.
func (t *Tree) open(abs, rel string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, t.outside(rel, "it became a symbolic link while it was opened")
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		return nil, nil, fault.Unavailable(fmt.Sprintf("%s could not be opened", rel), err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, fault.Unavailable(fmt.Sprintf("%s could not be read", rel), err)
	}
	si, err := os.Stat(abs)
	if err != nil || !os.SameFile(fi, si) {
		f.Close()
		return nil, nil, t.outside(rel, "it changed while it was opened")
	}
	if hardLinked(fi) {
		f.Close()
		return nil, nil, t.hardLink(rel)
	}
	return f, fi, nil
}

// load reads a file's whole content through open, refusing one too large.
func (t *Tree) load(abs, rel string) ([]byte, os.FileInfo, error) {
	f, fi, err := t.open(abs, rel)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	if fi.IsDir() {
		return nil, fi, nil
	}
	if fi.Size() > maxFileBytes {
		return nil, fi, tooLarge(rel, fi.Size())
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, fi, fault.Unavailable(fmt.Sprintf("%s could not be read", rel), err)
	}
	if len(b) > maxFileBytes {
		return nil, fi, tooLarge(rel, int64(len(b)))
	}
	return b, fi, nil
}

func tooLarge(rel string, size int64) error {
	return fault.New("req.invalid.file_too_large", fmt.Sprintf(
		"%s is %d bytes, past the 20 MiB the file tools read; use the shell (head, tail, sed -n) to look at a part of it", rel, size))
}

func hardLinked(fi os.FileInfo) bool {
	if !fi.Mode().IsRegular() {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && uint64(st.Nlink) > 1
}

// binary is a NUL byte in the first 8 KiB.
func binary(b []byte) bool {
	if len(b) > sniffBytes {
		b = b[:sniffBytes]
	}
	for _, c := range b {
		if c == 0 {
			return true
		}
	}
	return false
}

// textLines splits content into its lines without their endings (a "\r"
// before the "\n" dropped too); a final newline ends the last line rather
// than starting an empty one.
func textLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	s := strings.TrimSuffix(string(b), "\n")
	ls := strings.Split(s, "\n")
	for i, l := range ls {
		ls[i] = strings.TrimSuffix(l, "\r")
	}
	return ls
}

// numbered renders lines as `N: text`, the numbers right-aligned to the
// widest, first being the first line's number.
func numbered(ls []string, first int) string {
	return numberedWidth(ls, first, len(fmt.Sprint(first+len(ls)-1)))
}

// numberedWidth is numbered with the numbers' width given.
func numberedWidth(ls []string, first, w int) string {
	var b strings.Builder
	for i, l := range ls {
		fmt.Fprintf(&b, "%*d: %s\n", w, first+i, l)
	}
	return b.String()
}

// Folds says the tree's volume is case-insensitive (paths compare
// case-folded): the sandbox's profile folds its names the same way.
func (t *Tree) Folds() bool { return t.fold }
