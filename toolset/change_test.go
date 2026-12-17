package toolset_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/toolset"
)

func (f *fixture) onDisk(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.sp.Root, path))
	require.NoError(t, err)
	return string(b)
}

func v(content string) string { return contract.Version([]byte(content)) }

// `write` creates a file with its parents and answers the versions before
// and after, and the receipt the change is kept as.
func TestWriteCreatesAndSaysTheVersions(t *testing.T) {
	f := newFixture(t, nil)
	w := f.ok(t, "write", map[string]any{"path": "pkg/deep/new.go", "content": "package deep\n\nvar X = 1"})
	assert.Equal(t, map[string]any{"path": "pkg/deep/new.go", "version": v("package deep\n\nvar X = 1"), "bytes": float64(len("package deep\n\nvar X = 1")), "lines": float64(3), "executable": false,
		"files": []any{map[string]any{"path": "pkg/deep/new.go", "before": "absent", "after": v("package deep\n\nvar X = 1")}}, "receipt": "r1"}, w)
	assert.NotContains(t, w, "before_kept", "what was there before is kept, and that is said by saying nothing")
	assert.Equal(t, "package deep\n\nvar X = 1", f.onDisk(t, "pkg/deep/new.go"))
	assert.Equal(t, w["version"], f.ok(t, "stat", map[string]any{"path": "pkg/deep/new.go"})["version"], "the version stat and read give")

	// naming `absent` creates too; naming a version for a path where nothing is does not
	f.ok(t, "write", map[string]any{"path": "b.txt", "content": "b\n", "version": "absent"})
	ref := f.refused(t, "write", map[string]any{"path": "c.txt", "content": "c\n", "version": "0123456789ab"}, "conflict.version")
	assert.Contains(t, ref.Now, "absent")
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "c.txt"))
}

