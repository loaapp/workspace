package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/loaapp/workspace/tool"
)

// A client holds the list of tools it fetched when it connected, with
// their descriptions and the shapes of their results, and the daemon keeps
// no session: a client that was connected before a restart does not learn
// that the list is another one (docs/notes/restart-under-a-client.md). So
// the daemon says it where its owner is looking at that moment, the log of
// the start: when what it lists differs from what its last start listed,
// clients connected before must reconnect.

// listedFile is where the daemon keeps what its last start listed, under
// its data directory.
const listedFile = "tools.json"

// listed is what a start listed: each tool's name with a digest of its
// definition (its description, its arguments and the shape of its result).
type listed map[string]string

func listedOf(defs []tool.Def) listed {
	out := listed{}
	for _, def := range defs {
		raw, _ := json.Marshal(def)
		sum := sha256.Sum256(raw)
		out[def.Name] = hex.EncodeToString(sum[:8])
	}
	return out
}

// sayIfListChanged compares what this start lists with what the last one
// did, warns when they differ, and keeps this start's for the next. A
// first start has nothing to compare with and says nothing.
func (d *Daemon) sayIfListChanged(defs []tool.Def) {
	now := listedOf(defs)
	file := filepath.Join(d.cfg.Data, listedFile)
	if raw, err := os.ReadFile(file); err == nil {
		var was listed
		if json.Unmarshal(raw, &was) == nil {
			var added, removed, changed []string
			for name, sum := range now {
				switch old, ok := was[name]; {
				case !ok:
					added = append(added, name)
				case old != sum:
					changed = append(changed, name)
				}
			}
			for name := range was {
				if _, ok := now[name]; !ok {
					removed = append(removed, name)
				}
			}
			if len(added)+len(removed)+len(changed) > 0 {
				attrs := []any{}
				for what, names := range map[string][]string{"added": added, "removed": removed, "changed": changed} {
					if len(names) > 0 {
						slices.Sort(names)
						attrs = append(attrs, slog.String(what, strings.Join(names, " ")))
					}
				}
				d.log.Warn("the tools this daemon lists differ from its last start's: a client that was connected before this start still holds the old list, "+
					"its descriptions and the shapes of its results, and must reconnect (in Claude Code: /mcp, the server, reconnect)", attrs...)
			}
		}
	}
	raw, err := json.Marshal(now)
	if err != nil {
		return
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		d.log.Warn("what this start lists could not be kept for the next start to compare with", slog.Any("error", err))
		return
	}
	if err := os.Rename(tmp, file); err != nil {
		d.log.Warn("what this start lists could not be kept for the next start to compare with", slog.Any("error", err))
	}
}
