package files

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
)

// The parser held to Codex's apply_patch format as it is publicly
// documented: each form, applied to one tree, and what the tree holds
// after. The fixtures are the fuzz test's seeds too.

// codexBase is the tree every fixture is applied to.
var codexBase = map[string]string{
	"src/app.py":   "def greet():\nprint(\"Hi\")\n",
	"obsolete.txt": "old\n",
	"notes.txt":    "a\nb\nc\n",
	"calc.py":      "class BaseClass:\n    def method(self):\n        return 1\n\nclass Other:\n    def method(self):\n        return 1\n",
	"tail.txt":     "x\nend\nx\nend\n",
	"crlf.txt":     "one\r\ntwo\r\n",
	"many.go":      "package many\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n\nfunc C() int {\n\treturn 3\n}\n",
}

// codexFixtures are the documented forms: the patch, and each path it
// changes with what the path holds after ("" for absent).
var codexFixtures = []struct {
	name  string
	patch string
	after map[string]string
}{
	{"the documented example: add, update with a move and an @@ line, delete", `*** Begin Patch
*** Add File: hello.txt
+Hello world
*** Update File: src/app.py
*** Move to: src/main.py
@@ def greet():
-print("Hi")
+print("Hello, world!")
*** Delete File: obsolete.txt
*** End Patch
`, map[string]string{"hello.txt": "Hello world\n", "src/app.py": "", "src/main.py": "def greet():\nprint(\"Hello, world!\")\n", "obsolete.txt": ""}},
	{"add a file of several lines, one of them empty", "*** Begin Patch\n*** Add File: docs/readme.md\n+# Title\n+\n+Body.\n*** End Patch\n",
		map[string]string{"docs/readme.md": "# Title\n\nBody.\n"}},
	{"delete a file", "*** Begin Patch\n*** Delete File: obsolete.txt\n*** End Patch\n", map[string]string{"obsolete.txt": ""}},
	{"update with context lines and no @@", "*** Begin Patch\n*** Update File: notes.txt\n a\n-b\n+B\n c\n*** End Patch\n",
		map[string]string{"notes.txt": "a\nB\nc\n"}},
	{"update with several @@ chunks in order", `*** Begin Patch
*** Update File: many.go
@@ func A() int {
-	return 1
+	return 10
@@ func C() int {
-	return 3
+	return 30
*** End Patch
`, map[string]string{"many.go": "package many\n\nfunc A() int {\n\treturn 10\n}\n\nfunc B() int {\n\treturn 2\n}\n\nfunc C() int {\n\treturn 30\n}\n"}},
	{"two @@ lines in a row jump to a repeated block", `*** Begin Patch
*** Update File: calc.py
@@ class Other:
@@     def method(self):
-        return 1
+        return 2
*** End Patch
`, map[string]string{"calc.py": "class BaseClass:\n    def method(self):\n        return 1\n\nclass Other:\n    def method(self):\n        return 2\n"}},
	{"a move with no change of content", "*** Begin Patch\n*** Update File: notes.txt\n*** Move to: archive/notes.txt\n*** End Patch\n",
		map[string]string{"notes.txt": "", "archive/notes.txt": "a\nb\nc\n"}},
	{"*** End of File anchors a chunk at the end", "*** Begin Patch\n*** Update File: tail.txt\n@@\n end\n+tail\n*** End of File\n*** End Patch\n",
		map[string]string{"tail.txt": "x\nend\nx\nend\ntail\n"}},
	{"a chunk of only + lines adds at the end", "*** Begin Patch\n*** Update File: notes.txt\n@@\n+d\n*** End Patch\n",
		map[string]string{"notes.txt": "a\nb\nc\nd\n"}},
	{"a patch written with CRLF line endings", "*** Begin Patch\r\n*** Update File: crlf.txt\r\n one\r\n-two\r\n+2\r\n*** End Patch\r\n",
		map[string]string{"crlf.txt": "one\r\n2\r\n"}},
	{"the last line of a file removed", "*** Begin Patch\n*** Update File: notes.txt\n b\n-c\n*** End of File\n*** End Patch\n",
		map[string]string{"notes.txt": "a\nb\n"}},
}

// codexTree is a tree holding codexBase.
func codexTree(t *testing.T) (*Tree, string) {
	t.Helper()
	tr, root := newTree(t, Options{})
	for p, c := range codexBase {
		put(t, root, p, c)
	}
	return tr, root
}

func TestPatchAppliesCodexsDocumentedForms(t *testing.T) {
	for _, fx := range codexFixtures {
		t.Run(fx.name, func(t *testing.T) {
			tr, root := codexTree(t)
			_, err := tr.Patch(bg, PatchArgs{Patch: fx.patch})
			require.NoError(t, err)
			for p, want := range fx.after {
				if want == "" {
					assert.NoFileExists(t, filepath.Join(root, filepath.FromSlash(p)))
					continue
				}
				assert.Equal(t, want, content(t, root, p), p)
			}
			for p, c := range codexBase {
				if _, changed := fx.after[p]; !changed {
					assert.Equal(t, c, content(t, root, p), "%s is not in the patch", p)
				}
			}
		})
	}
}

// FuzzParsePatch holds the parser and the patch: no input panics, an input
// that does not parse is a fault, and one that parses either applies whole
// (each file as the result says) or leaves the tree as it was.
func FuzzParsePatch(f *testing.F) {
	for _, fx := range codexFixtures {
		f.Add(fx.patch)
	}
	f.Add("*** Begin Patch\n*** Update File: notes.txt\n a\n-b\n+B\n*** Update File: nope.txt\n-x\n+y\n*** End Patch\n")
	f.Add("*** Begin Patch\n*** Update File: notes.txt\n*** Move to: tail.txt\n*** End Patch\n")
	f.Add("*** Begin Patch\n*** Add File: notes.txt/x\n+x\n*** End Patch\n")
	// the generator's patches, for their shapes: over this tree they miss
	for _, seed := range patchSeeds[:8] {
		f.Add(generate(seed).patch)
	}
	f.Fuzz(func(t *testing.T, text string) {
		hunks, err := ParsePatch(text)
		if err != nil {
			require.NotNil(t, fault.As(err), "%v", err)
			return
		}
		require.NotEmpty(t, hunks)
		tr, root := codexTree(t)
		was := snapshot(t, root)
		r, err := tr.Patch(bg, PatchArgs{Patch: text})
		if err != nil {
			require.NotNil(t, fault.As(err), "%v", err)
			assert.Equal(t, was, snapshot(t, root), "a patch refused leaves the tree as it was: %v", err)
			return
		}
		for _, pf := range r.Files {
			abs := filepath.Join(root, filepath.FromSlash(pf.Path))
			if pf.Op == "D" {
				assert.NoFileExists(t, abs)
				continue
			}
			b, err := os.ReadFile(abs)
			require.NoError(t, err, pf.Path)
			assert.Equal(t, pf.After, Hash(b), pf.Path)
			if pf.From != "" {
				assert.NoFileExists(t, filepath.Join(root, filepath.FromSlash(pf.From)))
			}
		}
	})
}