// Over a file that exists a version is required, and a caller that names
// one is held to it; each refusal says the version the file is at.
func TestWriteOverAFileIsHeldToItsVersion(t *testing.T) {
	f := newFixture(t, nil)
	at := v(enginetest.CalcGo)

	ref := f.refused(t, "write", map[string]any{"path": "calc.go", "content": "package calc\n"}, "conflict.version_required")
	assert.Contains(t, ref.Now, at)
	assert.Contains(t, ref.Next, at, "the call that works next is given whole")
	ref = f.refused(t, "write", map[string]any{"path": "calc.go", "content": "package calc\n", "version": "000000000000"}, "conflict.version")
	assert.Equal(t, "calc.go is at version "+at, ref.Now)
	f.refused(t, "write", map[string]any{"path": "calc.go", "content": "package calc\n", "version": "absent"}, "conflict.version")
	assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"), "a refused write changes nothing")

	require.NoError(t, os.Chmod(filepath.Join(f.sp.Root, "calc.go"), 0o755))
	w := f.ok(t, "write", map[string]any{"path": "calc.go", "content": "package calc\n", "version": at})
	assert.Equal(t, []any{map[string]any{"path": "calc.go", "before": at, "after": v("package calc\n")}}, w["files"])
	fi, err := os.Stat(filepath.Join(f.sp.Root, "calc.go"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm(), "the file's mode is kept")

	// the content the file already holds succeeds at any version, or none:
	// a call sent twice is not refused the second time
	for _, version := range []any{nil, at, "000000000000"} {
		args := map[string]any{"path": "calc.go", "content": "package calc\n"}
		if version != nil {
			args["version"] = version
		}
		again := f.ok(t, "write", args)
		assert.Equal(t, []any{map[string]any{"path": "calc.go", "before": v("package calc\n"), "after": v("package calc\n")}}, again["files"], "nothing changed")
	}
}

// What `write` will not write is refused with the contract's code, and
// nothing is written.
func TestWriteRefusals(t *testing.T) {
	f := newFixture(t, nil)
	f.refused(t, "write", map[string]any{"path": "a.go", "content": "package a\n// ... rest of the file unchanged\n"}, "req.invalid.placeholder")
	ref := f.refused(t, "write", map[string]any{"path": ".github/workflows/ci.yml", "content": "x"}, "auth.forbidden.write")
	assert.Contains(t, ref.Now, "protected list")
	f.refused(t, "write", map[string]any{"path": "../outside.txt", "content": "x"}, "req.invalid.path")
	f.refused(t, "write", map[string]any{"path": "", "content": "x"}, "req.invalid.params")
	f.refused(t, "write", map[string]any{"path": "x.txt"}, "req.invalid.params")
	require.NoError(t, os.Mkdir(filepath.Join(f.sp.Root, "dir"), 0o755))
	f.refused(t, "write", map[string]any{"path": "dir", "content": "x"}, "req.invalid.params")
	ref = f.refused(t, "write", map[string]any{"path": "big.txt", "content": strings.Repeat("x", contract.TextBytes+1)}, "req.too_large")
	assert.Equal(t, "content", ref.Details["field"])
	for _, p := range []string{"a.go", "x.txt", "big.txt", ".github"} {
		assert.NoFileExists(t, filepath.Join(f.sp.Root, p))
	}
	// a path the configuration hides is hidden from a write as from a read
	g := newFixture(t, func(f *enginetest.Fixture) { f.Policy.DenyRead = []string{"secrets/**"} })
	g.refused(t, "write", map[string]any{"path": "secrets/key.pem", "content": "x"}, "auth.forbidden.read")
}

// Where no command can run (no confinement, and none chosen) no check is
// run: the argument is in the schema, a call that carries it is refused with
// the contract's code and the step that works, and nothing is changed. It is
// never taken and passed by.
func TestACheckIsRefusedAndNothingChanges(t *testing.T) {
	f := newFixture(t, func(f *enginetest.Fixture) { f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), "" })
	require.NotContains(t, f.names(), "shell")
	assert.Equal(t, false, f.ok(t, "workspace", nil)["checks"])
	check := map[string]any{"command": "go vet ./..."}
	ref := f.refused(t, "write", map[string]any{"path": "n.go", "content": "package n\n", "check": check}, "unavailable.check")
	assert.Equal(t, "check", ref.Details["field"])
	assert.Contains(t, ref.Next, "without check")
	assert.Equal(t, "no", ref.Retry)
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "n.go"))

	ref = f.refused(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}, "check": check}, "unavailable.check")
	assert.Contains(t, ref.Next, "call edit again without check")

	// a model reads an argument's own description when it chooses what to
	// send: that is where it is told the argument is refused (rule 1.4a)
	for _, d := range f.reg.Defs() {
		if d.Name != "write" && d.Name != "edit" {
			continue
		}
		said := d.Input["properties"].(map[string]any)["check"].(map[string]any)["description"].(string)
		assert.Equal(t, "(Not offered here: a call that sends it is refused.)", said, "%s: said as refused, and nothing else", d.Name)
		for field, f := range d.Input["properties"].(map[string]any)["check"].(map[string]any)["properties"].(map[string]any) {
			assert.NotContains(t, f, "description", "%s: check.%s is not described where check is not offered", d.Name, field)
		}
		assert.Contains(t, d.Description, "no tool here reads or reverts one.", "%s, where nothing restores", d.Name)
		assert.NotContains(t, d.Description, "restore_files", d.Name)
	}
	// where snapshots are on, the way back is the refusal's to name, when
	// a change could not be put back (notPutBack), and not the description's
	g := snapFixture(t, engine.Snapshots{})
	for _, name := range []string{"write", "edit", "patch", "change"} {
		said := g.describes(t, name)
		assert.Contains(t, said, "no tool here reads or reverts one.", name)
	}
	assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))

	for _, d := range f.reg.Defs() {
		if d.Name == "write" || d.Name == "edit" || d.Name == "patch" || d.Name == "change" {
			assert.Contains(t, d.Input["properties"], "check", "%s: the argument stays in the schema, so the refusal is the contract's", d.Name)
			// that a check is not run here is said by the argument and the
			// refusal, which names the way: run the command with shell after
			assert.NotContains(t, d.Description, "`check`", d.Name)
			args := map[string]map[string]any{
				"write":  {"path": "n.go", "content": "package n\n"},
				"edit":   {"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}},
				"patch":  {"patch": "*** Begin Patch\n*** Add File: n.go\n+package n\n*** End Patch\n"},
				"change": {"operations": []any{map[string]any{"op": "write", "path": "n.go", "content": "package n\n"}}},
			}[d.Name]
			args["check"] = check
			ref := f.refused(t, d.Name, args, "unavailable.check")
			assert.Contains(t, ref.Next, "this workspace lists no tool that runs a command", d.Name)
			assert.NotContains(t, ref.Next, "shell", d.Name)
		}
	}

	// the engine's own configured check is another thing under the same
	// word, and the tools are not made over a policy that sets one
	h := enginetest.NewFixture(t)
	h.Policy.Check = map[string]string{"go": "gofmt -l"}
	sp, err := h.Open(t, "w1", enginetest.Open{})
	require.NoError(t, err)
	_, err = toolset.New(toolset.Config{Engine: sp.Engine})
	assert.ErrorContains(t, err, "remove `check` from the policy", "said so that a person configuring a daemon can act on it")
	assert.ErrorContains(t, err, "for go")
}

