package conformance

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A text names a tool of the contract the server does not list where it
// sends a model to it: a name with an underscore wherever it stands, and a
// name that is also a word only where it is plainly a tool's. Ordinary prose
// names nothing.
func TestATextNamingAToolThatIsNotListedIsFound(t *testing.T) {
	listed := []string{"read", "write", "workspace"}
	for text, want := range map[string][]string{
		"commit with git_commit when you are done":                {"git_commit"},
		"then restore_files puts it back; or (process_kill)":      {"process_kill", "restore_files"},
		"run it with `shell`":                                     {"shell"},
		"call shell with the command":                             {"shell"},
		`patch {"patch": "..."}`:                                  {"patch"},
		"as change's `check` says":                                {"change"},
		"read the file, then write it; a shell script; a patch":   nil,
		"no download and no install from a registry will work":    nil,
		"call read, then `write`":                                 nil,
		"the my_git_commit_tool and git_commits are not its name": nil,
		"`file_snapshots.guard_seconds` is a field of a result":   nil,
		"call file_snapshots.":                                    {"file_snapshots"},
	} {
		assert.Equal(t, want, NamedUnlisted(text, listed), text)
	}
}
