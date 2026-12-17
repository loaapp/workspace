package files

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/stretchr/testify/require"
)

// tempRoot is a fresh directory with its symlinks resolved (macOS's /var
// is a link to /private/var).
func tempRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return root
}

// newTree opens a Tree over a fresh root, o.Root filled in.
func newTree(t *testing.T, o Options) (*Tree, string) {
	t.Helper()
	root := tempRoot(t)
	o.Root = root
	tr, err := Open(o)
	require.NoError(t, err)
	return tr, root
}

// put writes content at root/rel, creating parents.
func put(t *testing.T, root, rel, content string) string {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
	require.NoError(t, os.WriteFile(abs, []byte(content), 0o644))
	return abs
}

// at sets a file's mtime to a fixed instant, seconds after an epoch.
func at(t *testing.T, root, rel string, sec int64) {
	t.Helper()
	ts := time.Unix(1_700_000_000+sec, 0)
	require.NoError(t, os.Chtimes(filepath.Join(root, filepath.FromSlash(rel)), ts, ts))
}

func content(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return string(b)
}

// requireCode asserts err is a *fault.Error with exactly code.
// checkApplied is the Value of an error's DetailCheckApplied.
func checkApplied(de *fault.Error) string {
	for _, d := range de.Details {
		if d.Code == DetailCheckApplied {
			return d.Value
		}
	}
	return ""
}

func requireCode(t *testing.T, err error, code string) *fault.Error {
	t.Helper()
	require.Error(t, err)
	de := fault.As(err)
	require.NotNil(t, de, "not a domain error: %v", err)
	require.Equal(t, code, de.Code, "reason: %s", de.Reason)
	return de
}

var bg = context.Background()