// `edit` replaces what occurs once, says the region it changed and the
// receipt the change is kept as, and takes a version only to be held to it.
func TestEdit(t *testing.T) {
	f := newFixture(t, nil)
	at := v(enginetest.CalcGo)
	fixed := strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1)

	f.refused(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}, "version": "000000000000"}, "conflict.version")
	e := f.ok(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}})
	assert.Equal(t, map[string]any{"path": "calc.go", "version": v(fixed),
		"files":  []any{map[string]any{"path": "calc.go", "before": at, "after": v(fixed)}},
		"edits":  []any{map[string]any{"status": "applied", "line": float64(3)}},
		"region": "1: package calc\n2: \n3: func Add(a, b int) int { return a + b }\n", "receipt": "r1"}, e)
	assert.Equal(t, fixed, f.onDisk(t, "calc.go"))

	// held to a version it names
	e = f.ok(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "Add", "new": "Sum"}}, "version": v(fixed)})
	assert.Equal(t, "r2", e["receipt"], "each change its own")
	assert.NotContains(t, e, "drifted")

	// every occurrence, when asked
	f.write(t, "many.txt", "x = 1\nx = 2\nx = 3\n")
	e = f.ok(t, "edit", map[string]any{"path": "many.txt", "edits": []any{map[string]any{"old": "x", "new": "y", "replace_all": true}}})
	assert.Equal(t, "y = 1\ny = 2\ny = 3\n", f.onDisk(t, "many.txt"))
	assert.Equal(t, "1: y = 1\n2: y = 2\n3: y = 3\n", e["region"])

	// the file's line endings are kept
	f.write(t, "crlf.txt", "one\r\ntwo\r\n")
	f.ok(t, "edit", map[string]any{"path": "crlf.txt", "edits": []any{map[string]any{"old": "one\ntwo", "new": "1\n2"}}})
	assert.Equal(t, "1\r\n2\r\n", f.onDisk(t, "crlf.txt"))
}

