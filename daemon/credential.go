package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/sandbox"
)

// The repository's credential (docs/decisions/git-credential.md): a file on
// the machine that only the daemon reads, for the one remote the
// configuration names. The daemon never writes it, never logs it and keeps
// nothing of it between two operations.

// GitConfig is the gated git operations' settings.
type GitConfig struct {
	// Remote is the one remote `git_fetch` and `git_push` talk to: an
	// https URL with no user in it. It is named here and never read from
	// the repository. Empty: neither tool is listed.
	Remote string `yaml:"remote"`
	// CredentialFile is a file holding the credential for the remote on one
	// line: a token, or user:token. It is apart from the workspace and from
	// the daemon's data, owned by the daemon's user or by root, and read by
	// nobody else. Empty: only what the remote gives anyone is fetched.
	CredentialFile string `yaml:"credential_file"`
	// Credential is the name of a secret (`workspace secret set`) that
	// holds the credential, in place of a file named here: the same token,
	// kept in secrets.dir. Both set is a fault. The secret not being set is
	// no fault: the daemon starts, lists no git_push and fetches only what
	// the remote gives anyone, and its start says the command that sets it.
	Credential string `yaml:"credential"`
	// Push is what `git_push` may do: `branch`, the branch the tree is on
	// and nothing else, never forced; or `none`, the default, which lists
	// no `git_push`.
	Push string `yaml:"push"`
	// CallerCredential says the credential is the caller's: a token it
	// supplies with the call that needs it (`_meta`, run.loa.workspace/credential,
	// docs/workspace-1.md §3.7), minted by an embedder for this workspace's
	// repository and short-lived, used by git only when the remote asks and
	// gone when the call ends. The daemon holds nothing of its own and never
	// calls out for one. It is one way to a credential: with credential or
	// credential_file it is a fault. It lists git_fetch and git_push as a
	// file does, and is refused with sandbox: none as a file is.
	CallerCredential bool `yaml:"caller_credential"`
	// CallerCredentialMaxLife is the longest a caller's credential may have
	// left when it is sent: one that ends later is refused. Default 2h;
	// from 1m to 24h. Only with caller_credential.
	CallerCredentialMaxLife time.Duration `yaml:"caller_credential_max_life"`
}

// The bounds of git.caller_credential_max_life.
const (
	DefaultCallerCredentialMaxLife = 2 * time.Hour
	minCallerCredentialMaxLife     = time.Minute
	maxCallerCredentialMaxLife     = 24 * time.Hour
)

// The values of git.push.
const (
	PushBranch = "branch"
	PushNone   = "none"
)

