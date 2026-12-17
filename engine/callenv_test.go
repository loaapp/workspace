package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/sandbox"
)

// Environment values for one call (docs/workspace-1.md §3.7, §6.4): the
// embedder resolves a secret on its side and sends its value with the call. The
// engine runs that command, or starts that process, with the value in its
// environment, redacts it from what the command prints as it is taken in, keeps
// it nowhere, and lets go of it when the command's output has ended.

// fakeCallValue is the value these tests send: an obvious fake, which is all a
// failing assertion may print.
const fakeCallValue = "val-fake-call-value-0451"

func callEnvFixture(t *testing.T) (*procFixture, *engine.Engine) {
	t.Helper()
	f := newProcFixture(t)
	f.Policy.Env = map[string]string{"OWNER_SET": "by the owner"}
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	return f, f.eng(t, "p.bg")
}

// A process started with a call's values has them in its environment, its
// output is redacted of them as it is taken in, and nothing holds them once it
// has ended.
func TestACallsEnvIsInTheProcessAndRedactedFromItsOutputAndDroppedWhenItEnds(t *testing.T) {
	f, e := callEnvFixture(t)
	row, _, err := e.Start(context.Background(), engine.Call{Env: engine.CallEnv{"API_TOKEN": fakeCallValue}}, engine.Command{
		Command: `echo first $API_TOKEN; test "${#API_TOKEN}" = ` + fmt.Sprint(len(fakeCallValue)) + ` && echo has; while [ ! -e go ]; do sleep 0.05; done; echo last $API_TOKEN`,
	})
	require.NoError(t, err)
	first := until(t, e, row.ID, engine.Condition{Until: engine.UntilOutput, Pattern: "^first"})
	assert.Equal(t, "first [API_TOKEN]", first.Line)
	assert.Equal(t, []string{"values"}, engine.HeldBy(e, row.ID, fakeCallValue),
		"while it runs the process holds the value to redact its output of, and nothing else holds it")

	require.NoError(t, os.WriteFile(filepath.Join(f.Space("p.bg").Root, "go"), nil, 0o644))
	until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	assert.Empty(t, engine.HeldBy(e, row.ID, fakeCallValue), "once it has ended, nothing of the engine's holds the value")
	assert.Equal(t, "first [API_TOKEN]\nhas\nlast [API_TOKEN]\n", outputOf(t, e, row.ID))

	// the row the engine keeps of the process, and what it keeps of its output
	rows, err := e.ProcessRows(context.Background())
	require.NoError(t, err)
	raw, err := json.Marshal(rows)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), fakeCallValue)
	kept, _, err := f.Space("p.bg").State.ReadOutput(context.Background(), row.ID, 0, 1<<20)
	require.NoError(t, err)
	assert.NotContains(t, string(kept), fakeCallValue)

	// a command that came after it has none: the values were the first call's
	later := f.call(t, "p.bg", "shell", map[string]any{"command": `echo "[${API_TOKEN:-unset}]"`})
	require.Nil(t, later.Error, "%+v", later.Error)
	assert.Equal(t, "[unset]", strings.TrimSpace(later.str(t, "output")))
}

// A foreground command is run the same way, by the engine's shell operation,
// and neither its reply nor its fact has the value.
func TestAForegroundCommandsEnvIsRedactedFromItsReplyAndFact(t *testing.T) {
	_, e := callEnvFixture(t)
	args, _ := json.Marshal(map[string]any{"command": `echo $API_TOKEN; printf 'split %s' "${API_TOKEN:0:8}"; printf '%s end\n' "${API_TOKEN:8}"`})
	out, err := e.Do(context.Background(), engine.Call{ID: "c1", Env: engine.CallEnv{"API_TOKEN": fakeCallValue}}, "shell", args)
	require.NoError(t, err)
	raw, err := json.Marshal(out)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), fakeCallValue)
	assert.NotContains(t, string(raw), fakeCallValue[:8]+"\n", "a value split over two writes is redacted too")
	assert.Contains(t, string(raw), `[API_TOKEN]\nsplit [API_TOKEN] end`)
	assert.Zero(t, engine.Redacting(e), "no command's output is being redacted, so no values are held for one")
	// printing the call does not print the value either
	for _, text := range []string{fmt.Sprintf("%v", engine.Call{Env: engine.CallEnv{"API_TOKEN": fakeCallValue}}), fmt.Sprintf("%+v", engine.CallEnv{"API_TOKEN": fakeCallValue}),
		fmt.Sprintf("%#v", engine.CallEnv{"API_TOKEN": fakeCallValue})} {
		assert.NotContains(t, text, fakeCallValue)
	}
	enc, _ := json.Marshal(engine.Call{Env: engine.CallEnv{"API_TOKEN": fakeCallValue}})
	assert.NotContains(t, string(enc), fakeCallValue)
}