// An old string that is not there is refused with the file's closest lines,
// quoted so that their whitespace is exact; one that occurs more than once
// with the lines it is at. Each is one line a model can act on.
func TestEditRefusalsSayWhatTheFileHolds(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "app.py", "def run():\n\tx = load()\n\treturn x\n\ndef stop():\n\treturn None\n")

	ref := f.refused(t, "edit", map[string]any{"path": "app.py", "edits": []any{map[string]any{"old": "def run():\n    x = load()\n", "new": "def run():\n    x = fetch()\n"}}}, "not_found.edit_match")
	assert.Contains(t, ref.Now, `1: "def run():" | 2: "\tx = load()"`, "the tab the caller wrote as spaces is shown as it is")
	assert.Contains(t, ref.Now, "the file is unchanged")
	assert.Contains(t, ref.Next, "closest lines")
	assert.NotContains(t, ref.Reason+ref.Now+ref.Next, "old_string", "the arguments are named as this tool names them")

	ref = f.refused(t, "edit", map[string]any{"path": "app.py", "edits": []any{map[string]any{"old": "zzz", "new": "\treturn None"}}}, "not_found.edit_match")
	assert.Contains(t, ref.Now, "no line of it is in the file")
	assert.Contains(t, ref.Now, "new is already in the file at line 6, so the edit may already be applied")
	assert.Contains(t, ref.Next, "read the file")

	ref = f.refused(t, "edit", map[string]any{"path": "app.py", "edits": []any{map[string]any{"old": "return", "new": "yield"}}}, "conflict.edit_ambiguous")
	assert.Contains(t, ref.Reason, "occurs 2 times")
	assert.Contains(t, ref.Now, "lines 3, 6")
	assert.Contains(t, ref.Next, "replace_all")

	f.refused(t, "edit", map[string]any{"path": "app.py", "edits": []any{map[string]any{"old": "", "new": "x"}}}, "req.invalid.params")
	ref = f.refused(t, "edit", map[string]any{"path": "app.py", "edits": []any{map[string]any{"old": "x", "new": "x"}}}, "req.invalid.params")
	assert.Equal(t, "edits[0].new", ref.Details["field"])
	f.refused(t, "edit", map[string]any{"path": "app.py", "edits": []any{}}, "req.invalid.params")
	ref = f.refused(t, "edit", map[string]any{"path": "ap.py", "edits": []any{map[string]any{"old": "a", "new": "b"}}}, "not_found.file")
	assert.Contains(t, ref.Now, "app.py", "the nearest path")
	f.write(t, "blob.bin", "a\x00b")
	f.refused(t, "edit", map[string]any{"path": "blob.bin", "edits": []any{map[string]any{"old": "a", "new": "b"}}}, "req.invalid.binary")
	f.refused(t, "edit", map[string]any{"path": ".npmrc", "edits": []any{map[string]any{"old": "a", "new": "b"}}}, "auth.forbidden.write")
	ref = f.refused(t, "edit", map[string]any{"path": "app.py", "edits": []any{map[string]any{"old": strings.Repeat("o", 40<<10), "new": strings.Repeat("n", 40<<10)}}}, "req.too_large")
	assert.Equal(t, "edits", ref.Details["field"])
	assert.Equal(t, "def run():\n\tx = load()\n\treturn x\n\ndef stop():\n\treturn None\n", f.onDisk(t, "app.py"))
}

