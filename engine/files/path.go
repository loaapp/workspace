package files

import (
	"errors"
	"fmt"
	"golang.org/x/text/unicode/norm"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/loaapp/workspace/engine/fault"
)

// maxLinks bounds the symbolic links a path's last component is followed
// through.
const maxLinks = 8

// Resolve is the path rule alone (docs/coding-tools-design.md §3 "Paths"):
// the absolute path and the root-relative one (`/` separators, "." for the
// root), or the refusal. A path is root-relative or absolute; it is cleaned,
// its parent (the deepest existing ancestor, for a create) resolved through
// its symbolic links, compared case-folded on a case-insensitive volume
// against the separator-terminated root; a last component that is a
// symbolic link is followed only to a target inside the root. A regular
// file with another name (a hard link) is outside. A deny_read path is
// refused for reading and writing; write also refuses the protected list
// and a bare repository's shape.
func (t *Tree) Resolve(p string, write bool) (abs, rel string, err error) {
	given := p
	if p == "" {
		p = "."
	}
	if strings.IndexByte(p, 0) >= 0 {
		return "", "", fault.New("req.invalid.path", "the path holds a NUL byte; give a plain path relative to the workspace's root")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(t.root, p)
	}
	abs, why, err := t.resolve(filepath.Clean(p), 0)
	if err != nil {
		return "", "", err
	}
	if why != "" {
		return "", "", t.outside(given, why)
	}
	rel = "."
	if abs != t.root {
		rel = filepath.ToSlash(abs[len(t.root)+1:])
	}
	// hidden wins over every other refusal, and is judged first: what a path
	// resolved to is never named by another rule's refusal (a link the caller
	// made to a hidden file, protected or not, says the path the caller gave)
	if rule, ok := t.denied(rel); ok {
		return "", "", denyError(given, rule)
	}
	if fi, err := os.Lstat(abs); err == nil && hardLinked(fi) {
		return "", "", t.hardLink(rel)
	}
	if write {
		if rel == "." {
			return "", "", fault.New("req.invalid.path", "the workspace's root is a directory, not a file; give the path of a file inside it")
		}
		// The protected list next: it is the rule that never changes.
		if why, ok := t.protected(rel); ok {
			return "", "", protectedError(rel, why)
		}
	}
	if !write {
		return abs, rel, nil
	}
	if why, ok := t.bareShape(rel); ok {
		return "", "", protectedError(rel, why)
	}
	if pointer(abs) {
		return "", "", protectedError(rel, "it is a gitdir: pointer file (a worktree's or a submodule's link to its repository)")
	}
	return abs, rel, nil
}

// resolve resolves an absolute, clean path: the real path under the
// root's own spelling, or why it is outside ("" when inside).
func (t *Tree) resolve(abs string, depth int) (string, string, error) {
	if t.same(abs, t.root) {
		return t.root, "", nil
	}
	dir, rest := filepath.Dir(abs), filepath.Base(abs)
	var real string
	for {
		r, err := filepath.EvalSymlinks(dir)
		if err == nil {
			if fi, serr := os.Stat(r); serr == nil && !fi.IsDir() {
				err = syscall.ENOTDIR
			} else {
				real = filepath.Join(r, rest)
				break
			}
		}
		if errors.Is(err, syscall.ENOTDIR) {
			return "", "", fault.New("req.invalid.path", fmt.Sprintf(
				"a parent of %s is a file, not a directory; check the path with list", t.show(abs)))
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", "", fault.Unavailable(fmt.Sprintf("the path %s could not be resolved", t.show(abs)), err)
		}
		if filepath.Dir(dir) == dir {
			return "", "resolves outside it", nil
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = filepath.Dir(dir)
	}
	inside, ok := t.within(real)
	if !ok {
		return "", "resolves outside it", nil
	}
	fi, err := os.Lstat(inside)
	if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		return inside, "", nil
	}
	if depth >= maxLinks {
		return "", "is a chain of symbolic links too long to follow", nil
	}
	target, err := os.Readlink(inside)
	if err != nil {
		return "", "is a symbolic link that could not be read", nil
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(inside), target)
	}
	next, why, err := t.resolve(filepath.Clean(target), depth+1)
	if err != nil {
		return "", "", err
	}
	if why != "" {
		return "", "is a symbolic link whose target is outside it", nil
	}
	return next, "", nil
}

// within reports whether real is the root or under it (compared
// case-folded on a case-insensitive volume, never as a bare string
// prefix: /a/root2 is not inside /a/root), and returns it spelled with the
// root's own spelling.
func (t *Tree) within(real string) (string, bool) {
	if t.same(real, t.root) {
		return t.root, true
	}
	n := len(t.root)
	if len(real) <= n+1 || real[n] != filepath.Separator || !t.same(real[:n], t.root) {
		return "", false
	}
	return t.root + real[n:], true
}

