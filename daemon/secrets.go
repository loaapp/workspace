package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The daemon's secrets: named values that only the daemon reads, kept where
// the configuration says (secrets.dir). A person sets one with `workspace
// secret set`, never by editing the configuration, and the value is in no
// argument, no log and no result. Two sources keep them, files and the
// macOS keychain, behind SecretSource.

// The sources secrets are kept in.
const (
	// SourceFile keeps a secret in a file of its own in secrets.dir.
	SourceFile = "file"
	// SourceKeychain keeps a secret in the macOS login keychain, under the
	// service KeychainService. It is in a build for macOS with cgo only.
	SourceKeychain = "keychain"
	// KeychainService is the service of the keychain's items; the account
	// of each is the secret's name.
	KeychainService = "run.loa.workspace"
)

// SecretsConfig is where the daemon's secrets are kept.
type SecretsConfig struct {
	// Source is `file` or `keychain`. Empty: `keychain` in a build for macOS
	// with cgo, `file` in any other (DefaultSecretsSource).
	Source string `yaml:"source"`
	// Dir is the directory of the file source: an absolute path, apart from
	// the workspace and the daemon's data. Empty: the machine's default
	// (DefaultSecretsDir). It is a fault with the keychain source, which
	// keeps nothing in a directory.
	Dir string `yaml:"dir"`
}

// DefaultSecretsSource is the source used when the configuration names none:
// the keychain where this build has it, the file elsewhere.
func DefaultSecretsSource() string { return defaultSecretsSource(keychainBuilt) }

func defaultSecretsSource(built bool) string {
	if built {
		return SourceKeychain
	}
	return SourceFile
}

// faults are what is wrong with the choice of source. built says whether the
// keychain is in the build; it is a parameter so that every build tests it.
func (s SecretsConfig) faults(built bool) []string {
	var out []string
	switch s.Source {
	case SourceFile:
	case SourceKeychain:
		if !built {
			out = append(out, "secrets.source: keychain is not in this build, which has the macOS keychain only when built for macOS with cgo; use secrets.source: file")
		}
		if s.Dir != "" {
			out = append(out, "secrets.dir: the keychain source keeps no secret in a directory; remove secrets.dir, or use secrets.source: file")
		}
	default:
		out = append(out, fmt.Sprintf("secrets.source: %q is not a source; use %s or %s", s.Source, SourceFile, SourceKeychain))
	}
	return out
}

// DefaultSecretsDir is where secrets are kept when the configuration names
// no directory: /etc/workspace/secrets, and on macOS the daemon user's
// ~/Library/Application Support/run.loa.workspace/secrets. It is empty on
// macOS when the home directory is not known.
func DefaultSecretsDir(goos, home string) string {
	if goos == "darwin" {
		if home == "" {
			return ""
		}
		return filepath.Join(home, "Library", "Application Support", "run.loa.workspace", "secrets")
	}
	return "/etc/workspace/secrets"
}

// MaxSecretBytes is the longest a secret's value is: a token on one line.
const MaxSecretBytes = 4 << 10

var secretName = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// ValidSecretName says name is a secret's name: lowercase letters, digits
// and `-`, one to sixty-four of them.
func ValidSecretName(name string) error {
	if !secretName.MatchString(name) {
		return fmt.Errorf("%q is not a secret's name: use 1 to 64 lowercase letters, digits and `-`", name)
	}
	return nil
}

// Errors of a secret source, to be matched with errors.Is. None holds a
// value.
var (
	// ErrSecretNotSet is a secret that is not there.
	ErrSecretNotSet = errors.New("the secret is not set")
	// ErrSecretName is a name that is not a secret's.
	ErrSecretName = errors.New("not a secret's name")
	// ErrSecretValue is a value that is not one line of at most MaxSecretBytes.
	ErrSecretValue = errors.New("not a value a secret can hold")
)

// SecretSource is where secrets are kept: by name, a value on one line.
// Nothing it returns as an error holds a value.
type SecretSource interface {
	Get(name string) (string, error)
	Set(name, value string) error
	List() ([]string, error)
	Remove(name string) error
}

// ParseSecretValue is a value as read from a file or a stream: its trailing
// line ending taken off, and the rest checked to be one non-empty line of at
// most MaxSecretBytes that is no private key. The error says what is wrong
// and never holds the value.
func ParseSecretValue(raw []byte) (string, error) {
	if len(raw) > MaxSecretBytes+2 {
		return "", fmt.Errorf("%w: it is longer than %d bytes, which is no token on one line", ErrSecretValue, MaxSecretBytes)
	}
	text := strings.TrimRight(string(raw), "\r\n")
	return text, checkSecretValue(text)
}