// With several edits those that match are applied and each one's outcome
// is said; when none applies the call is refused with every reason.
func TestEditWithSeveralEdits(t *testing.T) {
	f := newFixture(t, nil)
	src := "alpha = 1\nbeta = 2\ngamma = 3\nbeta_again = beta\n"
	f.write(t, "vars.txt", src)
	edits := []any{
		map[string]any{"old": "alpha = 1", "new": "alpha = 10"},
		map[string]any{"old": "delta = 4", "new": "delta = 40"},
		map[string]any{"old": "beta", "new": "b"},
		map[string]any{"old": "gamma = 3", "new": "gamma = 30"},
	}
	e := f.ok(t, "edit", map[string]any{"path": "vars.txt", "edits": edits})
	out := e["edits"].([]any)
	require.Len(t, out, 4)
	assert.Equal(t, map[string]any{"status": "applied", "line": float64(1)}, out[0])
	assert.Equal(t, "no_match", out[1].(map[string]any)["status"])
	assert.Contains(t, out[1].(map[string]any)["reason"], "old was not found")
	assert.Equal(t, "ambiguous", out[2].(map[string]any)["status"])
	assert.Contains(t, out[2].(map[string]any)["reason"], "occurs 3 times, starting at lines 2, 4, 4")
	assert.Equal(t, map[string]any{"status": "applied", "line": float64(3)}, out[3])
	assert.Equal(t, "alpha = 10\nbeta = 2\ngamma = 30\nbeta_again = beta\n", f.onDisk(t, "vars.txt"))
	assert.Equal(t, v(f.onDisk(t, "vars.txt")), e["version"])

	// two that touch the same text are neither applied
	e = f.ok(t, "edit", map[string]any{"path": "vars.txt", "edits": []any{
		map[string]any{"old": "alpha = 10", "new": "alpha = 11"}, map[string]any{"old": "= 10\nbeta", "new": "= 12\nbeta"}, map[string]any{"old": "gamma", "new": "g"}}})
	out = e["edits"].([]any)
	assert.Equal(t, "overlap", out[0].(map[string]any)["status"])
	assert.Equal(t, "overlap", out[1].(map[string]any)["status"])
	assert.NotContains(t, out[0].(map[string]any)["reason"], "old_string")
	assert.Equal(t, "applied", out[2].(map[string]any)["status"])

	before := f.onDisk(t, "vars.txt")
	ref := f.refused(t, "edit", map[string]any{"path": "vars.txt", "edits": []any{
		map[string]any{"old": "nothing here", "new": "x"}, map[string]any{"old": "beta", "new": "b"}}}, "not_found.edit_match")
	assert.Contains(t, ref.Reason, "none of the 2 edits applied")
	assert.Contains(t, ref.Now, "edit 1: old was not found")
	assert.Contains(t, ref.Now, "edit 2: old occurs 3 times")
	assert.Equal(t, before, f.onDisk(t, "vars.txt"))
}