func (t *Tree) same(a, b string) bool {
	if t.fold {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// show is an absolute path as the model reads it: root-relative when
// inside, else as given.
func (t *Tree) show(abs string) string {
	if in, ok := t.within(abs); ok && in != t.root {
		return filepath.ToSlash(in[len(t.root)+1:])
	}
	return abs
}

func (t *Tree) outside(p, why string) error {
	return fault.New("req.invalid.path", fmt.Sprintf(
		"paths are relative to the workspace's root %s, and %q %s; give a path inside the root (relative, such as src/main.go, or absolute under it)",
		t.root, p, why)).WithDetails(fault.FieldDetail("path", "outside_root", "a path inside "+t.root))
}

func (t *Tree) hardLink(rel string) error {
	return fault.New("req.invalid.path", fmt.Sprintf(
		"%s is a hard link (the file has other names), and its other names cannot be shown to be inside the workspace's root %s; it is treated as outside it. Work on a copy made with write instead",
		rel, t.root)).WithDetails(fault.FieldDetail("path", "hard_link", rel))
}

// It says the path the caller gave, never the path it resolved to (a link
// the caller made to a hidden file would name it), and never the rule: a
// pattern of the owner's can be a name, and a hidden path's name, or what
// hides it, is said to no one.
func denyError(given, _ string) error { return DenyError(given) }

// DenyError is the refusal of a path the owner hides from reading, saying the
// path the caller typed and nothing else: not whether it exists, not the rule.
// An engine's git refuses a path argument that is hidden with it, so that a
// count can never answer a probe for a hidden name.
func DenyError(given string) error {
	return fault.New("auth.forbidden.deny_read", fmt.Sprintf(
		"%s is hidden by the workspace's deny_read rules: the workspace may not read, write or create it, and search never shows it. Leave it alone; ask a person if the task needs it",
		given)).WithDetails(fault.FieldDetail("path", "deny_read", given))
}

func protectedError(rel, why string) error {
	return fault.New("auth.forbidden.protected_path", fmt.Sprintf(
		"%s is protected and never written by the file tools: %s. Change something else; a person changes this file", rel, why)).
		WithDetails(fault.FieldDetail("path", "protected", rel))
}

// pointer reports a regular file whose content starts with "gitdir:".
func pointer(abs string) bool {
	f, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	b := make([]byte, len("gitdir:"))
	n, _ := io.ReadFull(f, b)
	return string(b[:n]) == "gitdir:"
}

// protected names the rule a root-relative path breaks for a write: a
// segment anywhere in it (case-folded on a case-insensitive volume). It is
// ProtectedPath's rule of names, with the tree's own folding.
func (t *Tree) protected(rel string) (string, bool) {
	return protectedName(rel, t.fold, t.o.Protected)
}

// bareShape refuses the shape of a bare repository: a top-level HEAD,
// objects/ or refs/, or a directory that would hold both HEAD and objects,
// as the tree on disk is.
func (t *Tree) bareShape(rel string) (string, bool) {
	return bareShape(rel, t.fold, func(p string) bool { return exists(filepath.Join(t.root, filepath.FromSlash(p))) })
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// underGit is a root-relative path with a .git segment.
func (t *Tree) underGit(rel string) bool {
	for _, s := range strings.Split(rel, "/") {
		if t.same(s, ".git") {
			return true
		}
	}
	return false
}

// denyRule is one deny_read glob, compiled.
type denyRule struct {
	glob string
	re   *regexp.Regexp
	// anchored is a glob with a `/`: it matches the root-relative path (or a
	// directory above it); else any one segment.
	anchored bool
}

func compileDeny(g string, fold bool) (denyRule, error) {
	if why := PatternFault(g); why != "" {
		return denyRule{}, fmt.Errorf("the pattern is not one a policy takes: %s", why)
	}
	// rules and paths are compared composed (NFC), whichever form either is in
	p := norm.NFC.String(strings.TrimSuffix(strings.TrimPrefix(g, "/"), "/"))
	anchored := strings.HasPrefix(g, "/") || strings.Contains(p, "/")
	re, err := compileGlob(p, fold, false)
	if err != nil {
		return denyRule{}, err
	}
	return denyRule{glob: g, re: re, anchored: anchored}, nil
}

// denied names the deny_read rule a root-relative path matches.
func (t *Tree) denied(rel string) (string, bool) {
	return matchDeny(t.deny, rel)
}

// matchDeny names the rule of rules a root-relative path matches.
func matchDeny(rules []denyRule, rel string) (string, bool) {
	if rel == "." {
		return "", false
	}
	segs := strings.Split(norm.NFC.String(rel), "/")
	for _, r := range rules {
		if r.anchored {
			for i := len(segs); i > 0; i-- {
				if r.re.MatchString(strings.Join(segs[:i], "/")) {
					return r.glob, true
				}
			}
			continue
		}
		for _, s := range segs {
			if r.re.MatchString(s) {
				return r.glob, true
			}
		}
	}
	return "", false
}

// ProtectedName says name is one an embedder may add to the protected list
// (Options.Protected): the name of a file or a directory, with no path
// separator and nothing a glob would read.
func ProtectedName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\*?[]{}\x00") && PatternFault(name) == ""
}

// PatternFault says why a name or a glob of the policy (a deny_read pattern,
// a protected name) is one the engine will not take, "" when it is fit. A
// double quote and a control character (a newline, a NUL) are refused: the
// sandbox writes these strings into the profile or the arguments of the
// program that confines a command, where a quote ends a pattern and what
// follows is read as the profile's own rules.
func PatternFault(s string) string {
	switch {
	case strings.Contains(s, `"`):
		return "it holds a double quote"
	case strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0:
		return "it holds a control character"
	case classFault(s):
		return "it has a bracket class with a bracket, a backslash or a group opener in it, which the sandbox's regular expression and the tool layer's would read differently"
	}
	return ""
}

// classFault says a glob has a class ([...]) whose content a POSIX regular
// expression and Go's read differently: a `]` (as the first character
// too), a `[`, a backslash, or `(?:`. The classes are found as the glob
// compiler finds them; a bracket that opens no class is a literal and is fine.
func classFault(g string) bool {
	rs := []rune(g)
	for i := 0; i < len(rs); i++ {
		switch rs[i] {
		case '\\':
			i++
		case '[':
			start := i + 1
			end := start
			if end < len(rs) && (rs[end] == '!' || rs[end] == '^') {
				end++
			}
			body := end
			if end < len(rs) && rs[end] == ']' {
				end++
			}
			for end < len(rs) && rs[end] != ']' {
				end++
			}
			if end >= len(rs) {
				continue // no class: a literal bracket
			}
			class := string(rs[body : end+0])
			if strings.ContainsAny(class, "[\\") || strings.Contains(class, "(?:") || (body < len(rs) && rs[body] == ']') {
				return true
			}
			i = end
		}
	}
	return false
}

// ProtectedNames is the protected list as path segments (the write rule of
// protected, docs/coding-tools-design.md §3): a name, a `*` glob for the
// .env family, or a two-segment path. The sandbox's profiles deny writes to
// the same names (engine/sandbox), so the OS rule and the Go rule
// stay one list.
func ProtectedNames() []string {
	return []string{".git", ".gitconfig", ".gitmodules", ".vscode", ".idea", ".claude", ".cursor", ".codex", ".gemini", ".mcp.json",
		".bashrc", ".zshrc", ".profile", ".bash_profile", ".zprofile", ".zshenv", ".npmrc", ".yarnrc", ".yarnrc.yml", ".pypirc",
		".husky", ".pre-commit-config.yaml", "lefthook.yml", ".gitlab-ci.yml", ".github/workflows", ".env*"}
}

// HiddenMatcher is the deny_read rule (the built-in list's and globs) as a
// function over root-relative paths, for what must never leave the machine:
// what git commits and pushes. Unlike a Tree's, which folds case only where
// its volume does, it folds case everywhere, and reads a path as a
// case-insensitive volume would: no trailing dots or spaces on a name, no
// `.` segment. A path it names answers the glob that matched.
func HiddenMatcher(globs []string) (func(rel string) (rule string, ok bool), error) {
	var rules []denyRule
	for _, g := range append(DefaultDenyRead(), globs...) {
		r, err := compileDeny(g, true)
		if err != nil {
			return nil, fault.Invalid("a deny_read glob does not parse: "+err.Error(),
				fault.FieldDetail("deny_read", "glob", "a glob the engine reads"))
		}
		rules = append(rules, r)
	}
	return func(rel string) (string, bool) {
		var segs []string
		for _, s := range strings.Split(filepath.ToSlash(rel), "/") {
			if s == "" || s == "." {
				continue
			}
			if t := strings.TrimRight(s, ". "); t != "" {
				s = t
			}
			segs = append(segs, s)
		}
		return matchDeny(rules, strings.Join(segs, "/"))
	}, nil
}
