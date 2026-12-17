package standin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

func newServer(t *testing.T) (*Server, string) {
	t.Helper()
	root := t.TempDir()
	s, err := New(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(root)
	return s, real
}

// call runs a tool in process, as an embedder would.
func call(t *testing.T, s *Server, name string, args map[string]any) (map[string]any, *tool.Refusal) {
	t.Helper()
	raw, _ := json.Marshal(args)
	out, ref := s.Registry().Call(context.Background(), name, raw)
	if ref != nil {
		if err := ref.Check(); err != nil {
			t.Fatalf("%s: a refusal that is not whole: %v", name, err)
		}
		return nil, ref
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return m, nil
}

func mustCode(t *testing.T, ref *tool.Refusal, code string) {
	t.Helper()
	if ref == nil || ref.Code != code {
		t.Fatalf("want %s, got %v", code, ref)
	}
}

func TestWriteThenReadCarriesTheVersion(t *testing.T) {
	s, root := newServer(t)
	w, ref := call(t, s, "write", map[string]any{"path": "src/app.go", "content": "package app\n"})
	if ref != nil {
		t.Fatal(ref)
	}
	if before(w) != "absent" || w["lines"] != float64(1) || w["bytes"] != float64(12) {
		t.Errorf("write = %v", w)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "src/app.go")); string(b) != "package app\n" {
		t.Errorf("on disk: %q", b)
	}
	r, ref := call(t, s, "read", map[string]any{"path": "src/app.go"})
	if ref != nil {
		t.Fatal(ref)
	}
	if r["version"] != w["version"] || r["content"] != "1: package app\n" || r["cut"] != false || r["total_lines"] != float64(1) {
		t.Errorf("read = %v", r)
	}
	if v, _ := r["version"].(string); len(v) != 12 {
		t.Errorf("a version is 12 characters, got %q", v)
	}
}

func TestOverwritingNeedsTheVersionThatIsThere(t *testing.T) {
	s, root := newServer(t)
	w, _ := call(t, s, "write", map[string]any{"path": "a.txt", "content": "one\n"})

	_, ref := call(t, s, "write", map[string]any{"path": "a.txt", "content": "two\n"})
	mustCode(t, ref, "conflict.version_required")
	if !strings.Contains(ref.Now, w["version"].(string)) {
		t.Errorf("the refusal does not say the version the file is at: %s", ref.Now)
	}
	_, ref = call(t, s, "write", map[string]any{"path": "a.txt", "content": "two\n", "version": "000000000000"})
	mustCode(t, ref, "conflict.version")
	if b, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(b) != "one\n" {
		t.Fatalf("a refused write changed the file: %q", b)
	}
	w2, ref := call(t, s, "write", map[string]any{"path": "a.txt", "content": "two\n", "version": w["version"]})
	if ref != nil {
		t.Fatal(ref)
	}
	if before(w2) != w["version"] {
		t.Errorf("before = %v", before(w2))
	}
	if _, has := w2["receipt"]; has {
		t.Error("the stand-in keeps no receipt, and its write answered one")
	}
	// Creating with the version `absent` works; onto an existing file it does not.
	if _, ref := call(t, s, "write", map[string]any{"path": "new.txt", "content": "x", "version": "absent"}); ref != nil {
		t.Fatal(ref)
	}
	_, ref = call(t, s, "write", map[string]any{"path": "a.txt", "content": "x", "version": "absent"})
	mustCode(t, ref, "conflict.version")
}

func TestAPathOutsideTheRootIsRefused(t *testing.T) {
	s, root := newServer(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../x", "../../etc/passwd", "/etc/passwd", "a/../../x", "link/secret.txt", "link/new.txt", ""} {
		_, ref := call(t, s, "read", map[string]any{"path": path})
		mustCode(t, ref, "req.invalid.path")
		_, ref = call(t, s, "write", map[string]any{"path": path, "content": "x"})
		mustCode(t, ref, "req.invalid.path")
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Fatal("a write went through a symbolic link out of the root")
	}
	// An absolute path inside the root is taken.
	if _, ref := call(t, s, "write", map[string]any{"path": filepath.Join(root, "in.txt"), "content": "x"}); ref != nil {
		t.Fatal(ref)
	}
}

func TestReadRefusesWhatItCannotShow(t *testing.T) {
	s, root := newServer(t)
	_, ref := call(t, s, "read", map[string]any{"path": "missing.txt"})
	mustCode(t, ref, "not_found.file")
	if err := os.WriteFile(filepath.Join(root, "blob"), []byte{'a', 0, 'b'}, 0o644); err != nil {
		t.Fatal(err)
	}
	_, ref = call(t, s, "read", map[string]any{"path": "blob"})
	mustCode(t, ref, "req.invalid.binary")
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, ref = call(t, s, "read", map[string]any{"path": "dir"})
	mustCode(t, ref, "req.invalid.params")
}

func TestReadPagesALongFile(t *testing.T) {
	s, root := newServer(t)
	var b strings.Builder
	for i := 1; i <= 4500; i++ {
		b.WriteString("x\n")
	}
	if err := os.WriteFile(filepath.Join(root, "long.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	r, _ := call(t, s, "read", map[string]any{"path": "long.txt"})
	if r["lines"] != "1-2000" || r["cut"] != true || r["next_offset"] != float64(2001) {
		t.Fatalf("first page = %v %v %v", r["lines"], r["cut"], r["next_offset"])
	}
	r, _ = call(t, s, "read", map[string]any{"path": "long.txt", "offset": 4001, "limit": 100})
	if r["lines"] != "4001-4100" || r["cut"] != true {
		t.Fatalf("a limited page = %v %v", r["lines"], r["cut"])
	}
	r, _ = call(t, s, "read", map[string]any{"path": "long.txt", "offset": 4401})
	if r["lines"] != "4401-4500" || r["cut"] != false {
		t.Fatalf("last page = %v %v", r["lines"], r["cut"])
	}
	if _, has := r["next_offset"]; has {
		t.Error("the last page names a next offset")
	}
}

func TestReadPastTheEndIsRefusedWithTheLineCount(t *testing.T) {
	s, root := newServer(t)
	if err := os.WriteFile(filepath.Join(root, "three.txt"), []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, ref := call(t, s, "read", map[string]any{"path": "three.txt", "offset": 4})
	mustCode(t, ref, "req.invalid.params")
	if !strings.Contains(ref.Now, "3 lines") || ref.Details["field"] != "offset" {
		t.Errorf("the refusal does not say the line count and the field: %s, %v", ref.Now, ref.Details)
	}
	// The last line is still readable, and an empty file reads as an empty range.
	r, ref := call(t, s, "read", map[string]any{"path": "three.txt", "offset": 3})
	if ref != nil || r["content"] != "3: c\n" {
		t.Errorf("the last line: %v, %v", r, ref)
	}
	if err := os.WriteFile(filepath.Join(root, "empty.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r, ref = call(t, s, "read", map[string]any{"path": "empty.txt"})
	if ref != nil || r["total_lines"] != float64(0) || r["content"] != "" || r["cut"] != false || r["lines"] != "0-0" {
		t.Errorf("an empty file: %v, %v", r, ref)
	}
	_, ref = call(t, s, "read", map[string]any{"path": "empty.txt", "offset": 2})
	mustCode(t, ref, "req.invalid.params")
}

func TestReadKeepsToItsByteBound(t *testing.T) {
	s, root := newServer(t)
	line := strings.Repeat("y", 1000) + "\n"
	if err := os.WriteFile(filepath.Join(root, "wide.txt"), []byte(strings.Repeat(line, 200)), 0o644); err != nil {
		t.Fatal(err)
	}
	r, _ := call(t, s, "read", map[string]any{"path": "wide.txt"})
	content := r["content"].(string)
	if len(content) > maxTextBytes || r["cut"] != true {
		t.Fatalf("%d bytes, cut %v", len(content), r["cut"])
	}
	_, last, _ := strings.Cut(r["lines"].(string), "-")
	if fmt.Sprint(r["next_offset"]) != fmt.Sprint(atoi(t, last)+1) {
		t.Errorf("next_offset %v after lines %v", r["next_offset"], r["lines"])
	}
}

func TestWriteRefusesContentPastItsBound(t *testing.T) {
	s, _ := newServer(t)
	_, ref := call(t, s, "write", map[string]any{"path": "big.txt", "content": strings.Repeat("z", maxTextBytes+1)})
	mustCode(t, ref, "req.too_large")
}

func TestShellRunsInTheRootAndReportsTheExit(t *testing.T) {
	s, root := newServer(t)
	r, ref := call(t, s, "standin_shell", map[string]any{"command": "pwd; echo to-stderr 1>&2; exit 3"})
	if ref != nil {
		t.Fatal(ref)
	}
	if r["exit"] != float64(3) || r["timed_out"] != false || r["cut"] != false {
		t.Errorf("shell = %v", r)
	}
	if out := r["output"].(string); !strings.Contains(out, root) || !strings.Contains(out, "to-stderr") {
		t.Errorf("output = %q", out)
	}
}

func TestShellGivesTheCommandNothingOfTheServersEnvironment(t *testing.T) {
	t.Setenv("STANDIN_TEST_SECRET", "do-not-leak")
	s, _ := newServer(t)
	r, _ := call(t, s, "standin_shell", map[string]any{"command": "env"})
	if strings.Contains(r["output"].(string), "do-not-leak") {
		t.Fatal("the command saw the server's environment")
	}
}

func TestShellCutsLongOutputAndSaysHowMuch(t *testing.T) {
	s, _ := newServer(t)
	r, _ := call(t, s, "standin_shell", map[string]any{"command": "i=0; while [ $i -lt 5000 ]; do echo 0123456789; i=$((i+1)); done; echo THE-END"})
	out := r["output"].(string)
	if r["cut"] != true || r["output_bytes"] != float64(55008) || r["cut_bytes"] != float64(55008-maxOutputBytes) {
		t.Fatalf("cut %v, output_bytes %v, cut_bytes %v", r["cut"], r["output_bytes"], r["cut_bytes"])
	}
	if !strings.HasPrefix(out, "0123456789\n") || !strings.HasSuffix(out, "THE-END\n") || !strings.Contains(out, "bytes left out") {
		t.Errorf("the head, the tail or the marker is missing")
	}
}

func TestShellReportsACommandKilledAtItsDeadline(t *testing.T) {
	// A context whose deadline has passed stands for a timeout that ran out;
	// the test waits on nothing.
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	res, err := runShell(ctx, t.TempDir(), shellArgs{Command: "echo never"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.Exit != -1 {
		t.Errorf("res = %+v", res)
	}
}

func TestShellRefusesATimeoutPastTheCeiling(t *testing.T) {
	s, _ := newServer(t)
	_, ref := call(t, s, "standin_shell", map[string]any{"command": "true", "timeout": maxTimeoutSec + 1})
	mustCode(t, ref, "req.invalid.params")
}

func TestHeadAndTail(t *testing.T) {
	if s, cut := headAndTail([]byte("short"), 10); s != "short" || cut != 0 {
		t.Errorf("%q %d", s, cut)
	}
	s, cut := headAndTail([]byte("aaaaabbbbbccccc"), 10)
	if cut != 5 || !strings.HasPrefix(s, "aaaaa") || !strings.HasSuffix(s, "ccccc") {
		t.Errorf("%q %d", s, cut)
	}
}

func TestNewRefusesABadRootAndABadAddedTool(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Error("no root was accepted")
	}
	file := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(file, nil, 0o644)
	if _, err := New(Config{Root: file}); err == nil {
		t.Error("a file was accepted as the root")
	}
	taken := tool.Tool{Def: tool.Def{Name: "read", Description: "x", Input: map[string]any{"type": "object"}, Output: map[string]any{"type": "object"}},
		Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]any{}, nil }}
	if _, err := New(Config{Root: t.TempDir(), Tools: []tool.Tool{taken}}); err == nil {
		t.Error("an added tool took the name of one of the three")
	}
}

func TestDefsAreTheListAsData(t *testing.T) {
	s, _ := newServer(t)
	var names []string
	for _, d := range s.Defs() {
		names = append(names, d.Name)
		if d.Description == "" || d.Input == nil || d.Output == nil {
			t.Errorf("%s: an incomplete definition", d.Name)
		}
	}
	if got := strings.Join(names, ","); got != "read,standin_shell,workspace,write" {
		t.Errorf("names = %s", got)
	}
	// Only read and workspace are read-only, and the hints say so.
	for _, d := range s.Defs() {
		if d.Hints.ReadOnly != (d.Name == "read" || d.Name == "workspace") {
			t.Errorf("%s: read-only hint %v", d.Name, d.Hints.ReadOnly)
		}
	}
}

// before is the version a write's result says the file was at.
func before(w map[string]any) any {
	files, _ := w["files"].([]any)
	if len(files) != 1 {
		return nil
	}
	return files[0].(map[string]any)["before"]
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The stand-in says what it leaves out, and holds to it: a write that
// carries a check is refused and writes nothing.
func TestTheStandInSaysWhatItDoesNotKeep(t *testing.T) {
	s, root := newServer(t)
	ws, ref := call(t, s, "workspace", map[string]any{})
	if ref != nil {
		t.Fatal(ref)
	}
	if ws["contract"] != "workspace/1" || ws["receipts"] != false || ws["checks"] != false || ws["root"] != root {
		t.Errorf("workspace = %v", ws)
	}
	if got := fmt.Sprint(ws["tools"]); got != "[read standin_shell workspace write]" {
		t.Errorf("tools = %s", got)
	}
	_, ref = call(t, s, "write", map[string]any{"path": "c.txt", "content": "x\n", "check": map[string]any{"command": "true"}})
	mustCode(t, ref, "unavailable.check")
	if _, err := os.Stat(filepath.Join(root, "c.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a write refused for its check wrote the file: %v", err)
	}
}

// A tool listed under the contract's name has the contract's definition: its
// schemas and its text form, with a description of the stand-in's own. The
// command runner is not the contract's shell and does not take its name.
func TestTheContractsNamesHaveTheContractsDefinitions(t *testing.T) {
	s, _ := newServer(t)
	for _, d := range s.Defs() {
		want, ok := contract.Def(d.Name)
		if d.Name == "standin_shell" {
			if ok {
				t.Fatal("standin_shell is a name of the contract's")
			}
			if !strings.HasPrefix(d.Description, "The stand-in's own command runner, not workspace/1's tool of processes") {
				t.Errorf("standin_shell's first sentence does not say what it is: %s", d.Description)
			}
			continue
		}
		if !ok {
			t.Fatalf("%s is not one of the contract's tools", d.Name)
		}
		got, _ := json.Marshal(map[string]any{"output": d.Output, "text": d.Text, "hints": d.Hints})
		wanted, _ := json.Marshal(map[string]any{"output": want.Output, "text": want.Text, "hints": want.Hints})
		if string(got) != string(wanted) {
			t.Errorf("%s: its result, text form or hints are not the contract's", d.Name)
		}
		if d.Name == contract.ToolWrite {
			// check is listed, and says first that it is not offered
			check := d.Input["properties"].(map[string]any)["check"].(map[string]any)
			if !strings.HasPrefix(check["description"].(string), "(Not offered here: a call that sends it is refused.) ") {
				t.Errorf("check's description: %s", check["description"])
			}
			delete(d.Input["properties"].(map[string]any), "check")
			delete(want.Input["properties"].(map[string]any), "check")
		}
		got, _ = json.Marshal(d.Input)
		wanted, _ = json.Marshal(want.Input)
		if string(got) != string(wanted) {
			t.Errorf("%s: its input schema is not the contract's", d.Name)
		}
	}
}

func TestWriteSaysAndSetsWhetherAFileMayBeRun(t *testing.T) {
	s, root := newServer(t)
	mode := func(path string) os.FileMode {
		t.Helper()
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	w, ref := call(t, s, "write", map[string]any{"path": "run.sh", "content": "echo hi\n", "executable": true})
	if ref != nil || w["executable"] != true || mode("run.sh")&0o100 == 0 {
		t.Fatalf("a script written executable: %v, %v, %v", w, ref, mode("run.sh"))
	}
	// Overwriting keeps the mode; the same content with executable false
	// changes the mode alone, at any version.
	w, ref = call(t, s, "write", map[string]any{"path": "run.sh", "content": "echo again\n", "version": w["version"]})
	if ref != nil || w["executable"] != true || mode("run.sh")&0o100 == 0 {
		t.Fatalf("an overwrite lost the mode: %v, %v, %v", w, ref, mode("run.sh"))
	}
	w2, ref := call(t, s, "write", map[string]any{"path": "run.sh", "content": "echo again\n", "executable": false})
	if ref != nil || w2["executable"] != false || mode("run.sh")&0o100 != 0 || before(w2) != w["version"] || w2["version"] != w["version"] {
		t.Fatalf("the same content without the bit: %v, %v, %v", w2, ref, mode("run.sh"))
	}
	// A new file left unsaid is not one that is run, and is readable.
	w, _ = call(t, s, "write", map[string]any{"path": "plain.txt", "content": "x\n"})
	if w["executable"] != false || mode("plain.txt") != 0o644 {
		t.Errorf("a plain file: %v, %v", w, mode("plain.txt"))
	}
}

func TestWriteRefusesWhatTheContractRefuses(t *testing.T) {
	s, root := newServer(t)
	_, ref := call(t, s, "write", map[string]any{"path": "a.go", "content": "package a\n// ...\n"})
	mustCode(t, ref, "req.invalid.placeholder")
	_, ref = call(t, s, "write", map[string]any{"path": "pointer", "content": "gitdir: ../elsewhere\n"})
	mustCode(t, ref, "auth.forbidden.write")
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, ref = call(t, s, "write", map[string]any{"path": "dir", "content": "x"})
	mustCode(t, ref, "req.invalid.params")
	// A version named for a file that is not there is held to.
	_, ref = call(t, s, "write", map[string]any{"path": "none.txt", "content": "x", "version": "0123456789ab"})
	mustCode(t, ref, "conflict.version")
	for _, p := range []string{"a.go", "pointer", "none.txt"} {
		if _, err := os.Stat(filepath.Join(root, p)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a refused write made %s", p)
		}
	}
}

// The stand-in lists no tool the contract says is not built yet
// (contract.Unbuilt), and not patch, which it does not have.
func TestTheStandInListsNoToolThatIsNotBuilt(t *testing.T) {
	s, _ := newServer(t)
	for _, d := range s.Registry().Defs() {
		if _, unbuilt := contract.Unbuilt()[d.Name]; unbuilt || d.Name == contract.ToolPatch {
			t.Errorf("the stand-in lists %s", d.Name)
		}
	}
}

// A credential rides beside a call (docs/workspace-1.md §3.7) and means
// something to git_fetch and git_push alone. The stand-in lists neither, so
// every tool it lists refuses the key without echoing it, and no tool
// echoes anything of a call's `_meta` back.
func TestTheStandInRefusesTheCredentialKeyAndNeverEchoesMeta(t *testing.T) {
	const token = "made-up-token-for-the-stand-in-0451"
	s, _ := newServer(t)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	cred := map[string]any{"remote": "https://example.invalid/app.git", "token": token, "operations": []any{"git_fetch"}, "expires_at": "2099-01-01T00:00:00Z"}
	args := map[string]map[string]any{
		"read": {"path": "a.txt"}, "write": {"path": "a.txt", "content": "x\n"}, "workspace": {}, "standin_shell": {"command": "echo ran"},
	}
	for name, a := range args {
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: a, Meta: map[string]any{contract.MetaCredential: cred}})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(res)
		if !res.IsError || !strings.Contains(string(raw), "req.invalid.params") || !strings.Contains(string(raw), "_meta."+contract.MetaCredential) {
			t.Errorf("%s: the key was not refused as it says: %s", name, raw)
		}
		if strings.Contains(string(raw), token) || strings.Contains(string(raw), "example.invalid") {
			t.Errorf("%s: the refusal echoes the credential: %s", name, raw)
		}
		// a call with other `_meta` is answered with none of it
		res, err = session.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: a, Meta: map[string]any{contract.MetaCall: "id-" + name, "marker/key": "echo-this-0451"}})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ = json.Marshal(res)
		if strings.Contains(string(raw), "echo-this-0451") || strings.Contains(string(raw), "marker/key") {
			t.Errorf("%s: the answer echoes a call's `_meta`: %s", name, raw)
		}
	}
}
