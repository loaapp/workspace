package files

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
)

func TestParsePatchReadsCodexsGrammar(t *testing.T) {
	hs, err := ParsePatch(`*** Begin Patch
*** Add File: docs/new.md
+# New
+
+text
*** Delete File: old.go
*** Update File: calc.go
*** Move to: math/calc.go
@@ func Add(a, b int) int {
-	return a - b
+	return a + b
 }
@@
 // end
+// more
*** End of File
*** End Patch
`)
	require.NoError(t, err)
	require.Len(t, hs, 3)
	assert.Equal(t, PatchHunk{Op: PatchAdd, Path: "docs/new.md", Line: 2, Add: "# New\n\ntext\n"}, hs[0])
	assert.Equal(t, PatchHunk{Op: PatchDelete, Path: "old.go", Line: 6}, hs[1])
	u := hs[2]
	assert.Equal(t, PatchUpdate, u.Op)
	assert.Equal(t, "calc.go", u.Path)
	assert.Equal(t, "math/calc.go", u.MoveTo)
	require.Len(t, u.Chunks, 2)
	c := u.Chunks[0]
	assert.Equal(t, 9, c.Line)
	assert.Equal(t, "func Add(a, b int) int {", c.Anchor)
	assert.Equal(t, []string{"\treturn a - b", "}"}, c.Old())
	assert.Equal(t, []string{"\treturn a + b", "}"}, c.New())
	assert.False(t, c.EOF)
	c = u.Chunks[1]
	assert.Equal(t, 13, c.Line)
	assert.Empty(t, c.Anchor)
	assert.Equal(t, []string{"// end"}, c.Old())
	assert.Equal(t, []string{"// end", "// more"}, c.New())
	assert.True(t, c.EOF)
}

func TestParsePatchToleratesWhatModelsWrite(t *testing.T) {
	// a heredoc's wrapping, leading blank lines and a missing final newline;
	// a first chunk without @@; a blank line inside a chunk is an empty context line
	hs, err := ParsePatch("\n\n*** Begin Patch\n*** Update File: a.txt\n one\n\n-two\n+TWO\n*** End Patch")
	require.NoError(t, err)
	require.Len(t, hs, 1)
	assert.Equal(t, []string{"one", "", "two"}, hs[0].Chunks[0].Old())
	assert.Equal(t, []string{"one", "", "TWO"}, hs[0].Chunks[0].New())
}

func TestParsePatchRefusals(t *testing.T) {
	for name, tc := range map[string]struct{ patch, want string }{
		"no begin":       {"*** Update File: a\n-x\n*** End Patch\n", "The first line of the patch must be '*** Begin Patch'"},
		"no end":         {"*** Begin Patch\n*** Update File: a\n-x\n", "The last line of the patch must be '*** End Patch'"},
		"no hunk":        {"*** Begin Patch\n*** End Patch\n", "no file"},
		"unknown header": {"*** Begin Patch\n*** Rename File: a\n*** End Patch\n", "Invalid patch hunk on line 2"},
		"stray line":     {"*** Begin Patch\n*** Update File: a\n?x\n*** End Patch\n", "Invalid patch hunk on line 3"},
		"empty update":   {"*** Begin Patch\n*** Update File: a\n*** End Patch\n", "Invalid patch hunk on line 2"},
		"add without +":  {"*** Begin Patch\n*** Add File: a\n x\n*** End Patch\n", "Invalid patch hunk on line 3"},
		"no path":        {"*** Begin Patch\n*** Delete File: \n*** End Patch\n", "Invalid patch hunk on line 2"},
		"twice":          {"*** Begin Patch\n*** Delete File: a\n*** Delete File: a\n*** End Patch\n", "a is named by two hunks (first on line 2)"},
		"move onto a named file": {"*** Begin Patch\n*** Add File: b\n+b\n*** Update File: a\n*** Move to: b\n@@\n-x\n+y\n*** End Patch\n",
			"Invalid patch hunk on line 5: b is named by two hunks (first on line 2)"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParsePatch(tc.patch)
			de := requireCode(t, err, "req.invalid.patch")
			assert.Contains(t, de.Reason, tc.want)
		})
	}
}

