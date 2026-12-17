package daemon_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/engine/enginetest"
)

func fileSecrets(t *testing.T) *daemon.FileSecrets {
	t.Helper()
	return &daemon.FileSecrets{Dir: filepath.Join(t.TempDir(), "secrets"), Me: uint32(os.Getuid()), Mine: uint32(os.Getgid())}
}

func TestTheDefaultSecretsDirectory(t *testing.T) {
	assert.Equal(t, "/etc/workspace/secrets", daemon.DefaultSecretsDir("linux", "/home/w"))
	assert.Equal(t, "/Users/r/Library/Application Support/run.loa.workspace/secrets", daemon.DefaultSecretsDir("darwin", "/Users/r"))
	assert.Equal(t, "", daemon.DefaultSecretsDir("darwin", ""))
}

func TestASecretIsSetReadListedAndRemoved(t *testing.T) {
	s := fileSecrets(t)
	names, err := s.List()
	require.NoError(t, err)
	assert.Empty(t, names, "no directory is no secrets")
	_, err = s.Get("git")
	require.ErrorIs(t, err, daemon.ErrSecretNotSet)

	require.NoError(t, s.Set("git", enginetest.MadeUpCredential))
	require.NoError(t, s.Set("other-1", "x"))
	got, err := s.Get("git")
	require.NoError(t, err)
	assert.Equal(t, enginetest.MadeUpCredential, got)

	dir, err := os.Stat(s.Dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dir.Mode().Perm())
	file, err := os.Stat(s.Path("git"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), file.Mode().Perm())

	// a replacement is whole, and leaves nothing beside it
	require.NoError(t, s.Set("git", "second"))
	got, err = s.Get("git")
	require.NoError(t, err)
	assert.Equal(t, "second", got)
	entries, err := os.ReadDir(s.Dir)
	require.NoError(t, err)
	assert.Len(t, entries, 2)

	// a stray that is no secret's name is not listed
	require.NoError(t, os.WriteFile(filepath.Join(s.Dir, "Not_A_Name"), []byte("x\n"), 0o600))
	names, err = s.List()
	require.NoError(t, err)
	assert.Equal(t, []string{"git", "other-1"}, names)

	require.NoError(t, s.Remove("git"))
	require.ErrorIs(t, s.Remove("git"), daemon.ErrSecretNotSet)
	names, _ = s.List()
	assert.Equal(t, []string{"other-1"}, names)
}

func TestASecretIsHeldToTheCredentialsFileRules(t *testing.T) {
	s := fileSecrets(t)
	require.NoError(t, s.Set("git", enginetest.MadeUpCredential))
	require.NoError(t, os.Chmod(s.Path("git"), 0o640))
	_, err := s.Get("git")
	require.NoError(t, err, "readable by the daemon's own group")
	require.NoError(t, os.Chmod(s.Path("git"), 0o644))
	_, err = s.Get("git")
	require.ErrorContains(t, err, "every user of the machine")
	assert.ErrorContains(t, err, "secret git")
	assert.NotContains(t, err.Error(), enginetest.MadeUpToken)
	require.NoError(t, os.Chmod(s.Path("git"), 0o600))
	require.NoError(t, os.Chmod(s.Dir, 0o777))
	_, err = s.Get("git")
	require.ErrorContains(t, err, "could put another file in its place")
	require.NoError(t, os.Chmod(s.Dir, 0o700))
	s.Mine++ // a group that is not the daemon's
	require.NoError(t, os.Chmod(s.Path("git"), 0o640))
	_, err = s.Get("git")
	require.ErrorContains(t, err, "not the daemon's own group")
}

