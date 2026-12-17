//go:build darwin && cgo

package cli_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/cli"
	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/internal/testenv"
)

var (
	keychainProbed sync.Once
	keychainWhy    string
)

// usableLoginKeychain decides once, in a bounded call, whether the login keychain
// takes an item: with none, the Security framework waits for a prompt no one can
// answer. A skip on a developer's machine, a failure where
// WORKSPACE_TEST_NO_SKIP says the keychain is required.
func usableLoginKeychain(t *testing.T) {
	t.Helper()
	keychainProbed.Do(func() {
		src := daemon.KeychainSecrets{}
		err := testenv.Bounded(func() error {
			err := src.Set("t-probe", "probe")
			_ = src.Remove("t-probe")
			return err
		})
		if err != nil {
			keychainWhy = err.Error()
		}
	})
	if keychainWhy != "" {
		testenv.Skip(t, "this machine's login keychain cannot be used: %s", keychainWhy)
	}
}

func TestKeychainSecretCommands(t *testing.T) {
	// a runner with no login session names the keychain of its run
	if os.Getenv("WORKSPACE_TEST_KEYCHAIN") == "" {
		usableLoginKeychain(t)
	}
	if path := os.Getenv("WORKSPACE_TEST_KEYCHAIN"); path != "" {
		restore := cli.OpenSecretsWith(func(daemon.Config) (daemon.SecretSource, error) {
			return daemon.KeychainSecretsAt(path), nil
		})
		t.Cleanup(restore)
	}
	config := workspaceOnDisk(t)
	f, err := os.OpenFile(config, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("secrets:\n  source: keychain\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	name := "t-" + strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(t.Name()), "-"), "-")
	t.Cleanup(func() { secretRun(t, "", "secret", "rm", name, "--yes", "--config", config) })
	file := filepath.Join(t.TempDir(), "value")
	require.NoError(t, os.WriteFile(file, []byte(madeUpValue+"\n"), 0o600))

	r := secretRun(t, "", "secret", "rm", name, "--yes", "--config", config)
	assert.Equal(t, cli.ExitNotFound, r.code, "not set is the exit 4: %s", r.errOut)
	assert.Contains(t, r.errOut, "the secret is not set: "+name)

	r = secretRun(t, "", "secret", "set", name, "--from-file", file, "--config", config)
	if r.code == cli.ExitDenied {
		testenv.Skip(t, "this machine's login keychain cannot be used: %s", r.errOut)
	}
	require.Equal(t, 0, r.code, r.errOut)
	assert.Contains(t, r.out, "secret "+name+" is set in the login keychain under service run.loa.workspace")
	assert.Empty(t, r.errOut)

	r = secretRun(t, "", "secret", "list", "--config", config)
	require.Equal(t, 0, r.code, r.errOut)
	assert.Contains(t, strings.Split(r.out, "\n"), name)
	r = secretRun(t, "", "secret", "list", "--json", "--config", config)
	assert.Contains(t, r.out, `"`+name+`"`)

	r = secretRun(t, "second\n", "secret", "set", name, "--from-file", "-", "--json", "--config", config)
	require.Equal(t, 0, r.code, r.errOut)
	assert.Equal(t, `{"replaced":true,"set":"`+name+`"}`+"\n", r.out)

	r = secretRun(t, "", "secret", "rm", name, "--yes", "--config", config)
	require.Equal(t, 0, r.code, r.errOut)
	assert.Equal(t, "removed "+name+"\n", r.out)
	r = secretRun(t, "", "secret", "rm", name, "--yes", "--config", config)
	assert.Equal(t, cli.ExitNotFound, r.code)
}
