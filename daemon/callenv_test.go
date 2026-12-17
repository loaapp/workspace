package daemon_test

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/daemon"
)

// Environment values the caller supplies for one call (docs/workspace-1.md
// §3.7, §6.4): `shell` alone takes them, where the configuration says so
// (shell.caller_env), and a value is in the command's environment, redacted
// from its output as it is taken in, and in nothing else.

const envKey = "run.loa.workspace/env"

// callValue is the value these tests send: made up, long enough to be redacted.
const callValue = "made-up-call-value-for-an-environment-0451"

// envPlace is a confined daemon whose configuration is extra.
func envPlace(t *testing.T, extra string) *gitPlace {
	t.Helper()
	p, _ := confined(t)
	source := filepath.Join(filepath.Dir(p.root), "etc", "workspace.yaml")
	raw, err := os.ReadFile(source)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(source, append(raw, []byte(extra)...), 0o640))
	p.cfg, err = daemon.LoadConfig(source)
	require.NoError(t, err)
	g := &gitPlace{place: p}
	g.deps = p.deps()
	g.deps.Helper = helper(t)
	return g
}

func callEnv(extra map[string]any) map[string]any {
	env := map[string]any{"API_TOKEN": callValue, "REGION": "eu-west-1-0451"}
	for k, v := range extra {
		env[k] = v
	}
	return map[string]any{envKey: env}
}

// The value is in the command's environment and in no answer, no line of the
// log, no file of the workspace, the daemon's data or what is beside them,
// whether the call succeeded or was refused and whether its id was seen
// before; the command's output has it as its label.
func TestACallsEnvIsInTheCommandAndNeverInLogResultRefusalOrFile(t *testing.T) {
	g := envPlace(t, "shell:\n  caller_env: true\n")
	session, stop := g.connect(t)
	var seen strings.Builder
	call := func(name string, args, meta map[string]any) (string, bool) {
		t.Helper()
		out, refused := calledMeta(t, session, name, args, meta)
		seen.WriteString(out + "\n")
		return out, refused
	}
	out, refused := call("shell", map[string]any{"command": `echo "token=$API_TOKEN region=$REGION"; test "${#API_TOKEN}" = ` + strconv.Itoa(len(callValue)) + ` && echo whole`}, callEnv(nil))
	require.False(t, refused, out)
	assert.Contains(t, out, "token=[API_TOKEN]", "the output has the variable's label for the value")
	assert.Contains(t, out, "whole", "the command had the whole value")
	assert.Contains(t, out, "region=[REGION]")
	// a background process holds it while it runs, and a repeat of its call is the same process
	meta := callEnv(nil)
	meta["run.loa.workspace/call"] = "bg-1"
	out, refused = call("shell", map[string]any{"command": `echo "up $API_TOKEN"; sleep 30`, "background": true}, meta)
	require.False(t, refused, out)
	again := callEnv(nil)
	again["run.loa.workspace/call"] = "bg-1"
	call("shell", map[string]any{"command": `echo "up $API_TOKEN"; sleep 30`, "background": true}, again)
	// refused calls say nothing of the value either
	call("shell", map[string]any{"command": "true"}, callEnv(map[string]any{"PATH": callValue}))
	call("shell", map[string]any{"command": "true"}, callEnv(map[string]any{"LD_PRELOAD": callValue}))
	call("shell", map[string]any{"command": "true"}, callEnv(map[string]any{"NOT A NAME " + callValue: callValue}))
	call("shell", map[string]any{"command": "true"}, map[string]any{envKey: map[string]any{"API_TOKEN": []any{callValue}}})
	call("read", map[string]any{"path": "calc.go"}, callEnv(nil))
	call("shell", map[string]any{"command": "env; cat /proc/self/environ 2>/dev/null; ls -la"}, callEnv(nil))
	call("workspace", nil, nil)
	listed, err := json.Marshal(listedTools(t, session))
	require.NoError(t, err)
	seen.Write(listed)
	require.NoError(t, stop())

	forms := append(conformance.Forms(callValue), url.QueryEscape(callValue))
	look := func(what, text string) {
		t.Helper()
		for _, f := range forms {
			assert.NotContains(t, text, f, "%s holds the value (%.8s…)", what, f)
		}
	}
	look("what a caller was answered", seen.String())
	look("the daemon's log", g.log.String())
	for _, dir := range []string{g.root, g.data, filepath.Dir(g.root)} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			raw, _ := os.ReadFile(path)
			look(path, string(raw))
			return nil
		}))
	}
	assert.Contains(t, g.log.String(), "call=bg-1", "the log says the call's id, as it always did")
}