func TestANameOrAValueThatIsRefusedIsNotKept(t *testing.T) {
	s := fileSecrets(t)
	for _, name := range []string{"", "Git", "git_token", "a b", "../git", "git/x", ".git", strings.Repeat("a", 65)} {
		require.ErrorIs(t, s.Set(name, "v"), daemon.ErrSecretName, name)
		_, err := s.Get(name)
		require.ErrorIs(t, err, daemon.ErrSecretName, name)
		require.ErrorIs(t, s.Remove(name), daemon.ErrSecretName, name)
	}
	require.NoError(t, s.Set(strings.Repeat("a", 64), "v"))
	require.NoError(t, s.Set("0-9", "v"))

	for value, want := range map[string]string{
		"":                                    "is empty",
		"  ":                                  "is empty",
		"one\ntwo":                            "more than one line",
		strings.Repeat("a", 4097):             "longer than 4096",
		"-----BEGIN " + "A KEY-----\nmade-up": "SSH key is not taken yet",
	} {
		err := s.Set("git", value)
		require.ErrorIs(t, err, daemon.ErrSecretValue, want)
		assert.Contains(t, err.Error(), want)
		assert.NotContains(t, err.Error(), "two")
		assert.NotContains(t, err.Error(), "made-up")
	}
	got, err := daemon.ParseSecretValue([]byte("tok\r\n"))
	require.NoError(t, err)
	assert.Equal(t, "tok", got)
	_, err = daemon.ParseSecretValue([]byte(strings.Repeat("a", 4097) + "\n"))
	require.ErrorIs(t, err, daemon.ErrSecretValue)
	_, err = daemon.ParseSecretValue([]byte("a\nb\n"))
	require.ErrorIs(t, err, daemon.ErrSecretValue)
}

func TestTheSecretsSettingsAreChecked(t *testing.T) {
	p := newPlace(t)
	remote := "remote: 'https://example.invalid/app.git', "
	for extra, want := range map[string]string{
		"secrets: {source: file, dir: secrets}\n":                         "secrets.dir: an absolute path",
		"secrets: {source: file, dir: " + p.root + "/secrets}\n":          "secrets.dir",
		"secrets: {source: file, dir: " + filepath.Dir(p.root) + "}\n":    "secrets.dir",
		"secrets: {source: file, dir: " + p.data + "/secrets}\n":          "the daemon's data",
		"secrets: {source: file, dir: /}\n":                               "secrets.dir",
		"git: {" + remote + "credential: Git}\n":                          "git.credential: ",
		"git: {" + remote + "credential: git, credential_file: /etc/x}\n": "both set",
		"git: {credential: git}\n":                                        "git.remote: a credential or a push needs the remote",
		"git: {" + remote + "credential: git}\n":                          "refused with sandbox: none",
		"secrets: {path: /x}\n":                                           "field path not found",
	} {
		raw := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: none\nauthor:\n  name: W\n  email: w@x.invalid\n%s", p.root, p.data, extra)
		_, err := daemon.ParseConfig([]byte(raw))
		require.Error(t, err, extra)
		assert.Contains(t, err.Error(), want, extra)
	}
	// the machine's default, apart from both, is no fault
	cfg, err := withGit(t, p, "none", "")
	require.NoError(t, err)
	if cfg.Secrets.Source == daemon.SourceFile {
		assert.Equal(t, daemon.DefaultSecretsDir(runtime.GOOS, os.Getenv("HOME")), cfg.Secrets.Dir)
	} else {
		assert.Empty(t, cfg.Secrets.Dir, "the keychain has no directory")
	}
	// a push by a named secret needs no credential_file
	_, err = withGit(t, p, "none", "git: {remote: 'https://example.invalid/app.git', credential: git, push: branch}")
	require.ErrorContains(t, err, "refused with sandbox: none")
	assert.NotContains(t, err.Error(), "a push needs")
}

// secretPlace is a confined workspace whose configuration names the git
// token by a secret, in a directory of its own beside the place.
func secretPlace(t *testing.T) (*gitPlace, *daemon.FileSecrets) {
	t.Helper()
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	source := filepath.Join(filepath.Dir(g.root), "etc", "workspace.yaml")
	raw, err := os.ReadFile(source)
	require.NoError(t, err)
	head, _, _ := strings.Cut(string(raw), "git:\n")
	secrets := &daemon.FileSecrets{Dir: filepath.Join(filepath.Dir(g.root), "secrets"), Me: uint32(os.Getuid()), Mine: uint32(os.Getgid())}
	body := fmt.Sprintf("%ssecrets:\n  source: file\n  dir: %s\ngit:\n  remote: https://example.invalid/app.git\n  credential: git\n  push: branch\n", head, secrets.Dir)
	require.NoError(t, os.WriteFile(source, []byte(body), 0o640))
	g.cfg, err = daemon.LoadConfig(source)
	require.NoError(t, err)
	return g, secrets
}