// faults are what is wrong with the settings, each on a line of the
// configuration's own faults.
func (g GitConfig) faults(c Config) []string {
	var out []string
	bad := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if g.Push != "" && g.Push != PushBranch && g.Push != PushNone {
		bad("git.push: %s or %s", PushBranch, PushNone)
	}
	if g.Credential != "" && g.CredentialFile != "" {
		bad("git.credential and git.credential_file are both set; name the credential one way")
	}
	if g.CallerCredential && g.CredentialFile != "" {
		bad("git.caller_credential and git.credential_file are both set; name the credential one way")
	}
	if g.CallerCredential && g.Credential != "" {
		bad("git.caller_credential and git.credential are both set; name the credential one way")
	}
	if !g.CallerCredential && g.CallerCredentialMaxLife != 0 {
		bad("git.caller_credential_max_life is for git.caller_credential, which is not set")
	}
	if g.CallerCredential && g.CallerCredentialMaxLife != 0 && (g.CallerCredentialMaxLife < minCallerCredentialMaxLife || g.CallerCredentialMaxLife > maxCallerCredentialMaxLife) {
		bad("git.caller_credential_max_life: a time from %s to %s (the default is %s)", minCallerCredentialMaxLife, maxCallerCredentialMaxLife, DefaultCallerCredentialMaxLife)
	}
	if g.Credential != "" {
		if err := ValidSecretName(g.Credential); err != nil {
			bad("git.credential: %v", err)
		}
	}
	if g.Remote == "" {
		if g.CredentialFile != "" || g.Credential != "" || g.CallerCredential || g.Push == PushBranch {
			bad("git.remote: a credential or a push needs the remote named here; the daemon never takes it from the repository")
		}
		return out
	}
	if err := (gitws.Remote{URL: g.Remote}).Valid(); err != nil {
		bad("git.remote: %v", err)
	}
	if g.CredentialFile == "" {
		if g.Push == PushBranch && g.Credential == "" && !g.CallerCredential {
			bad("git.push: a push needs git.credential_file or git.credential, or git.caller_credential, a credential each call brings")
		}
		if g.CallerCredential && c.Sandbox == sandbox.None {
			bad("git.caller_credential: a credential is refused with sandbox: none. An unconfined command runs as the daemon's user and reads whatever the daemon reads, " +
				"so nothing would keep a caller's credential from a command while a call holds it; choose a confinement, or remove the setting")
		}
		if g.Credential != "" && c.Sandbox == sandbox.None {
			bad("git.credential: a credential is refused with sandbox: none. An unconfined command runs as the daemon's user and reads whatever the daemon reads, " +
				"so nothing would keep the credential from a command; choose a confinement, or remove the credential")
		}
		return out
	}
	switch {
	case !filepath.IsAbs(g.CredentialFile):
		bad("git.credential_file: an absolute path is required")
	case filepath.IsAbs(c.Root) && within(g.CredentialFile, c.Root):
		bad("git.credential_file: %s is inside the workspace, where a command works; keep it apart", g.CredentialFile)
	case filepath.IsAbs(c.Data) && within(g.CredentialFile, c.Data):
		bad("git.credential_file: %s is inside the daemon's data; the daemon writes there and never writes a credential, so keep it apart", g.CredentialFile)
	}
	if c.Sandbox == sandbox.None {
		bad("git.credential_file: a credential is refused with sandbox: none. An unconfined command runs as the daemon's user and reads whatever the daemon reads, " +
			"so nothing would keep the credential from a command; choose a confinement, or remove the credential")
	}
	return out
}

// checkCredentialFile says what is wrong with the credential's file as it
// lies on disk, for a daemon running as the user me in the group mine: nil
// when it is a regular file, not a link, owned by me or by root, with no
// access for others, readable by its group only where the group is mine,
// writable by its owner alone, in a directory nobody else writes. The
// error says what is wrong and the command that puts it right.
func checkCredentialFile(path string, me, mine uint32) error {
	return checkFile("git.credential_file", path, me, mine)
}

// checkFile is checkCredentialFile for the file of what, which the errors
// name: a credential's file, or a secret.
func checkFile(what, path string, me, mine uint32) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s: %s is not there or cannot be looked at (%v); put the credential there, or remove the setting", what, path, pathError(err))
	}
	label := what
	wrong := func(what, fix string) error {
		return fmt.Errorf("%s: %s %s. Put it right with: %s", label, path, what, fix)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return wrong("is a link, and what it points at can be changed by whoever owns the link", "name the file itself in the configuration")
	}
	if !fi.Mode().IsRegular() {
		return wrong("is not a regular file", "put the credential in a file of its own")
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return wrong("has an owner this system does not say", "keep it on a file system that has owners")
	}
	perm := fi.Mode().Perm()
	switch {
	case st.Uid != me && st.Uid != 0:
		return wrong(fmt.Sprintf("is owned by user %d, which is neither the daemon's user (%d) nor root", st.Uid, me), fmt.Sprintf("chown %d %s", me, path))
	case perm&0o007 != 0:
		return wrong(fmt.Sprintf("can be reached by every user of the machine (mode %04o)", perm), "chmod o-rwx "+path)
	case perm&0o030 != 0:
		return wrong(fmt.Sprintf("can be written or run by its group (mode %04o)", perm), "chmod g-wx "+path)
	case perm&0o040 != 0 && st.Gid != mine:
		return wrong(fmt.Sprintf("is readable by group %d, which is not the daemon's own group (%d)", st.Gid, mine), fmt.Sprintf("chmod g-r %s (or chgrp %d %s)", path, mine, path))
	case perm&0o100 != 0:
		return wrong(fmt.Sprintf("is a program (mode %04o)", perm), "chmod a-x "+path)
	}
	dir := filepath.Dir(path)
	di, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%s: its directory %s cannot be looked at (%v)", label, dir, pathError(err))
	}
	if ds, ok := di.Sys().(*syscall.Stat_t); ok && (di.Mode().Perm()&0o022 != 0 || (ds.Uid != me && ds.Uid != 0)) {
		return fmt.Errorf("%s: its directory %s can be written by someone other than the daemon's user or root (mode %04o, owner %d), who could put another file in its place. Put it right with: chmod go-w %s",
			label, dir, di.Mode().Perm(), ds.Uid, dir)
	}
	return nil
}

