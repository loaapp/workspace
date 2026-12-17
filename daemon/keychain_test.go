//go:build darwin && cgo

package daemon_test

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/internal/testenv"
)

// keychainName is a secret's name made from the test's own name, so that no
// two tests share an item and a run that was killed leaves one the next run
// replaces.
func keychainName(t *testing.T) string {
	t.Helper()
	n := strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(t.Name()), "-"), "-")
	if len(n) > 60 {
		n = n[len(n)-60:]
	}
	return "t-" + n
}

// keychainUnless fails the test, or skips it where the login keychain
// genuinely cannot be used (locked, none, or no one to answer), saying why.
func keychainUnless(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, daemon.ErrKeychainUnavailable) {
		testenv.Skip(t, "this machine's login keychain cannot be used: %v", err)
	}
	require.NoError(t, err)
}

var (
	keychainProbed sync.Once
	keychainWhy    string
)

// usableLoginKeychain decides once, in a bounded call, whether the login keychain
// takes an item. With none (a fresh HOME, an SSH session) the Security framework
// waits for a prompt no one can answer, which a test must not do for twenty
// minutes: the machine's silence is a skip, and a failure where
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

func keychain(t *testing.T) daemon.SecretSource {
	t.Helper()
	// a runner with no login session names the keychain of its run
	if path := os.Getenv("WORKSPACE_TEST_KEYCHAIN"); path != "" {
		return daemon.KeychainSecretsAt(path)
	}
	usableLoginKeychain(t)
	src, err := daemon.OpenSecrets(daemon.Config{Secrets: daemon.SecretsConfig{Source: daemon.SourceKeychain}})
	require.NoError(t, err)
	return src
}

func TestKeychainSecretsRoundTrip(t *testing.T) {
	src := keychain(t)
	name := keychainName(t)
	t.Cleanup(func() { _ = src.Remove(name) })

	_, err := src.Get(name)
	require.ErrorIs(t, err, daemon.ErrSecretNotSet)
	require.ErrorIs(t, src.Remove(name), daemon.ErrSecretNotSet)

	keychainUnless(t, src.Set(name, "first-made-up-value"))
	got, err := src.Get(name)
	keychainUnless(t, err)
	assert.Equal(t, "first-made-up-value", got)

	names, err := src.List()
	require.NoError(t, err)
	assert.Contains(t, names, name)

	// a secret that is set is replaced, not added beside
	require.NoError(t, src.Set(name, "second-made-up-value"))
	got, err = src.Get(name)
	require.NoError(t, err)
	assert.Equal(t, "second-made-up-value", got)
	names, err = src.List()
	require.NoError(t, err)
	n := 0
	for _, s := range names {
		if s == name {
			n++
		}
	}
	assert.Equal(t, 1, n)

	require.NoError(t, src.Remove(name))
	_, err = src.Get(name)
	require.ErrorIs(t, err, daemon.ErrSecretNotSet)
	names, err = src.List()
	require.NoError(t, err)
	assert.NotContains(t, names, name)
}

func TestKeychainSecretsRefuseWhatFileSecretsRefuse(t *testing.T) {
	src := keychain(t)
	for _, name := range []string{"", "Git", "../x", strings.Repeat("a", 65)} {
		require.ErrorIs(t, src.Set(name, "v"), daemon.ErrSecretName, name)
		_, err := src.Get(name)
		require.ErrorIs(t, err, daemon.ErrSecretName, name)
		require.ErrorIs(t, src.Remove(name), daemon.ErrSecretName, name)
	}
	name := keychainName(t)
	t.Cleanup(func() { _ = src.Remove(name) })
	for _, v := range []string{"", "a\nb", "-----BEGIN " + "A KEY-----"} {
		err := src.Set(name, v)
		require.ErrorIs(t, err, daemon.ErrSecretValue)
		assert.NotContains(t, err.Error(), "BEGIN")
	}
	names, err := src.List()
	require.NoError(t, err)
	assert.NotContains(t, names, name, "a refused value is not kept")
}