// `drifted` says that something other than the changing tools changed the
// file since they last did: only when the caller named no version, and
// only of a file these tools changed lately.
func TestEditSaysWhenTheFileDrifted(t *testing.T) {
	f := newFixture(t, nil)
	one := map[string]any{"old": "a - b", "new": "a + b"}
	e := f.ok(t, "edit", map[string]any{"path": "calc.go", "edits": []any{one}})
	assert.NotContains(t, e, "drifted", "nothing is known of a file the tools had not changed, and nothing is said")

	f.write(t, "calc.go", f.onDisk(t, "calc.go")+"\n// added by a command\n")
	e = f.ok(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a + b", "new": "a * b"}}})
	assert.Equal(t, true, e["drifted"])
	assert.Contains(t, f.onDisk(t, "calc.go"), "// added by a command", "the other change is kept")

	e = f.ok(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a * b", "new": "a / b"}}})
	assert.Equal(t, false, e["drifted"], "the tools' own change is no drift, and that is said: it is not the same as not knowing")

	f.write(t, "calc.go", f.onDisk(t, "calc.go")+"// and again\n")
	e = f.ok(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a / b", "new": "a % b"}}, "version": v(f.onDisk(t, "calc.go"))})
	assert.NotContains(t, e, "drifted", "a caller that named the version saw the change")
}

// An edit's region is bounded: a long line is cut as read cuts it, and a
// region past what one result carries says where it stops.
func TestEditsRegionIsBounded(t *testing.T) {
	f := newFixture(t, nil)
	var b strings.Builder
	for i := range 150 {
		fmt.Fprintf(&b, "%s target %d\n", strings.Repeat("x", 1500), i)
	}
	f.write(t, "wide.txt", b.String())
	e := f.ok(t, "edit", map[string]any{"path": "wide.txt", "edits": []any{map[string]any{"old": "target", "new": "landed", "replace_all": true}}})
	region := e["region"].(string)
	assert.LessOrEqual(t, len(region), 49<<10)
	assert.True(t, strings.HasSuffix(region, "[the region is cut here; read the file to see the rest]\n"), "it says it was cut, and how to see the rest")
	assert.Equal(t, 150, strings.Count(f.onDisk(t, "wide.txt"), "landed"), "the edit itself is whole")
}

// A script is made one by the call that writes it: write takes
// `executable`, and stat and list say whether a file may be run. The first
// real use of the daemon ran chmod in the shell after every script, and
// could not see the mode it had set (docs/notes/first-sessions-report.md).
func TestWriteMakesAScriptAndStatAndListSayIt(t *testing.T) {
	f := newFixture(t, nil)
	mode := func(path string) os.FileMode {
		fi, err := os.Stat(filepath.Join(f.sp.Root, path))
		require.NoError(t, err)
		return fi.Mode().Perm()
	}
	script := "#!/bin/sh\necho hello\n"

	// a new file is not run unless the caller says so
	plain := f.ok(t, "write", map[string]any{"path": "bin/plain.sh", "content": script})
	assert.Equal(t, false, plain["executable"])
	assert.Equal(t, os.FileMode(0o644), mode("bin/plain.sh"))
	made := f.ok(t, "write", map[string]any{"path": "bin/run.sh", "content": script, "executable": true})
	assert.Equal(t, true, made["executable"])
	assert.Equal(t, os.FileMode(0o755), mode("bin/run.sh"))
	assert.Equal(t, true, f.ok(t, "stat", map[string]any{"path": "bin/run.sh"})["executable"])
	assert.Equal(t, false, f.ok(t, "stat", map[string]any{"path": "bin/plain.sh"})["executable"])
	assert.NotContains(t, f.ok(t, "stat", map[string]any{"path": "bin"}), "executable", "said of a file, not of a directory")
	listed := map[string]any{}
	for _, e := range f.ok(t, "list", map[string]any{"path": "bin"})["entries"].([]any) {
		m := e.(map[string]any)
		listed[m["path"].(string)] = m["executable"]
	}
	assert.Equal(t, map[string]any{"bin/plain.sh": nil, "bin/run.sh": true}, listed, "list says it of a file that may be run, and nothing of one that may not")

	// the same content with `executable` changes the mode alone: the
	// version is of the content, and no version is asked for
	same := f.ok(t, "write", map[string]any{"path": "bin/plain.sh", "content": script, "executable": true})
	assert.Equal(t, true, same["executable"])
	assert.Equal(t, plain["version"], same["version"], "the mode is not part of the version")
	assert.Equal(t, os.FileMode(0o755), mode("bin/plain.sh"))

	// an overwrite that does not say keeps the mode; one that says false takes it away
	kept := f.ok(t, "write", map[string]any{"path": "bin/run.sh", "content": script + "echo again\n", "version": made["version"]})
	assert.Equal(t, true, kept["executable"], "an existing file stays as it is")
	assert.Equal(t, os.FileMode(0o755), mode("bin/run.sh"))
	off := f.ok(t, "write", map[string]any{"path": "bin/run.sh", "content": script + "echo again\n", "executable": false})
	assert.Equal(t, false, off["executable"])
	assert.Equal(t, os.FileMode(0o644), mode("bin/run.sh"))
	// an edit keeps it too
	f.ok(t, "write", map[string]any{"path": "bin/run.sh", "content": script, "version": off["version"], "executable": true})
	f.ok(t, "edit", map[string]any{"path": "bin/run.sh", "edits": []any{map[string]any{"old": "hello", "new": "goodbye"}}})
	assert.Equal(t, os.FileMode(0o755), mode("bin/run.sh"), "an edit keeps the file's mode")

	// it is held to the rules of a write, and it runs
	f.refused(t, "write", map[string]any{"path": ".husky/pre-commit", "content": script, "executable": true}, "auth.forbidden.write")
	f.refused(t, "write", map[string]any{"path": "bin/run.sh", "content": script, "executable": "yes"}, "req.invalid.params")
	assert.Equal(t, "goodbye\n", f.ok(t, "shell", map[string]any{"command": "./bin/run.sh"})["output"])
	for _, d := range f.reg.Defs() {
		if d.Name == "write" {
			assert.Contains(t, d.Description, "There is no chmod: give `executable`.")
			assert.LessOrEqual(t, len(d.Description), 1500)
		}
	}
}