func TestPatchAppliesEveryKindOfHunk(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "calc.go", "package calc\n\nfunc Add(a, b int) int {\n\treturn a - b\n}\n\nfunc Sub(a, b int) int {\n\treturn a - b\n}\n")
	put(t, root, "old.go", "package calc\n")
	put(t, root, "notes.txt", "a\nb\n")
	r, err := tr.Patch(bg, PatchArgs{Patch: `*** Begin Patch
*** Update File: calc.go
@@ func Sub(a, b int) int {
-	return a - b
+	return a - b // already right
*** Update File: notes.txt
*** Move to: docs/notes.txt
@@
 a
-b
+B
*** Add File: docs/new.md
+# New
*** Delete File: old.go
*** End Patch`})
	require.NoError(t, err)
	assert.Equal(t, "Success. Updated the following files:\nM calc.go\nR docs/notes.txt\nA docs/new.md\nD old.go\n", r.Text)
	assert.Contains(t, content(t, root, "calc.go"), "func Add(a, b int) int {\n\treturn a - b\n}", "the anchor chose Sub's body, not Add's")
	assert.Contains(t, content(t, root, "calc.go"), "\treturn a - b // already right\n}")
	assert.Equal(t, "a\nB\n", content(t, root, "docs/notes.txt"))
	assert.NoFileExists(t, filepath.Join(root, "notes.txt"), "moved")
	assert.Equal(t, "# New\n", content(t, root, "docs/new.md"))
	assert.NoFileExists(t, filepath.Join(root, "old.go"))
	require.Len(t, r.Files, 4)
	assert.Equal(t, PatchFile{Op: "M", Path: "calc.go", Before: r.Files[0].Before, After: Hash([]byte(content(t, root, "calc.go"))), Diff: r.Files[0].Diff, Tiers: []string{TierExact}}, r.Files[0])
	assert.Contains(t, r.Files[0].Diff, "+\treturn a - b // already right")
	assert.Equal(t, "notes.txt", r.Files[1].From)
	assert.Equal(t, "R", r.Files[1].Op)
	assert.Equal(t, "", r.Files[2].Before)
	assert.Equal(t, "", r.Files[3].After)
}

func TestPatchMatchesByTier(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.py", "def f():   \n    return 1\n")
	r, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.py\n def f():\n-    return 1\n+    return 2\n*** End Patch\n"})
	require.NoError(t, err)
	assert.Equal(t, []string{TierTrailingWhitespace}, r.Files[0].Tiers)
	assert.Equal(t, "def f():   \n    return 2\n", content(t, root, "a.py"), "the file's own context lines are kept")

	put(t, root, "b.py", "if x:\n\treturn 1\n")
	r, err = tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: b.py\n if x:\n-    return 1\n+\treturn 2\n*** End Patch\n"})
	require.NoError(t, err)
	assert.Equal(t, []string{TierTrimmed}, r.Files[0].Tiers)
	assert.Equal(t, "if x:\n\treturn 2\n", content(t, root, "b.py"))
}

func TestPatchEndOfFileAndPureAdditions(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "x\nend\nx\nend\n")
	_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n end\n+tail\n*** End of File\n*** End Patch\n"})
	require.NoError(t, err)
	assert.Equal(t, "x\nend\nx\nend\ntail\n", content(t, root, "a.txt"), "the chunk matched at the end of the file")

	put(t, root, "b.txt", "one\n")
	_, err = tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: b.txt\n@@\n+two\n*** End Patch\n"})
	require.NoError(t, err)
	assert.Equal(t, "one\ntwo\n", content(t, root, "b.txt"), "a chunk with no old lines appends")
}

func TestPatchKeepsCRLF(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "one\r\ntwo\r\n")
	_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n one\n-two\n+2\n*** End Patch\n"})
	require.NoError(t, err)
	assert.Equal(t, "one\r\n2\r\n", content(t, root, "a.txt"))
}

