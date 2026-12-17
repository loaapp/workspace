package files

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/loaapp/workspace/engine/fault"
)

// StatResult is a path's kind, size and content hash (a file's; "" for a
// directory), or that it does not exist.
type StatResult struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	Dir    bool   `json:"dir"`
	Size   int64  `json:"size"`
	Hash   string `json:"hash,omitempty"`
	// Link says the path as it was named is a symbolic link; what is said of
	// it is said of what it points to, which is inside the root. Binary says
	// a file is not text, by the rule read refuses one by.
	Link   bool `json:"link,omitempty"`
	Binary bool `json:"binary,omitempty"`
	// Executable says a file may be run.
	Executable bool `json:"executable,omitempty"`
}

// Stat is what path is, under the reading rules (outside the root and
// deny_read refused; a missing path is no error).
func (t *Tree) Stat(ctx context.Context, path string) (StatResult, error) {
	if err := ctx.Err(); err != nil {
		return StatResult{}, fault.Unavailable("the stat was cancelled", err)
	}
	abs, rel, err := t.Resolve(path, false)
	if err != nil {
		return StatResult{}, err
	}
	b, fi, err := t.load(abs, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return StatResult{Path: rel}, nil
	}
	if err != nil {
		return StatResult{}, err
	}
	out := StatResult{Path: rel, Exists: true, Dir: fi.IsDir(), Size: fi.Size()}
	if !fi.IsDir() {
		out.Hash = Hash(b)
		out.Binary = binary(b) || imageMime(b) != ""
		out.Executable = fi.Mode()&0o111 != 0
	}
	named := path
	if !filepath.IsAbs(named) {
		named = filepath.Join(t.root, named)
	}
	if li, err := os.Lstat(filepath.Clean(named)); err == nil && li.Mode()&os.ModeSymlink != 0 {
		out.Link = true
	}
	return out, nil
}
