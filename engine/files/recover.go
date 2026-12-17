package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/loaapp/workspace/engine/state"
)

// Recovery is what Recover did with a change a stop cut short.
type Recovery struct {
	// How is what the receipt is to be resolved as: state.PutBack, every
	// path as it was before the change; state.Abandoned, something else
	// wrote one of its paths, and none was touched; or "" where a path
	// could not be put back now, and the receipt is to stay unfinished, for
	// the next start to try again.
	How string
	// PutBack are the paths that were put back: those the change had
	// reached. Elsewhere, the paths that are at neither the version before
	// nor the one the change meant to leave (Abandoned), or that could not
	// be put back ("").
	PutBack, Elsewhere []string
}

// Recover puts back the files of a change a stop cut short, its receipt r
// unfinished, in the work tree at root: what the engine does at its start
// (docs/design.md §5). before reads what a path held before the change.
//
// Each path of the receipt is at the version it was before (the change
// did not reach it, or put it back), at the version the change meant to
// leave (Intended: it was written), or at some third version. Where every
// path is one of the first two, those the change reached are put back:
// their content and mode, or removed where they were absent. Where any is
// at a third version, something else wrote it after the change, and none of
// the receipt's files is touched: putting back the others would leave a
// tree that never was.
//
// A directory the change made for a new file is not removed: the receipt
// does not record directories, and a directory the change cannot be shown
// to have made is never removed. What is left is at most an empty
// directory where a new file was put back.
//
// A path is reached under root only through directories: one whose
// directory now resolves outside root, or that is not a regular file, is at
// a third version.
func Recover(ctx context.Context, root string, r state.Receipt, before func(path string) (io.ReadCloser, error)) (Recovery, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return Recovery{}, fmt.Errorf("the work tree's root %s: %w", root, err)
	}
	type reached struct {
		f   state.ReceiptFile
		abs string
	}
	var back []reached
	var out Recovery
	for _, f := range r.Files {
		abs, ok := inside(real, f.Path)
		now := ""
		if ok {
			if now, err = versionAt(abs); err != nil {
				return Recovery{}, fmt.Errorf("receipt %s: %s: %w", r.ID, f.Path, err)
			}
		}
		switch {
		case now != "" && now == f.Before:
		case now != "" && f.Intended != "" && now == f.Intended:
			back = append(back, reached{f: f, abs: abs})
		default:
			out.Elsewhere = append(out.Elsewhere, f.Path)
		}
	}
	if len(out.Elsewhere) > 0 {
		out.How = state.Abandoned
		return out, nil
	}
	for _, b := range back {
		if err := ctx.Err(); err != nil {
			return Recovery{}, err
		}
		if err := putBackOne(b.abs, b.f, before); err != nil {
			out.Elsewhere = append(out.Elsewhere, b.f.Path)
			continue
		}
		out.PutBack = append(out.PutBack, b.f.Path)
	}
	if len(out.Elsewhere) == 0 {
		out.How = state.PutBack
	}
	return out, nil
}

// putBackOne puts one path of a receipt back: the content it held and its
// mode, or nothing where it was absent.
func putBackOne(abs string, f state.ReceiptFile, before func(path string) (io.ReadCloser, error)) error {
	if f.Before == absent {
		if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return syncDir(filepath.Dir(abs))
	}
	rc, err := before(f.Path)
	if err != nil {
		return err
	}
	b, err := readAll(rc)
	if err != nil {
		return err
	}
	if Hash(b) != f.Before {
		return fmt.Errorf("what was kept of %s is not its version before", f.Path)
	}
	return atomicWrite(abs, b, f.Mode, false, syncDir)
}

// inside is the path of the workspace rel under root, and whether its
// directory, as far as it exists, resolves inside root.
func inside(root, rel string) (string, bool) {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if rel == "" || filepath.IsAbs(rel) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", false
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	dir := filepath.Dir(abs)
	for {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return abs, real == root || strings.HasPrefix(real, root+string(filepath.Separator))
		}
		if !errors.Is(err, fs.ErrNotExist) || dir == root || len(dir) <= len(root) {
			return abs, false
		}
		dir = filepath.Dir(dir)
	}
}
