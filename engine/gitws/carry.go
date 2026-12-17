package gitws

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
)

// What the engine carries (docs/workspace-1.md §6.5): never a protected
// path (files.ProtectedPath) that was added, changed or deleted, whatever
// put it in the tree. The file tools refuse such a path and the
// confinement closes it where it exists, but on Linux a command can create
// one that was not there when it started, and a person or a program
// outside the tools can change any file. So the guard is here, where every
// commit and every push of this package is made: a commit refuses, a
// checkpoint leaves the paths out and says so, a checkout refuses, and a
// push refuses what it would send that the remote does not have. It does
// not depend on the confinement, and it holds for an embedder that calls
// this package with no engine.
//
// Names are compared case-folded on every system: what is carried leaves
// the machine, and may be checked out where names fold. A path git ignores
// and does not track is not carried, and does not count.
//
// A commit judges the tree by name before it stages anything (protectedAt):
// what git lists of it, which reads no file's content and writes nothing
// into the repository. So nothing a command leaves in the tree stops the
// judging: not a repository made inside it, which git cannot add where it
// has no commit and would carry as a submodule where it has one, and which
// the guard refuses as that directory; not a file no one may read, nor a
// lock on the index. What the add that follows then cannot take is said by
// name too (CodeUnreadable, CodeNotStaged, CodeIndexLocked), never as git's own failure.

// CodeProtected is a commit, a checkout or a push refused because it would
// carry a protected path: the code the file tools refuse one with.
const CodeProtected = "auth.forbidden.protected_path"

// CodeUnreadable is a commit refused because git cannot read a file it
// would carry: the details name each.
const CodeUnreadable = "conflict.git_unreadable"

// CodeNotStaged is a commit of named paths refused because git answered its
// add without staging every changed file under them: the details name each.
const CodeNotStaged = "conflict.git_not_staged"

// CodeIndexLocked is a commit refused because git's index is locked: a
// git that runs in the repository, or one that stopped, left index.lock.
const CodeIndexLocked = "conflict.git_index_locked"

// MaxNamed is how many paths a refusal or a checkpoint names; a count says
// how many there are in all.
const MaxNamed = 20

// The details of a CodeProtected refusal: one DetailProtected for each path
// named (Value the path, Message its change), DetailProtectedTotal with how
// many there are in all, and DetailRefused with what was refused (commit,
// checkout or push).
const (
	DetailProtected      = "protected_path"
	DetailProtectedTotal = "protected_total"
	DetailRefused        = "refused"
	// DetailHiddenTotal is how many paths the owner hides from reading the
	// refusal is for, and DetailHiddenCommit a commit of a history that
	// carries one (Value the commit). A path the owner hides is never named,
	// not to a model and not to an embedder: a count, and where it is in
	// history, is all a refusal says.
	DetailHiddenTotal  = "hidden_total"
	DetailHiddenCommit = "hidden_commit"
	// DetailRepository's Value is a path named that is a repository of its
	// own inside the tree (RepositoriesIn).
	DetailRepository = "repository"
)

// ProtectedChange is one protected path that is added, changed or deleted:
// Change is "added", "changed" or "deleted", and Why the rule, as a refusal
// says it.
type ProtectedChange struct {
	Path   string `json:"path"`
	Change string `json:"change"`
	Why    string `json:"why"`
	// Hidden says the path is one the owner hides from reading, not one on
	// the protected list. Nothing that leaves the engine names such a path
	// (a count, and the commit it is in, Commit): the guard knows the name
	// to judge it, and says it nowhere.
	Hidden bool   `json:"hidden,omitempty"`
	Commit string `json:"commit,omitempty"`
	// stray says the path is untracked: in the tree and in no commit.
	stray bool
}

// entry is one record of git's raw diff, with no renames.
type entry struct {
	oldMode, newMode, oldID, newID, path string
}

// raw reads git's raw diff output with -z: ":<old mode> <new mode> <old
// id> <new id> <status>", then the path.
func raw(out string) []entry {
	var es []entry
	parts := strings.Split(out, "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		f := strings.Fields(strings.TrimPrefix(parts[i], ":"))
		if len(f) < 5 {
			continue
		}
		es = append(es, entry{oldMode: f[0], newMode: f[1], oldID: f[2], newID: f[3], path: parts[i+1]})
	}
	return es
}