// Every hunk is verified before anything is written: one that does not
// resolve leaves every file as it was, and the error names the hunk and
// the closest lines.
func TestPatchVerifiesEveryHunkFirst(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.go", "package a\n\nfunc One() int {\n\treturn 1\n}\n")
	put(t, root, "b.go", "package b\n\nfunc Two() int {\n\treturn 2\n}\n")
	_, err := tr.Patch(bg, PatchArgs{Patch: `*** Begin Patch
*** Update File: a.go
-	return 1
+	return 11
*** Update File: b.go
 func Two() int {
-	return 3
+	return 33
*** Add File: c.go
+package c
*** End Patch`})
	de := requireCode(t, err, "req.invalid.patch_verification")
	assert.True(t, strings.HasPrefix(de.Reason, "apply_patch verification failed: "), de.Reason)
	assert.Contains(t, de.Reason, "b.go")
	assert.Contains(t, de.Reason, "the hunk on line 6")
	assert.Contains(t, de.Reason, "\treturn 3")
	assert.Contains(t, de.Reason, "closest lines")
	assert.Contains(t, de.Reason, "4: \treturn 2")
	assert.Contains(t, de.Reason, "nothing was changed")
	assert.Equal(t, "package a\n\nfunc One() int {\n\treturn 1\n}\n", content(t, root, "a.go"))
	assert.NoFileExists(t, filepath.Join(root, "c.go"))
}

func TestPatchRefusals(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "x\n")
	put(t, root, ".env", "SECRET=1\n")
	for name, tc := range map[string]struct{ patch, code, want string }{
		"outside":        {"*** Begin Patch\n*** Add File: ../out.txt\n+x\n*** End Patch\n", "req.invalid.path", "outside"},
		"protected":      {"*** Begin Patch\n*** Add File: .git/hooks/pre-commit\n+x\n*** End Patch\n", "auth.forbidden.protected_path", ".git"},
		"deny_read":      {"*** Begin Patch\n*** Delete File: .env\n*** End Patch\n", "auth.forbidden", ".env"},
		"add existing":   {"*** Begin Patch\n*** Add File: a.txt\n+y\n*** End Patch\n", "req.invalid.patch_verification", "*** Update File"},
		"missing update": {"*** Begin Patch\n*** Update File: nope.txt\n-x\n+y\n*** End Patch\n", "req.invalid.patch_verification", "nope.txt does not exist"},
		"missing delete": {"*** Begin Patch\n*** Delete File: nope.txt\n*** End Patch\n", "req.invalid.patch_verification", "nope.txt does not exist"},
		"move onto":      {"*** Begin Patch\n*** Update File: a.txt\n*** Move to: .env\n-x\n+y\n*** End Patch\n", "auth.forbidden", ".env"},
		"placeholder":    {"*** Begin Patch\n*** Add File: b.py\n+def f():\n+    ...\n+# rest unchanged\n*** End Patch\n", "req.invalid.placeholder", "the patch's line 4"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tr.Patch(bg, PatchArgs{Patch: tc.patch})
			require.Error(t, err)
			de := fault.As(err)
			require.NotNil(t, de, "%v", err)
			assert.True(t, strings.HasPrefix(de.Code, tc.code), "%s: %s", de.Code, de.Reason)
			assert.Contains(t, de.Reason, tc.want)
			assert.Equal(t, "x\n", content(t, root, "a.txt"))
		})
	}
}

