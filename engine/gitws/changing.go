package gitws

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// A work tree may change while git reads it (docs/decisions/snapshots.md,
// "The tree changing under a snapshot"). A command runs outside the engine's
// change lock, so one of the engine's own writes may be in flight while a
// command's snapshot is taken, and a process of the workspace (a bundler, a
// test runner) makes and removes files of its own while anything runs.
// `git add` lists the files and then reads each one, and a file that is gone
// between the two fails the whole add. Two things answer it. The engine's
// own temporary files are left out of every add over the tree, by an ignore
// file git applies while it lists, before it reads a file. And an add over the
// whole tree that failed only because a file vanished, or was being written,
// as git read it is run again, up to SnapshotTries times.

// The names of the engine's own temporary files in a work tree, which no
// add over the tree takes. A write is made to
// .<name><WriteTemporaryInfix><random> beside its file and renamed over it
// (engine/files, atomicWrite); an edit's syntax check reads a candidate
// <CheckTemporaryPrefix><random><ext> beside its file. Both are particular
// to the engine, so that a person's own file is never left out: a file such
// as .notes.txt.tmp-1 is a person's and is held. engine/files makes the
// files under these names, and a test there holds the two to each other.
const (
	WriteTemporaryInfix  = ".workspace-write-"
	CheckTemporaryPrefix = ".workspace-check-"
)

// ignored are the engine's temporary files as an ignore file holds them,
// at any depth: git is given the file as core.excludesFile (git.go), and an
// ignored file that is not tracked is never read by an add, as an excluded
// one is not. They were once exclude pathspecs of the add; git 2.43.0 drops
// the files of a named directory from an add that carries one (it exits 0
// and stages nothing; found by the Linux walk of getting-started, E42, runs
// 43788802932 and 43789085567), and git 2.56 does not. The repository's own
// .gitignore and .git/info/exclude apply beside it.
const ignored = ".*" + WriteTemporaryInfix + "*\n" + CheckTemporaryPrefix + "*\n"

// overTree is the pathspec of an add over paths (none: the whole tree). The
// engine's temporary files are left out by the ignore file, not here.
func overTree(paths ...string) []string {
	if len(paths) == 0 {
		paths = []string{"."}
	}
	return append([]string{"--"}, paths...)
}

// pathsOrTree is paths, or the whole tree (none).
func pathsOrTree(paths []string) []string {
	if len(paths) == 0 {
		return []string{"."}
	}
	return paths
}

// CodeTreeChanging is an add over the tree that met a file vanishing or
// being written as git read it at each of SnapshotTries tries: the files
// were changing all the while.
const CodeTreeChanging = "unavailable.tree_changing"

// SnapshotTries is how many times an add over the whole tree is run when
// each failure is a file that changed under it.
const SnapshotTries = 5

// ChangedUnderTried are the versions of git the forms changedUnder matches
// were tried on, the oldest first: 2.43.0 on Linux (Ubuntu 24.04, arm64),
// 2.47.3 on Linux and 2.56.0 on macOS. On 2.43.0 the "unable to stat" form
// was made to happen every time; the other two forms were reached there
// only by the race tests, which passed, and that shows no more than that
// nothing contradicted the matching. A git outside them, by major and
// minor version, may word the forms otherwise, and Untried says so once.
var ChangedUnderTried = []string{"2.43.0", "2.47.3", "2.56.0"}

// changedUnder says what git printed is only about files that vanished or
// were being written as it read them, and nothing else. The forms were each
// found by making them happen on the versions of ChangedUnderTried, in the C
// locale this package's git always runs in (env): a file gone between the listing and its stat ("unable to
// stat '<path>': No such file or directory"), gone between the stat and the
// open (`open("<path>"): No such file or directory`, then "unable to index
// file" and "adding files failed"), and one rewritten in place as it was
// read ("short read while indexing <path>", then "failed to insert into
// database", "unable to index file" and "updating files failed"). These are
// git's words and may change with its version: a form not matched is git's
// own failure, as it was before.
func changedUnder(stderr []byte) bool {
	changed := false
	for _, line := range strings.Split(strings.TrimSpace(string(stderr)), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "fatal: unable to stat '") && strings.HasSuffix(line, "': No such file or directory"),
			strings.HasPrefix(line, "error: open(\"") && strings.HasSuffix(line, "\"): No such file or directory"),
			strings.HasPrefix(line, "error: short read while indexing "):
			changed = true
		case strings.HasPrefix(line, "error: unable to index file '"),
			strings.HasPrefix(line, "error: ") && strings.HasSuffix(line, ": failed to insert into database"),
			line == "fatal: adding files failed", line == "fatal: updating files failed":
			// what git says after the line that says why
		default:
			return false
		}
	}
	return changed
}

// addOver runs an add over the whole tree with env (the snapshots' index, or
// a scratch one), again when it failed only because a file changed under
// it. Past SnapshotTries it is CodeTreeChanging, in the engine's words: git's
// would name a path, and the path that vanished may be one the workspace
// hides from every tool.
func (g *Git) addOver(ctx context.Context, clone string, env []string, args ...string) error {
	for try := 1; ; try++ {
		res, err := g.raw(ctx, clone, env, nil, args...)
		if err != nil {
			return err
		}
		if res.Exit == 0 {
			return nil
		}
		if !changedUnder(res.Stderr) {
			return failed("add", res)
		}
		if try == SnapshotTries {
			return fault.New(CodeTreeChanging, fmt.Sprintf(
				"the repository's files were changing while git read them: at each of %d tries a file vanished or was being written as it was read", SnapshotTries)).WithRetryable(true)
		}
	}
}

// Untried asks git its version, once for this Git, and says whether it is
// outside ChangedUnderTried: older than the oldest or newer than the newest
// by its major and minor version, or not to be read at all. found is the
// version git gave ("" where none could be read). Every later call answers
// false and asks git nothing: it is for a notice at a start, said once.
func (g *Git) Untried(ctx context.Context) (found string, outside bool) {
	first := false
	g.tried.Do(func() { first = true })
	if !first {
		return "", false
	}
	res, err := g.raw(ctx, "", g.env(), nil, "--version")
	if err != nil || res.Exit != 0 {
		return "", true
	}
	found, ok := strings.CutPrefix(strings.TrimSpace(string(res.Stdout)), "git version ")
	if !ok || found == "" {
		return "", true
	}
	found, _, _ = strings.Cut(found, " ")
	v, ok := majorMinor(found)
	if !ok {
		return found, true
	}
	lo, _ := majorMinor(ChangedUnderTried[0])
	hi, _ := majorMinor(ChangedUnderTried[len(ChangedUnderTried)-1])
	return found, v < lo || v > hi
}

// majorMinor is a version's major and minor numbers as one that orders
// them, from a version such as 2.47.3 or 2.56.0.windows.1.
func majorMinor(version string) (int, bool) {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return 0, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, false
	}
	return major*10000 + minor, true
}