func checkSecretValue(text string) error {
	switch {
	case strings.TrimSpace(text) == "":
		return fmt.Errorf("%w: it is empty; give the value on one line", ErrSecretValue)
	case len(text) > MaxSecretBytes:
		return fmt.Errorf("%w: it is longer than %d bytes, which is no token on one line", ErrSecretValue, MaxSecretBytes)
	case strings.Contains(text, "-----BEGIN"):
		return fmt.Errorf("%w: it holds a key, not a token. An SSH key is not taken yet: use a token for an https remote", ErrSecretValue)
	case strings.ContainsAny(text, "\n\r"):
		return fmt.Errorf("%w: it holds more than one line; the value is one line, a token or user:token", ErrSecretValue)
	}
	return nil
}

// FileSecrets keeps each secret in a file of its own, <Dir>/<name>, owned by
// the daemon's user, mode 0600. The daemon reads it under the rules of a
// credential's file: the same owner and mode checks.
type FileSecrets struct {
	Dir string
	// Me and Mine are the user and group the files must belong to (root
	// also may own one): the daemon's own.
	Me, Mine uint32
}

// OpenSecrets is the source the configuration names, for the user that runs
// this process.
func OpenSecrets(c Config) (SecretSource, error) {
	switch c.Secrets.Source {
	case SourceKeychain:
		if !keychainBuilt {
			return nil, errors.New(c.Secrets.faults(false)[0])
		}
		return openKeychain(), nil
	case SourceFile, "":
	default:
		return nil, errors.New(c.Secrets.faults(keychainBuilt)[0])
	}
	if c.Secrets.Dir == "" {
		return nil, errors.New("secrets.dir: no directory is named and the machine has no default for it; name an absolute path")
	}
	return &FileSecrets{Dir: c.Secrets.Dir, Me: uint32(os.Getuid()), Mine: uint32(os.Getgid())}, nil
}

// Path is the file a secret is in.
func (f *FileSecrets) Path(name string) string { return filepath.Join(f.Dir, name) }

func (f *FileSecrets) named(name string) error { return checkSecretName(name) }

func checkSecretName(name string) error {
	if err := ValidSecretName(name); err != nil {
		return fmt.Errorf("%w: %v", ErrSecretName, err)
	}
	return nil
}

// Get reads a secret. A secret that is not there is ErrSecretNotSet; a file
// that is wrong is said, with the command that puts it right.
func (f *FileSecrets) Get(name string) (string, error) {
	if err := f.named(name); err != nil {
		return "", err
	}
	path := f.Path(name)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: %s", ErrSecretNotSet, name)
	}
	return readOneLine("secret "+name, path, f.Me, f.Mine)
}

// Set writes a secret: the directory is made 0700 if it is not there, the
// value goes to a file of its own in it, mode 0600, which is synced and
// renamed over the secret, so that a reader sees the old value or the new
// one and never half of either.
func (f *FileSecrets) Set(name, value string) error {
	if err := f.named(name); err != nil {
		return err
	}
	if err := checkSecretValue(value); err != nil {
		return err
	}
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		return fmt.Errorf("the secrets directory %s: %w", f.Dir, pathError(err))
	}
	// a name that is no secret's, so List never shows it
	tmp := filepath.Join(f.Dir, "."+name+".tmp")
	_ = os.Remove(tmp)
	fh, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("a secret cannot be written in %s: %w", f.Dir, pathError(err))
	}
	fail := func(err error) error {
		_ = fh.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("the secret %s could not be written: %w", name, pathError(err))
	}
	if _, err := fh.WriteString(value + "\n"); err != nil {
		return fail(err)
	}
	if err := fh.Sync(); err != nil {
		return fail(err)
	}
	if err := fh.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("the secret %s could not be written: %w", name, pathError(err))
	}
	if err := os.Rename(tmp, f.Path(name)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("the secret %s could not be put in place: %w", name, pathError(err))
	}
	if d, err := os.Open(f.Dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// List is the names of the secrets that are set, sorted. It reads no value.
func (f *FileSecrets) List() ([]string, error) {
	entries, err := os.ReadDir(f.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the secrets directory %s: %w", f.Dir, pathError(err))
	}
	names := []string{}
	for _, e := range entries {
		if e.Type().IsRegular() && ValidSecretName(e.Name()) == nil {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// Remove deletes a secret. One that is not there is ErrSecretNotSet.
func (f *FileSecrets) Remove(name string) error {
	if err := f.named(name); err != nil {
		return err
	}
	if err := os.Remove(f.Path(name)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrSecretNotSet, name)
		}
		return fmt.Errorf("the secret %s could not be removed: %w", name, pathError(err))
	}
	return nil
}

var _ SecretSource = (*FileSecrets)(nil)

// errKeychainUnavailable is the error behind ErrKeychainUnavailable: the
// login keychain is locked, or there is none to use, or no one is there to
// answer its prompt.
var errKeychainUnavailable = errors.New("the login keychain cannot be used just now")