func TestPatchRunsTheCheckBeforeAnythingLands(t *testing.T) {
	var checked []string
	tr, root := newTree(t, Options{Checks: map[string]string{"go": "gofmt -l"}, Check: func(_ context.Context, command, lang, abs, path string) (bool, string, error) {
		b, _ := os.ReadFile(abs)
		checked = append(checked, path)
		if strings.Contains(string(b), "broken(") {
			return false, path + ": syntax error", nil
		}
		return true, "", nil
	}})
	put(t, root, "a.go", "package a\n")
	put(t, root, "b.go", "package b\n")
	_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.go\n package a\n+var X = 1\n*** Update File: b.go\n package b\n+func broken(\n*** End Patch\n"})
	de := requireCode(t, err, "conflict.check_failed")
	assert.Equal(t, CheckNotApplied, checkApplied(de), "the gate ran before anything was written")
	assert.Contains(t, de.Reason, "b.go: syntax error")
	assert.Equal(t, []string{"a.go", "b.go"}, checked)
	assert.Equal(t, "package a\n", content(t, root, "a.go"), "the passing file is not written either")
}

// A patch that looks applied already (a call sent twice) is refused, and
// the reason says so: every update's new lines are there and its old ones
// gone, every add's file holds its content, every delete's is gone. It is
// not a success, since nothing was changed.
func TestPatchAlreadyAppliedIsRefused(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "one\ntwo\n")
	p := "*** Begin Patch\n*** Update File: a.txt\n one\n-two\n+TWO\n*** Add File: b.txt\n+b\n*** End Patch\n"
	_, err := tr.Patch(bg, PatchArgs{Patch: p})
	require.NoError(t, err)
	_, err = tr.Patch(bg, PatchArgs{Patch: p})
	de := requireCode(t, err, "req.invalid.patch_verification")
	assert.Contains(t, de.Reason, "looks applied already")
	assert.Contains(t, de.Reason, "nothing was changed")
	assert.True(t, LooksApplied(err), "said so to a caller that answers it in its own words")
	assert.Equal(t, "one\nTWO\n", content(t, root, "a.txt"))

	// a patch only part of which is in the tree is a plain miss
	put(t, root, "c.txt", "c\n")
	_, err = tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n one\n-two\n+TWO\n*** Update File: c.txt\n-x\n+y\n*** End Patch\n"})
	de = requireCode(t, err, "req.invalid.patch_verification")
	assert.NotContains(t, de.Reason, "applied already")
	assert.False(t, LooksApplied(err))
}

// A patch lands whole or not at all: when a later file's write fails after
// every hunk was verified (here a file appears where the patch's new
// directory goes, between the check and the write), the files written
// before it are put back.
func TestPatchIsAppliedWholeOrNotAtAll(t *testing.T) {
	var root string
	tr, root := newTree(t, Options{Checks: map[string]string{"go": "gofmt -l"}, Check: func(_ context.Context, _, _, _, path string) (bool, string, error) {
		// another writer, between the patch's verification and its writes
		require.NoError(t, os.WriteFile(filepath.Join(root, "sub"), []byte("in the way\n"), 0o644))
		return true, "", nil
	}})
	put(t, root, "a.go", "package a\n")
	put(t, root, "gone.txt", "gone\n")
	_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.go\n package a\n+var X = 1\n*** Delete File: gone.txt\n*** Add File: sub/b.txt\n+b\n*** End Patch\n"})
	requireCode(t, err, "unavailable")
	assert.Equal(t, "package a\n", content(t, root, "a.go"), "the file written first is put back")
	assert.Equal(t, "gone\n", content(t, root, "gone.txt"), "the file deleted is put back")
	assert.Equal(t, "in the way\n", content(t, root, "sub"))
}

// A move onto a path where a file is already is conflict.exists, and two
// names that resolve to one file are one file named twice.
func TestPatchMoveRefusals(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "x\n")
	put(t, root, "b.txt", "b\n")
	_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n*** Move to: b.txt\n-x\n+y\n*** End Patch\n"})
	de := requireCode(t, err, CodeExists)
	assert.Contains(t, de.Reason, "b.txt exists already")
	assert.Equal(t, "x\n", content(t, root, "a.txt"))
	assert.Equal(t, "b\n", content(t, root, "b.txt"))

	require.NoError(t, os.Symlink("a.txt", filepath.Join(root, "link.txt")))
	_, err = tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n-x\n+y\n*** Update File: link.txt\n-x\n+z\n*** End Patch\n"})
	de = requireCode(t, err, "req.invalid.patch")
	assert.Contains(t, de.Reason, "Invalid patch hunk on line 5: a.txt is named by two hunks (first on line 2)")
	assert.Equal(t, "x\n", content(t, root, "a.txt"))
}