// The names the engine refuses, and why: what it sets for every command, what
// would defeat the confinement or the judgement of the command, what the
// workspace's owner set, and what is no variable's name.
func TestACallsEnvIsRefusedWhereItWouldDefeatTheConfinementWithoutEchoingIt(t *testing.T) {
	_, e := callEnvFixture(t)
	for _, name := range []string{
		"PATH", "HOME", "TMPDIR", engine.MarkVar, "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"FTP_PROXY", "ftp_proxy", "Https_Proxy", "No_Proxy", "RSYNC_PROXY", "SOCKS_PROXY",
		"LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_FRAMEWORK_PATH", "GODEBUG",
		"GOGC", "GOMEMLIMIT", "GOMAXPROCS", "GOTRACEBACK", "GORACE", "GOCOVERDIR",
		"GLIBC_TUNABLES", "MALLOC_ARENA_MAX", "MALLOC_CONF", "GCONV_PATH", "LOCPATH", "NLSPATH", "RESOLV_HOST_CONF", "RES_OPTIONS", "HOSTALIASES", "TZDIR",
		"GIT_DIR", "GIT_EXEC_PATH", "GIT_CONFIG_GLOBAL", "GIT_SSH_COMMAND", "GIT_PAGER", "GIT_ASKPASS",
		"SSH_AUTH_SOCK", "SSH_ASKPASS", "SSH_CONNECTION", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR",
		"PYTHONSTARTUP", "PYTHONPATH", "PYTHONHOME", "NODE_OPTIONS", "NODE_PATH", "RUBYOPT", "RUBYLIB", "PERL5OPT", "PERL5LIB",
		"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS",
		"BASH_ENV", "BASH_XTRACEFD", "ENV", "SHELLOPTS", "BASHOPTS", "PS4", "IFS", "CDPATH", "GLOBIGNORE", "PROMPT_COMMAND",
		"OWNER_SET",
		"", "1BAD", "A-B", "A B", "A=B", "with\nnewline", strings.Repeat("A", engine.MaxCallEnvName+1),
	} {
		err := e.CheckCallEnv(engine.CallEnv{name: fakeCallValue})
		require.Error(t, err, "%q is taken", name)
		assert.True(t, fault.HasCode(err, "req.invalid.params"), "%q: %v", name, err)
		assert.NotContains(t, err.Error(), fakeCallValue, "%q: the refusal repeats the value", name)
		_, err = e.Do(context.Background(), engine.Call{Env: engine.CallEnv{name: fakeCallValue}}, "shell", json.RawMessage(`{"command":"true"}`))
		require.Error(t, err, "%q: the engine ran a command with it", name)
		assert.NotContains(t, err.Error(), fakeCallValue)
	}
	// the names that are fine, a lower-case one among them
	for _, name := range []string{"API_TOKEN", "_X", "a1", "GITHUB_TOKEN", "PAGER", "CI", "LANG", "git_token", "GITHUB_ENV", "ENVIRONMENT", "LDAP_PASSWORD", "DYLDX",
		"GOPATH", "GOFLAGS", "GOPROXY", "GO111MODULE", "PROXY_URL", "HTTPS_PROXYX", "SSHKEY", "XDGX", "MALLOCX", "python_path", "ld_preload"} {
		assert.NoError(t, e.CheckCallEnv(engine.CallEnv{name: fakeCallValue}), name)
	}
}

// The bounds: how many variables, how long a value, and how much in all, and a
// byte no environment holds.
func TestACallsEnvIsBounded(t *testing.T) {
	_, e := callEnvFixture(t)
	many := engine.CallEnv{}
	for i := 0; i <= engine.MaxCallEnvVars; i++ {
		many[fmt.Sprintf("VAR_%d", i)] = "value-" + fakeCallValue
	}
	long := engine.CallEnv{"A_KEY": strings.Repeat("v", engine.MaxCallEnvValue+1)}
	total := engine.CallEnv{}
	for i := 0; i*engine.MaxCallEnvValue <= engine.MaxCallEnvBytes; i++ {
		total[fmt.Sprintf("BIG_%d", i)] = strings.Repeat("v", engine.MaxCallEnvValue)
	}
	for name, env := range map[string]engine.CallEnv{
		"too many": many, "a value too long": long, "too much in all": total,
		"a NUL": {"A_KEY": "ab\x00cd" + fakeCallValue},
	} {
		err := e.CheckCallEnv(env)
		require.Error(t, err, name)
		assert.True(t, fault.HasCode(err, "req.invalid.params"), name)
		assert.NotContains(t, err.Error(), fakeCallValue, name)
	}
	full := engine.CallEnv{}
	for i := 0; i < engine.MaxCallEnvVars; i++ {
		full[fmt.Sprintf("VAR_%d", i)] = "vvvv"
	}
	assert.NoError(t, e.CheckCallEnv(full), "the most is allowed")
	assert.NoError(t, e.CheckCallEnv(engine.CallEnv{"A_KEY": strings.Repeat("v", engine.MaxCallEnvValue), "EMPTY": ""}))
	assert.NoError(t, e.CheckCallEnv(nil))
}

// A refused env runs nothing: not a command, not a process.
func TestARefusedEnvRunsNothing(t *testing.T) {
	f, e := callEnvFixture(t)
	root := f.Space("p.bg").Root
	_, _, err := e.Start(context.Background(), engine.Call{Env: engine.CallEnv{"LD_PRELOAD": fakeCallValue}}, engine.Command{Command: "touch ran"})
	require.Error(t, err)
	assert.NoFileExists(t, filepath.Join(root, "ran"))
	rows, err := e.ProcessRows(context.Background())
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// A value the redactor would not find is never delivered: one of one to three
// bytes would come back in clear, so it is refused, naming the variable and
// never the value. An empty value says nothing to redact and is fine.
func TestAValueTooShortToBeRedactedIsRefused(t *testing.T) {
	_, e := callEnvFixture(t)
	for _, v := range []string{"~", "~!", "~!#", "\x01\x02"} {
		err := e.CheckCallEnv(engine.CallEnv{"PIN": v})
		require.Error(t, err, "%q", v)
		assert.True(t, fault.HasCode(err, "req.invalid.params"))
		assert.Contains(t, err.Error(), "PIN")
		assert.NotContains(t, err.Error(), v)
		_, _, serr := e.Start(context.Background(), engine.Call{Env: engine.CallEnv{"PIN": v}}, engine.Command{Command: "true"})
		require.Error(t, serr, "%q: the command ran with it", v)
	}
	assert.NoError(t, e.CheckCallEnv(engine.CallEnv{"PIN": "1234", "EMPTY": ""}))
}
