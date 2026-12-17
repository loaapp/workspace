package daemon

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The daemon keeps no token. It keeps the SHA-256 of one, so that nothing
// on its disk and nothing it holds in memory lets a reader call it: a
// command that reads the file, or the daemon's memory, learns a hash. The
// token itself is shown once, when it is made, and is the caller's to keep.

// tokenFile is the hash's file under the daemon's data directory.
const tokenFile = "token.sha256"

// tokenBytes is the token's length before it is written as text.
const tokenBytes = 32

// NewToken makes a token from random, keeps its hash under the data
// directory in place of any there was, and answers the token: the only
// time it is seen. random fills its argument with randomness; main hands it
// in.
func NewToken(data string, random func([]byte) error) (string, error) {
	if !filepath.IsAbs(data) {
		return "", errors.New("the daemon's data directory is an absolute path")
	}
	raw := make([]byte, tokenBytes)
	if err := random(raw); err != nil {
		return "", fmt.Errorf("no randomness for a token: %w", err)
	}
	token := "wst_" + base64.RawURLEncoding.EncodeToString(raw)
	if err := os.MkdirAll(data, 0o700); err != nil {
		return "", fmt.Errorf("the data directory could not be made: %w", err)
	}
	sum := sha256.Sum256([]byte(token))
	// a workspace that was placed by its first call keeps the hash callers present in
	// its record too, and the record is what a restart goes by (setup.go). The record
	// is read and checked first; then both are written, and if the second is not, the
	// first is put back: on any failure nothing has changed and no token is lost.
	rec, err := readSetupRecord(data)
	if err != nil {
		return "", err
	}
	var before []byte
	if rec != nil {
		before, _ = os.ReadFile(filepath.Join(data, setupFile))
		rec.Spec.TokenSHA256 = hex.EncodeToString(sum[:])
		if err := writeSetupRecord(data, *rec); err != nil {
			return "", err
		}
	}
	if err := writeTokenHash(data, sum[:]); err != nil {
		if before != nil {
			_ = os.WriteFile(filepath.Join(data, setupFile), before, 0o600)
		}
		return "", err
	}
	return token, nil
}

// writeTokenHash keeps the hash of the token callers present under the data
// directory, in place of any there was: beside the file and renamed over it,
// so that a daemon reading it never reads half a hash.
func writeTokenHash(data string, sum []byte) error {
	tmp, err := os.CreateTemp(data, ".token-*")
	if err != nil {
		return fmt.Errorf("the token's hash could not be written: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(hex.EncodeToString(sum) + "\n")
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(data, tokenFile))
	}
	if err != nil {
		return fmt.Errorf("the token's hash could not be written: %w", err)
	}
	return nil
}

// ErrNoToken is the daemon's start without a token made for it.
var ErrNoToken = errors.New("no token has been made for this workspace: run `workspace token new --config <file>` as the daemon's user, and give the token it prints to the sessions that may call")

// loadTokenHash reads the hash of the token callers must present.
func loadTokenHash(data string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(data, tokenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoToken
	}
	if err != nil {
		return nil, fmt.Errorf("the token's hash could not be read: %w", err)
	}
	sum, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(sum) != sha256.Size {
		return nil, errors.New("the token's hash file does not hold a hash: make a new token with `workspace token new`")
	}
	return sum, nil
}

// presented says whether the request's Authorization header carries the
// token whose hash is want. The comparison takes the same time whatever is
// presented.
func presented(header string, want []byte) bool {
	token, ok := strings.CutPrefix(header, "Bearer ")
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], want) == 1 && ok
}

// presentedRaw says whether value, a header's whole value, is the token
// whose hash is want: the header token_header names carries the token with
// no "Bearer " before it. The comparison takes the same time whatever is
// presented.
func presentedRaw(value string, want []byte) bool {
	sum := sha256.Sum256([]byte(value))
	return subtle.ConstantTimeCompare(sum[:], want) == 1
}