// A pure move keeps the file's mode, and its result is R with From.
func TestPatchMoveKeepsTheMode(t *testing.T) {
	tr, root := newTree(t, Options{})
	require.NoError(t, os.Chmod(put(t, root, "run.sh", "echo hi\n"), 0o755))
	r, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: run.sh\n*** Move to: bin/run.sh\n*** End Patch\n"})
	require.NoError(t, err)
	assert.Equal(t, "Success. Updated the following files:\nR bin/run.sh\n", r.Text)
	assert.Equal(t, PatchFile{Op: "R", Path: "bin/run.sh", From: "run.sh", Before: Hash([]byte("echo hi\n")), After: Hash([]byte("echo hi\n")), Diff: r.Files[0].Diff}, r.Files[0])
	fi, err := os.Stat(filepath.Join(root, "bin/run.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm())
	assert.NoFileExists(t, filepath.Join(root, "run.sh"))
}

// A file added in a directory that does not exist yet is checked in that
// directory, under the name it will have; the directories the check made are
// gone after it, and the change makes them again if it goes on.
func TestPatchChecksAFileInANewDirectory(t *testing.T) {
	var seen []string
	check := func(_ context.Context, _, _, abs, path string) (bool, string, error) {
		b, err := os.ReadFile(abs)
		if err != nil {
			return false, "", err
		}
		seen = append(seen, filepath.Dir(abs))
		if strings.Contains(string(b), "broken(") {
			return false, path + ": syntax error", nil
		}
		return true, "", nil
	}
	tree := func(t *testing.T) (*Tree, string) {
		seen = nil
		return newTree(t, Options{Checks: map[string]string{"go": "gofmt -l"}, Check: check})
	}
	bare := func(t *testing.T, root string) {
		t.Helper()
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		assert.Empty(t, entries, "nothing is left in the tree")
	}

	t.Run("passes", func(t *testing.T) {
		tr, root := tree(t)
		_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Add File: newpkg/a.go\n+package newpkg\n*** End Patch\n"})
		require.NoError(t, err)
		assert.Equal(t, "package newpkg\n", content(t, root, "newpkg/a.go"))
		assert.Equal(t, []string{filepath.Join(root, "newpkg")}, seen, "checked beside the file's own name, in its directory")
		entries, err := os.ReadDir(filepath.Join(root, "newpkg"))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "a.go", entries[0].Name())
	})
	t.Run("fails", func(t *testing.T) {
		tr, root := tree(t)
		_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Add File: newpkg/a.go\n+func broken(\n*** End Patch\n"})
		de := requireCode(t, err, "conflict.check_failed")
		assert.Equal(t, CheckNotApplied, checkApplied(de))
		assert.Contains(t, de.Reason, "newpkg/a.go: syntax error")
		bare(t, root)
	})
	t.Run("two levels deep", func(t *testing.T) {
		tr, root := tree(t)
		put(t, root, "keep/x.txt", "x\n")
		_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Add File: keep/a/b/c.go\n+func broken(\n*** End Patch\n"})
		requireCode(t, err, "conflict.check_failed")
		entries, rerr := os.ReadDir(filepath.Join(root, "keep"))
		require.NoError(t, rerr)
		require.Len(t, entries, 1, "keep/a is gone, keep/x.txt is not")

		_, err = tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Add File: keep/a/b/c.go\n+package b\n*** End Patch\n"})
		require.NoError(t, err)
		assert.Equal(t, "package b\n", content(t, root, "keep/a/b/c.go"))
	})
	t.Run("a later file fails", func(t *testing.T) {
		tr, root := tree(t)
		_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Add File: p/q/a.go\n+package q\n*** Add File: p/q/b.go\n+func broken(\n*** End Patch\n"})
		de := requireCode(t, err, "conflict.check_failed")
		assert.Equal(t, CheckNotApplied, checkApplied(de))
		assert.Contains(t, de.Reason, "p/q/b.go: syntax error")
		assert.Len(t, seen, 2)
		bare(t, root)
	})
}
