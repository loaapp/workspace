package cli_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/cli"
)

const madeUpValue = "ghp_notARealToken0451"

// secretConfig is a configuration whose secrets are in a directory of the
// test's own.
func secretConfig(t *testing.T) (config, dir string) {
	t.Helper()
	config = workspaceOnDisk(t)
	dir = filepath.Join(filepath.Dir(config), "secrets")
	f, err := os.OpenFile(config, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("secrets:\n  source: file\n  dir: " + dir + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return config, dir
}

type result struct {
	code        int
	out, errOut string
}

func secretRun(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	deps := daemonDeps()
	deps.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	code := cli.Main(context.Background(), args, &out, &errOut, deps)
	r := result{code, out.String(), errOut.String()}
	for _, s := range []string{r.out, r.errOut} {
		assert.NotContains(t, s, madeUpValue, "a value is never printed")
	}
	return r
}

func TestSecretSetListAndRm(t *testing.T) {
	config, dir := secretConfig(t)
	file := filepath.Join(t.TempDir(), "value")
	require.NoError(t, os.WriteFile(file, []byte(madeUpValue+"\n"), 0o600))

	r := secretRun(t, "", "secret", "list", "--config", config)
	assert.Equal(t, result{}, r, "nothing is set: nothing on stdout, and no directory is made")
	r = secretRun(t, "", "secret", "list", "--json", "--config", config)
	assert.Equal(t, `{"secrets":[]}`+"\n", r.out)

	r = secretRun(t, "", "secret", "set", "git", "--from-file", file, "--config", config)
	require.Equal(t, 0, r.code, r.errOut)
	assert.Contains(t, r.out, "secret git is set")
	assert.Contains(t, r.out, "The daemon finds it at its next start: ")
	assert.NotContains(t, r.out, "replaced")
	assert.Empty(t, r.errOut)
	raw, err := os.ReadFile(filepath.Join(dir, "git"))
	require.NoError(t, err)
	assert.Equal(t, madeUpValue+"\n", string(raw))
	fi, _ := os.Stat(filepath.Join(dir, "git"))
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	di, _ := os.Stat(dir)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm())

	// from standard input, replacing it; the restart's words are the OS's
	r = secretRun(t, "second\n", "secret", "set", "git", "--from-file", "-", "--json", "--config", config)
	require.Equal(t, 0, r.code, r.errOut)
	assert.Equal(t, `{"replaced":true,"set":"git"}`+"\n", r.out)
	r = secretRun(t, "x", "secret", "set", "other", "--from-file", "-", "--json", "--config", config)
	require.Equal(t, 0, r.code, r.errOut)
	assert.Equal(t, `{"replaced":false,"set":"other"}`+"\n", r.out)

	r = secretRun(t, "", "secret", "list", "--config", config)
	assert.Equal(t, "git\nother\n", r.out)
	r = secretRun(t, "", "secret", "list", "--json", "--config", config)
	assert.Equal(t, `{"secrets":["git","other"]}`+"\n", r.out)

	r = secretRun(t, "", "secret", "rm", "git", "--config", config)
	assert.Equal(t, cli.ExitUsage, r.code)
	assert.Contains(t, r.errOut, "pass --yes")
	_, err = os.Stat(filepath.Join(dir, "git"))
	require.NoError(t, err, "nothing is removed without --yes")
	r = secretRun(t, "", "secret", "rm", "git", "--yes", "--config", config)
	assert.Equal(t, 0, r.code)
	assert.Equal(t, "removed git\n", r.out)
	r = secretRun(t, "", "secret", "rm", "git", "--yes", "--config", config)
	assert.Equal(t, cli.ExitNotFound, r.code)
	assert.Contains(t, r.errOut, "error: the secret is not set: git")
}

// A first secret needs the daemon restarted, for the daemon finds a secret
// only at its start; a replaced one does not, for the value is read at each
// operation.
func TestSecretSetSaysWhetherARestartIsNeeded(t *testing.T) {
	config, _ := secretConfig(t)
	file := filepath.Join(t.TempDir(), "value")
	require.NoError(t, os.WriteFile(file, []byte(madeUpValue+"\n"), 0o600))

	r := secretRun(t, "", "secret", "set", "git", "--from-file", file, "--config", config)
	require.Equal(t, 0, r.code, r.errOut)
	// the restart's words follow the machine (TestSecretRestartWordsFollowTheMachine)
	assert.True(t, strings.HasPrefix(r.out, "secret git is set. The daemon finds it at its next start: "), r.out)

	r = secretRun(t, "", "secret", "set", "git", "--from-file", file, "--config", config)
	require.Equal(t, 0, r.code, r.errOut)
	assert.Equal(t, "secret git is replaced. The daemon reads the new value at its next operation; no restart is needed\n", r.out)
}

func TestSecretSetRefuses(t *testing.T) {
	config, dir := secretConfig(t)
	dirOf := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dirOf, name)
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		return p
	}
	for name, tc := range map[string]struct {
		args []string
		in   string
		want string
	}{
		"empty":        {[]string{"set", "git", "--from-file", write("e", "\n")}, "", "is empty"},
		"two lines":    {[]string{"set", "git", "--from-file", write("m", madeUpValue+"\nsecond\n")}, "", "more than one line"},
		"too long":     {[]string{"set", "git", "--from-file", write("l", strings.Repeat("a", 5000))}, "", "longer than 4096"},
		"a key":        {[]string{"set", "git", "--from-file", "-"}, "-----BEGIN " + "A KEY-----\n" + madeUpValue + "\n", "holds a key"},
		"bad name":     {[]string{"set", "Git", "--from-file", write("v", "x")}, "", "not a secret's name"},
		"no source":    {[]string{"set", "git"}, "", "A value is never an argument"},
		"missing":      {[]string{"set", "git", "--from-file", filepath.Join(dirOf, "gone")}, "", "cannot be read"},
		"no name":      {[]string{"set", "--from-file", "-"}, "", "accepts 1 arg"},
		"a value flag": {[]string{"set", "git", "--value", madeUpValue}, "", "unknown flag"},
	} {
		t.Run(name, func(t *testing.T) {
			r := secretRun(t, tc.in, append(append([]string{"secret"}, tc.args...), "--config", config)...)
			assert.Equal(t, cli.ExitUsage, r.code, r.errOut)
			assert.Empty(t, r.out)
			assert.True(t, strings.HasPrefix(r.errOut, "error: "), r.errOut)
			assert.Contains(t, r.errOut, tc.want)
		})
	}
	_, err := os.Stat(dir)
	assert.True(t, os.IsNotExist(err), "a refused value makes no directory")

	r := secretRun(t, "x", "secret", "set", "git", "--from-file", "-")
	assert.Equal(t, cli.ExitUsage, r.code)
	assert.Contains(t, r.errOut, "no configuration")
	r = secretRun(t, "", "secret", "bogus")
	assert.Equal(t, cli.ExitUsage, r.code)
	assert.Contains(t, r.errOut, "unknown command")
}

func TestSecretRestartWordsFollowTheMachine(t *testing.T) {
	for goos, want := range map[string]string{"linux": "systemctl restart workspace", "darwin": "restart the daemon"} {
		config, _ := secretConfig(t)
		deps := daemonDeps()
		deps.GOOS = goos
		deps.Stdin = strings.NewReader(madeUpValue)
		var out, errOut bytes.Buffer
		require.Equal(t, 0, cli.Main(context.Background(), []string{"secret", "set", "git", "--from-file", "-", "--config", config}, &out, &errOut, deps))
		assert.Contains(t, out.String(), want)
		assert.NotContains(t, out.String()+errOut.String(), madeUpValue)
	}
}
