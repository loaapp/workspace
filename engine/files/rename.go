package files

import (
	"errors"
	"io/fs"
	"os"
)

// renameIfAbsent renames from to to where nothing is at to, by looking
// first: something that appears at to between the look and the rename is
// replaced. It is renameNoReplace where the filesystem has no rename that
// refuses to replace.
func renameIfAbsent(from, to string) error {
	if _, err := os.Lstat(to); err == nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: fs.ErrExist}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(from, to)
}