// A workspace whose configuration does not take them refuses the key, saying
// where it is set, and runs nothing.
func TestAWorkspaceThatTakesNoEnvRefusesTheKey(t *testing.T) {
	g := envPlace(t, "")
	session, stop := g.connect(t)
	out, refused := calledMeta(t, session, "shell", map[string]any{"command": "touch ran"}, callEnv(nil))
	require.True(t, refused, out)
	assert.Contains(t, out, "req.invalid.params")
	assert.Contains(t, out, "_meta."+envKey)
	assert.Contains(t, out, "shell.caller_env")
	assert.NotContains(t, out, callValue)
	assert.NoFileExists(t, filepath.Join(g.root, "ran"))
	require.NoError(t, stop())
}

// Only shell takes them; the key on any other tool is refused before the
// tool's arguments are read, naming the key and not repeating a value.
func TestAnEnvOnAnotherToolIsRefused(t *testing.T) {
	g := envPlace(t, "shell:\n  caller_env: true\n")
	session, stop := g.connect(t)
	for _, name := range []string{"read", "write", "git_status", "workspace", "process_output"} {
		out, refused := calledMeta(t, session, name, map[string]any{}, callEnv(nil))
		require.True(t, refused, name+": "+out)
		assert.Contains(t, out, "req.invalid.params", name)
		assert.Contains(t, out, "_meta."+envKey, name)
		assert.NotContains(t, out, callValue, name)
	}
	require.NoError(t, stop())
}

// The shell's description says that values may come with a call, where the
// configuration takes them, and the listing is the same size otherwise.
func TestTheShellDescriptionSaysWhenAHostMaySupplyValues(t *testing.T) {
	describe := func(extra string) string {
		g := envPlace(t, extra)
		session, stop := g.connect(t)
		defer func() { require.NoError(t, stop()) }()
		for _, tl := range listedTools(t, session) {
			if tl.Name == "shell" {
				return tl.Description
			}
		}
		t.Fatal("no shell")
		return ""
	}
	with, without := describe("shell:\n  caller_env: true\n"), describe("")
	assert.Contains(t, with, "[NAME]")
	assert.Contains(t, with, "for this call alone")
	assert.NotContains(t, without, "for this call alone")
	assert.NotContains(t, without, "[NAME]")
}

// The setting is refused where a command could read what the daemon holds
// while a call has the values, and where it means nothing.
func TestCallerEnvIsRefusedWithSandboxNone(t *testing.T) {
	p := newPlace(t)
	_, err := withGit(t, p, "none", "shell: {caller_env: true}")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "shell.caller_env")
	assert.Contains(t, err.Error(), "sandbox: none")
	for _, sandbox := range []string{"seatbelt", "bubblewrap"} {
		_, err := withGit(t, p, sandbox, "shell: {caller_env: true}")
		assert.NoError(t, err, sandbox)
	}
	_, err = withGit(t, p, "seatbelt", "shell: {caller_env: false}")
	assert.NoError(t, err)
}

// An environment is not part of a call's identity: a call id sent again with
// other values answers the first run, marked as a repeat, and runs nothing.
func TestARepeatedCallIdAnswersTheFirstRunWhateverValuesComeWithIt(t *testing.T) {
	g := envPlace(t, "shell:\n  caller_env: true\n")
	session, stop := g.connect(t)
	first := callEnv(nil)
	first["run.loa.workspace/call"] = "once-1"
	out, refused := calledMeta(t, session, "shell", map[string]any{"command": `echo "ran $API_TOKEN" >> ran.log; echo "ran=$API_TOKEN"`}, first)
	require.False(t, refused, out)
	assert.Contains(t, out, "ran=[API_TOKEN]")
	other := callEnv(map[string]any{"API_TOKEN": "another-made-up-value-0451"})
	other["run.loa.workspace/call"] = "once-1"
	again, refused := calledMeta(t, session, "shell", map[string]any{"command": `echo "ran $API_TOKEN" >> ran.log; echo "ran=$API_TOKEN"`}, other)
	require.False(t, refused, again)
	assert.Contains(t, again, "ran=[API_TOKEN]", "the first run's answer")
	assert.Contains(t, again, "repeated", "marked as a repeat")
	raw, err := os.ReadFile(filepath.Join(g.root, "ran.log"))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(raw), "ran "), "the command ran once")
	assert.NotContains(t, again, "another-made-up-value-0451")
	require.NoError(t, stop())
}