// pathError is err without the path it names twice.
func pathError(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// classicToken is the prefix of a GitHub classic personal access token.
const classicToken = "ghp_"

// readCredential reads the credential's file: one line, a token or
// user:token. The error never holds anything of what the file holds.
func readCredential(path string, me, mine uint32) (string, error) {
	return readOneLine("git.credential_file", path, me, mine)
}

// readOneLine is readCredential for the file of what, which the errors
// name.
func readOneLine(what, path string, me, mine uint32) (string, error) {
	if err := checkFile(what, path, me, mine); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %s cannot be read by the daemon (%v)", what, path, pathError(err))
	}
	if len(raw) > 16<<10 {
		return "", fmt.Errorf("%s: %s is %d bytes, which is no token on one line", what, path, len(raw))
	}
	text := strings.TrimSpace(string(raw))
	switch {
	case text == "":
		return "", fmt.Errorf("%s: %s is empty; put the credential in it on one line, or remove the setting", what, path)
	case strings.Contains(text, "-----BEGIN"):
		return "", fmt.Errorf("%s: %s holds a key, not a token. An SSH key is not taken yet: use a token for an https remote", what, path)
	case strings.ContainsAny(text, "\n\r"):
		return "", fmt.Errorf("%s: %s holds more than one line; the credential is one line, a token or user:token", what, path)
	}
	return text, nil
}

// remote is the engine's remote for the configuration, nil when it names
// none. The credential is read from its file or the keychain at each operation that is
// asked for one, so a file that was renewed is the one used next.
func (d *Daemon) remote(cfg Config, log *slog.Logger) *engine.Remote {
	if cfg.Git.Remote == "" {
		return nil
	}
	// a credential that is not there is none: the remote is fetched from as
	// anyone may, and nothing is pushed
	r := &engine.Remote{URL: cfg.Git.Remote, Push: cfg.Git.Push == PushBranch && (d.credential.read != nil || cfg.Git.Credential == "")}
	if read := d.credential.read; read != nil {
		r.Credential = func(context.Context) (string, error) {
			text, err := read()
			if err != nil {
				// what is wrong with the file or the keychain, which never
				// says what it holds
				log.Error("the repository's credential could not be used", slog.String("why", err.Error()))
			}
			return text, err
		}
	}
	// no gated operation runs on a repository whose configuration a
	// command was not shown to be unable to write; and a credential the
	// call carries is judged before anything is sent
	r.Check = d.beforeCaller(r)
	r.Before = d.provedFor
	if cfg.Git.CallerCredential {
		r.Caller, r.Credential = true, d.callerCredential(r)
	}
	if d.deps.remote != nil {
		d.deps.remote(r)
	}
	return r
}

// secretIsSet says whether src holds the secret, without reading its value
// from a source that would prompt for it.
func secretIsSet(src SecretSource, name string) (bool, error) {
	if f, ok := src.(*FileSecrets); ok {
		if _, err := os.Lstat(f.Path(name)); errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return true, nil
	}
	names, err := src.List()
	if err != nil {
		return false, err
	}
	for _, n := range names {
		if n == name {
			return true, nil
		}
	}
	return false, nil
}
