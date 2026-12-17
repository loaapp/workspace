package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/loaapp/workspace/engine"
)

// An owner keeps things beside the daemon's configuration: a copy of it
// from before a change, a credential's file, notes. No command reads the
// configuration itself, and none should read what lies beside it either.
// So the directory a file of the daemon's own is in is made empty to every
// command, where that takes nothing from a command that it needs.

// keepApart hides file, one of the daemon's own (what says which, for the
// log), from every command, and with it the directory that holds it where
// that is a directory of the daemon's alone: it holds files only, and
// neither the workspace nor a directory of the command's path is in it.
// The directory is then empty to a command, the file's own name included.
// Otherwise the directory stays as it is, the file alone is hidden, and
// the start says which other files a command can read there.
func (d *Daemon) keepApart(ec *engine.Config, file, what string) {
	dir := filepath.Dir(file)
	if slices.Contains(ec.Hidden, dir) {
		return
	}
	why, others := d.needed(dir, file)
	if why == "" {
		ec.Hidden = append(ec.Hidden, dir)
		d.apart = append(d.apart, dir)
		return
	}
	ec.Hidden = append(ec.Hidden, file)
	attrs := []any{slog.String("directory", dir), slog.String("why", why)}
	if len(others) > 0 {
		attrs = append(attrs, slog.String("readable", strings.Join(others, ", ")))
	}
	d.log.Warn("the directory of the daemon's "+what+" is not hidden from commands: the file itself is, and whatever else is kept there a command can read. "+
		"Keep the "+what+" in a directory of its own (such as /etc/workspace)", attrs...)
}

// needed says why dir cannot be made empty to a command ("" when it can),
// and the names of the other things in it, at most twenty.
func (d *Daemon) needed(dir, file string) (why string, others []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "it could not be listed: " + err.Error(), nil
	}
	held := false
	for _, e := range entries {
		if e.Name() == filepath.Base(file) {
			continue
		}
		if len(others) < 20 {
			others = append(others, e.Name())
		}
		if e.IsDir() {
			held = true
		}
	}
	switch {
	case dir == "/" || filepath.Dir(dir) == "/":
		return "it is one of the machine's own directories, which a command needs", others
	case within(d.cfg.Root, dir):
		return "it holds the workspace", others
	case held:
		return "it holds other directories, so it is not the daemon's alone", others
	}
	for _, p := range filepath.SplitList(d.cfg.Path) {
		if p != "" && within(p, dir) {
			return "it holds " + p + ", a directory of the command's path", others
		}
	}
	return "", nil
}