func TestAGitCredentialNamedByASecret(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		g, secrets := secretPlace(t)
		require.NoError(t, secrets.Set("git", enginetest.MadeUpCredential))
		_, err := daemon.NewToken(g.data, counted)
		require.NoError(t, err)
		d, err := daemon.New(context.Background(), g.cfg, g.deps)
		require.NoError(t, err)
		t.Cleanup(func() { d.Close(context.Background()) })
		assert.Contains(t, d.Tools(), "git_fetch")
		assert.Contains(t, d.Tools(), "git_push")
		assert.NotContains(t, g.log.String(), "not set")
		noCredential(t, "the log", g.log.String())
	})
	t.Run("not set", func(t *testing.T) {
		g, secrets := secretPlace(t)
		_, err := daemon.NewToken(g.data, counted)
		require.NoError(t, err)
		d, err := daemon.New(context.Background(), g.cfg, g.deps)
		require.NoError(t, err, "a secret that is not set is no reason not to start")
		t.Cleanup(func() { d.Close(context.Background()) })
		assert.Contains(t, d.Tools(), "git_fetch", "what the remote gives anyone is fetched")
		assert.NotContains(t, d.Tools(), "git_push")
		assert.Contains(t, g.log.String(), "workspace secret set git --from-file <file> --config ")
		assert.Contains(t, g.log.String(), "which is not set")
		_, err = os.Stat(secrets.Dir)
		assert.True(t, os.IsNotExist(err), "the start makes no secrets directory")
	})
	t.Run("wrong", func(t *testing.T) {
		g, secrets := secretPlace(t)
		require.NoError(t, secrets.Set("git", enginetest.MadeUpCredential))
		require.NoError(t, os.Chmod(secrets.Path("git"), 0o644))
		_, err := daemon.NewToken(g.data, counted)
		require.NoError(t, err)
		_, err = daemon.New(context.Background(), g.cfg, g.deps)
		require.ErrorContains(t, err, "chmod o-rwx")
		assert.NotContains(t, err.Error(), enginetest.MadeUpToken)
	})
}

func TestTheSecretsSourceIsChosenAndChecked(t *testing.T) {
	// the default follows the build: the keychain where it is, a file where it is not
	assert.Equal(t, daemon.DefaultSecretsSource(), daemon.DefaultSecretsSourceFor(daemon.KeychainBuilt))
	assert.Equal(t, "file", daemon.DefaultSecretsSourceFor(false))
	assert.Equal(t, "keychain", daemon.DefaultSecretsSourceFor(true))
	p := newPlace(t)
	cfg, err := withGit(t, p, "none", "")
	require.NoError(t, err)
	assert.Equal(t, daemon.DefaultSecretsSource(), cfg.Secrets.Source)

	// what each build says of each setting, whatever this build is
	for _, c := range []struct {
		name  string
		s     daemon.SecretsConfig
		built bool
		want  []string
	}{
		{"file", daemon.SecretsConfig{Source: "file", Dir: "/x"}, false, nil},
		{"keychain, built", daemon.SecretsConfig{Source: "keychain"}, true, nil},
		{"keychain, not built", daemon.SecretsConfig{Source: "keychain"}, false, []string{
			"secrets.source: keychain is not in this build, which has the macOS keychain only when built for macOS with cgo; use secrets.source: file"}},
		{"keychain with a directory", daemon.SecretsConfig{Source: "keychain", Dir: "/x"}, true, []string{
			"secrets.dir: the keychain source keeps no secret in a directory; remove secrets.dir, or use secrets.source: file"}},
		{"unknown", daemon.SecretsConfig{Source: "vault"}, true, []string{`secrets.source: "vault" is not a source; use file or keychain`}},
	} {
		assert.Equal(t, c.want, daemon.SecretsFaults(c.s, c.built), c.name)
	}

	// a configuration that names the keychain in a build without it is not valid
	body := func(extra string) string {
		return fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: none\nauthor:\n  name: W\n  email: w@x.invalid\n%s", p.root, p.data, extra)
	}
	_, err = daemon.ParseConfig([]byte(body("secrets: {source: vault}\n")))
	require.ErrorContains(t, err, `secrets.source: "vault" is not a source`)
	_, err = daemon.ParseConfig([]byte(body("secrets: {source: keychain, dir: " + p.data + "/s}\n")))
	require.ErrorContains(t, err, "secrets.dir: the keychain source keeps no secret in a directory")
	_, err = daemon.OpenSecrets(daemon.Config{Secrets: daemon.SecretsConfig{Source: "keychain"}})
	if !daemon.KeychainBuilt {
		require.ErrorContains(t, err, "use secrets.source: file")
		_, err = daemon.ParseConfig([]byte(body("secrets: {source: keychain}\n")))
		require.ErrorContains(t, err, "secrets.source: keychain is not in this build")
	} else {
		require.NoError(t, err)
	}
}