// zeroMode is a side of a raw diff where the path is not.
const zeroMode = "000000"

// hiddenWhy is why the guard refuses a path the owner hides from reading.
// It names no rule: a pattern of the owner's can be a name.
func hiddenWhy(string) string {
	return "the workspace's owner hides it from reading, so the workspace never commits or pushes it"
}

// guard says why a path is one the engine never commits or pushes when it
// is added, changed or deleted: it is protected, or the owner hides it.
//
// A path that is both (the built-in `.env*` is) is hidden: hidden wins, so
// that it is counted and named nowhere, as on every other surface.
func (g *Git) guard(p string, has func(string) bool) (why string, hidden, ok bool) {
	if g.Hides(p) {
		return hiddenWhy(""), true, true
	}
	if why, ok := files.ProtectedPath(p, true, g.o.Protected, has); ok {
		return why, false, true
	}
	return "", false, false
}

// judge is what of es the guard refuses, by path: a protected path, and a
// submodule (a gitlink, mode 160000) added or changed. has says whether a
// path is in the tree that would be carried.
func (g *Git) judge(es []entry, has func(string) bool) []ProtectedChange {
	var out []ProtectedChange
	for _, e := range es {
		what := change(e)
		if why, hidden, ok := g.guard(e.path, has); ok {
			out = append(out, ProtectedChange{Path: e.path, Change: what, Why: why, Hidden: hidden})
			continue
		}
		if e.newMode == "160000" && what != "deleted" {
			out = append(out, ProtectedChange{Path: e.path, Change: what,
				Why: "it is a submodule: a link to another repository, which git would fetch and check out"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// paths is has over a listing of a tree's paths (NUL-separated): a path,
// or a directory above one, is there. It is read once, when first asked.
func paths(list func() (string, error)) func(string) bool {
	var set map[string]bool
	return func(p string) bool {
		if set == nil {
			set = map[string]bool{}
			out, err := list()
			if err != nil {
				return true // what cannot be read is taken as there: the stricter answer
			}
			for _, f := range strings.Split(out, "\x00") {
				for f != "" && f != "." && !set[f] {
					set[f] = true
					f = filepath.ToSlash(filepath.Dir(f))
				}
			}
		}
		return set[p]
	}
}

// base is the commit a tree is judged against: ref, or the head (""), or
// the empty tree in a repository with no commit yet.
func (g *Git) base(ctx context.Context, clone, ref string) (string, error) {
	if ref == "" {
		h, err := g.commitOf(ctx, clone, "HEAD")
		if fault.HasCode(err, CodeRefNotFound) {
			return emptyTree, nil
		}
		return h, err
	}
	return g.commitOf(ctx, clone, ref)
}

// staged is what the index of env (nil: the repository's own) would carry
// against base: the protected paths it adds, changes or deletes, and the
// records of git's diff for each.
func (g *Git) staged(ctx context.Context, clone string, env []string, base string) ([]ProtectedChange, []entry, error) {
	if env == nil {
		env = g.env()
	}
	out, err := g.runEnv(ctx, clone, env, "diff-index", "--cached", "--raw", "-z", "--no-renames", "--ignore-submodules=none", base)
	if err != nil {
		return nil, nil, err
	}
	es := raw(out)
	has := paths(func() (string, error) { return g.runEnv(ctx, clone, env, "ls-files", "-z") })
	found := g.judge(es, has)
	return found, es, nil
}

// ProtectedChanges are the protected paths of clone's tree that are added,
// changed or deleted against the commit base ("": the head): what a commit
// of the whole tree would carry and the guard refuses. A path git ignores
// and does not track is not in it. It is judged by name (protectedAt), as a
// commit judges before it stages anything, so that nothing a command leaves
// in the tree can stop it judging. It changes nothing, the index included.
func (g *Git) ProtectedChanges(ctx context.Context, clone, base string) ([]ProtectedChange, error) {
	at, err := g.base(ctx, clone, base)
	if err != nil {
		return nil, err
	}
	return g.protectedAt(ctx, clone, at, nil)
}

// repositoryWhy is why the guard refuses a repository of its own inside
// the tree, by its directory.
const repositoryWhy = "it is a repository of its own inside the tree: git would carry it as a submodule, a link to another repository, and cannot add one with no commit"

// protectedAt is what a commit of only (none: the whole tree) would carry
// of the protected paths against the commit at, judged by name: the index
// against at, as git compares the two; what is untracked and not ignored,
// by its name, a directory that holds a repository of its own as that
// directory; and the protected paths the index has, changed or deleted in
// the tree, as git compares each with what the index holds. It reads no
// file but those protected paths and writes nothing.
func (g *Git) protectedAt(ctx context.Context, clone, at string, only []string) ([]ProtectedChange, error) {
	n, err := g.Names(ctx, clone)
	if err != nil {
		return nil, err
	}
	listed := paths(func() (string, error) {
		return strings.Join(append(append([]string{}, n.Tracked...), n.Untracked...), "\x00"), nil
	})
	has := func(p string) bool {
		if listed(p) {
			return true
		}
		_, err := os.Lstat(filepath.Join(clone, filepath.FromSlash(p)))
		return err == nil
	}
	out, err := g.run(ctx, clone, "diff-index", "--cached", "--raw", "-z", "--no-renames", "--ignore-submodules=none", at)
	if err != nil {
		return nil, err
	}
	by := map[string]ProtectedChange{}
	for _, c := range g.judge(raw(out), has) {
		by[c.Path] = c
	}
	for _, u := range n.Untracked {
		rel := strings.TrimSuffix(u, "/")
		if rel != u {
			if fi, err := os.Lstat(filepath.Join(clone, filepath.FromSlash(rel), ".git")); err == nil && fi.Mode()&fs.ModeSymlink == 0 {
				by[rel] = ProtectedChange{Path: rel, Change: "added", Why: repositoryWhy}
				continue
			}
		}
		if why, hidden, ok := g.guard(rel, has); ok {
			by[rel] = ProtectedChange{Path: rel, Change: "added", Why: why, Hidden: hidden, stray: hidden}
		}
	}
	var tracked []string
	for _, t := range n.Tracked {
		if _, _, ok := g.guard(t, nil); ok {
			tracked = append(tracked, t)
		}
	}
	// the tracked paths are asked about a thousand at a time: a hidden
	// directory may hold more than one command line can name
	for len(tracked) > 0 {
		chunk := tracked[:min(len(tracked), pathspecChunk)]
		tracked = tracked[len(chunk):]
		args := append([]string{"--literal-pathspecs", "--no-optional-locks", "diff", "--name-status", "-z", "--no-renames", "--ignore-submodules=none", "--"}, chunk...)
		out, err := g.run(ctx, clone, args...)
		if err != nil {
			return nil, err
		}
		parts := strings.Split(out, "\x00")
		for i := 0; i+1 < len(parts); i += 2 {
			status, p := parts[i], parts[i+1]
			why, hidden, _ := g.guard(p, has)
			was, staged := by[p]
			switch {
			case strings.HasPrefix(status, "D") && staged && was.Change == "added":
				delete(by, p) // added to the index and gone from the tree: the commit carries neither
			case strings.HasPrefix(status, "D"):
				by[p] = ProtectedChange{Path: p, Change: "deleted", Why: why, Hidden: hidden}
			case !staged:
				by[p] = ProtectedChange{Path: p, Change: "changed", Why: why, Hidden: hidden}
			}
		}
	}
	found := []ProtectedChange{}
	for _, c := range by {
		if under(c.Path, only) {
			found = append(found, c)
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	return found, nil
}

// pathspecChunk is how many paths one git command is asked about.
const pathspecChunk = 1000

// under says a commit of paths (none: the whole tree) would carry p: p is
// one of them, under one, or holds one.
func under(p string, paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, q := range paths {
		q = strings.TrimSuffix(filepath.ToSlash(filepath.Clean(filepath.FromSlash(q))), "/")
		if q == "." || p == q || strings.HasPrefix(p, q+"/") || strings.HasPrefix(q, p+"/") {
			return true
		}
	}
	return false
}

// Names is what a work tree holds, by name, as git lists it without
// reading a file's content or writing anything into the repository, the
// index included: so that nothing a command leaves in the tree (a file no
// one may read, a repository with no commit) can stop the listing. Tracked
// are the paths the index has; Untracked what is neither tracked nor
// ignored, a directory that holds a repository of its own named once with
// a `/` after it, since git does not look into it, and the engine's
// temporary files left out, as an add leaves them out. FIFOs and sockets
// are never listed: git lists files, links and directories only.
type Names struct {
	Tracked   []string
	Untracked []string
}

// Names lists clone's tree by name: two git commands, the index's listing
// and the untracked files'.
func (g *Git) Names(ctx context.Context, clone string) (Names, error) {
	tracked, err := g.run(ctx, clone, "ls-files", "-z", "--cached")
	if err != nil {
		return Names{}, err
	}
	untracked, err := g.run(ctx, clone, append([]string{"ls-files", "-z", "--others", "--exclude-standard"}, overTree()...)...)
	if err != nil {
		return Names{}, err
	}
	return Names{Tracked: nulList(tracked), Untracked: nulList(untracked)}, nil
}

// nulList is a -z listing's paths, each once, never nil.
func nulList(out string) []string {
	ps := []string{}
	seen := map[string]bool{}
	for _, p := range strings.Split(out, "\x00") {
		if p != "" && !seen[p] {
			seen[p] = true
			ps = append(ps, p)
		}
	}
	return ps
}

// named is changes as a sentence names them: at most MaxNamed, each with
// its change and why, then how many more.
func named(changes []ProtectedChange) string {
	var parts []string
	var hidden []ProtectedChange
	shown := 0
	for _, c := range changes {
		if c.Hidden {
			hidden = append(hidden, c)
			continue
		}
		if shown == MaxNamed {
			parts = append(parts, "more protected paths")
			break
		}
		shown++
		parts = append(parts, fmt.Sprintf("%s (%s: %s)", c.Path, c.Change, c.Why))
	}
	if len(hidden) > 0 {
		// a hidden path is never named in words a model reads: its existence
		// is the owner's, as it is in every listing. The count, and the
		// commits where history carries them; the embedder has the names in
		// the details.
		said := fmt.Sprintf("%d %s the workspace's owner's policy hides from reading", len(hidden), pathWord(len(hidden)))
		var commits []string
		for _, h := range hidden {
			if h.Commit != "" && !slices.Contains(commits, h.Commit) && len(commits) < 5 {
				commits = append(commits, h.Commit)
			}
		}
		if len(commits) > 0 {
			said += " (in commit " + strings.Join(commits, ", ") + ")"
		}
		parts = append(parts, said)
	}
	return strings.Join(parts, ", ")
}

func pathWord(n int) string {
	if n == 1 {
		return "path"
	}
	return "paths"
}

// protectedError is the refusal of op (commit, checkout or push) that would
// carry changes: it names each path, up to MaxNamed, in its reason and in
// its details.
func protectedError(op, reason string, changes []ProtectedChange) error {
	details := []fault.Detail{{Code: DetailRefused, Message: "what was refused", Value: op}}
	protected, hidden := 0, 0
	for _, c := range changes {
		if c.Hidden {
			if hidden++; hidden <= MaxNamed && c.Commit != "" && !slices.ContainsFunc(details, func(d fault.Detail) bool {
				return d.Code == DetailHiddenCommit && d.Value == c.Commit
			}) {
				details = append(details, fault.Detail{Code: DetailHiddenCommit, Message: "a commit that carries a path the owner hides", Value: c.Commit})
			}
			continue
		}
		if protected++; protected > MaxNamed {
			continue
		}
		details = append(details, fault.Detail{Code: DetailProtected, Message: c.Change, Value: c.Path})
		if c.Why == repositoryWhy {
			details = append(details, fault.Detail{Code: DetailRepository, Message: "a repository of its own inside the tree", Value: c.Path})
		}
	}
	details = append(details, fault.Detail{Code: DetailProtectedTotal, Message: "how many protected paths in all", Value: strconv.Itoa(protected)})
	if hidden > 0 {
		details = append(details, fault.Detail{Code: DetailHiddenTotal, Message: "how many hidden paths in all", Value: strconv.Itoa(hidden)})
	}
	return fault.New(CodeProtected, reason).WithRetryable(false).WithDetails(details...)
}

// HiddenIn is how many paths the owner hides from reading a CodeProtected
// refusal is for. It says no name: a hidden path is never named. Zero for
// any other error.
func HiddenIn(err error) (total int) {
	e := fault.As(err)
	if e == nil || e.Code != CodeProtected {
		return 0
	}
	for _, d := range e.Details {
		if d.Code == DetailHiddenTotal {
			total, _ = strconv.Atoi(d.Value)
		}
	}
	return total
}

// ProtectedIn is what a CodeProtected refusal names: the paths with their
// changes (Why is not carried in the details, and is empty), how many there
// are in all, and what was refused ("commit", "checkout" or "push"). None
// for any other error.
func ProtectedIn(err error) (changes []ProtectedChange, total int, op string) {
	e := fault.As(err)
	if e == nil || e.Code != CodeProtected {
		return nil, 0, ""
	}
	for _, d := range e.Details {
		switch d.Code {
		case DetailProtected:
			changes = append(changes, ProtectedChange{Path: d.Value, Change: d.Message})
		case DetailProtectedTotal:
			total, _ = strconv.Atoi(d.Value)
		case DetailRefused:
			op = d.Value
		}
	}
	return changes, total, op
}

// RepositoriesIn are the paths a CodeProtected refusal names that are
// repositories of their own inside the tree, which a person removes or
// commits: none for any other error.
func RepositoriesIn(err error) []string {
	e := fault.As(err)
	if e == nil || e.Code != CodeProtected {
		return nil
	}
	var out []string
	for _, d := range e.Details {
		if d.Code == DetailRepository {
			out = append(out, d.Value)
		}
	}
	return out
}

// keptIndex is the repository's index as it was before a commit staged
// anything, to be put back where the commit is refused.
type keptIndex struct {
	path   string
	bytes  []byte
	absent bool
	mode   fs.FileInfo
}

func (g *Git) keepIndex(ctx context.Context, clone string) (keptIndex, error) {
	out, err := g.run(ctx, clone, "rev-parse", "--git-path", "index")
	if err != nil {
		return keptIndex{}, err
	}
	p := strings.TrimSpace(out)
	if !filepath.IsAbs(p) {
		p = filepath.Join(clone, p)
	}
	fi, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return keptIndex{path: p, absent: true}, nil
	}
	if err != nil {
		return keptIndex{}, fault.Unavailable("gitws: the index", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return keptIndex{}, fault.Unavailable("gitws: the index", err)
	}
	return keptIndex{path: p, bytes: b, mode: fi}, nil
}

// restore puts the index back as it was kept, as git writes one: through
// its lock file, renamed into place, with its own time, so that git trusts
// its entries as it did before (scratchIndex says why the time matters).
func (k keptIndex) restore() error {
	if k.absent {
		if err := os.Remove(k.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fault.Internal("gitws: put the index back", err)
		}
		return nil
	}
	lock := k.path + ".lock"
	f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, k.mode.Mode().Perm())
	if err != nil {
		return fault.Internal("gitws: put the index back", err)
	}
	_, err = f.Write(k.bytes)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chtimes(lock, k.mode.ModTime(), k.mode.ModTime())
	}
	if err == nil {
		err = os.Rename(lock, k.path)
	}
	if err != nil {
		_ = os.Remove(lock)
		return fault.Internal("gitws: put the index back", err)
	}
	return nil
}

// unstage takes es out of the index again: each path back to what base
// has, or out of the index where base has none.
func (g *Git) unstage(ctx context.Context, clone string, es []entry) error {
	var in strings.Builder
	for _, e := range es {
		mode := e.oldMode
		if mode == zeroMode {
			mode = "0"
		}
		in.WriteString(mode + " " + e.oldID + "\t" + e.path + "\x00")
	}
	res, err := g.raw(ctx, clone, g.env(), []byte(in.String()), "update-index", "-z", "--index-info")
	if err != nil {
		return err
	}
	if res.Exit != 0 {
		return failed("update-index", res)
	}
	return nil
}

// only are the records of es whose paths are in changes.
func only(es []entry, changes []ProtectedChange) []entry {
	want := map[string]bool{}
	for _, c := range changes {
		want[c.Path] = true
	}
	var out []entry
	for _, e := range es {
		if want[e.path] {
			out = append(out, e)
		}
	}
	return out
}

// change is what a raw diff's record did to its path.
func change(e entry) string {
	switch {
	case e.oldMode == zeroMode:
		return "added"
	case e.newMode == zeroMode:
		return "deleted"
	}
	return "changed"
}
