package daemon_test

import (
	"context"
	"path/filepath"
	"regexp"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/contract"
)

// The daemon fully configured, as an owner who gives it everything runs it:
// commands under the machine's confinement, snapshots on (the default), and
// a remote with a credential and leave to push, so that git_fetch and
// git_push are listed. Its listing is held to the budget here, where it is
// largest: main once passed its own bound unseen at twenty-four tools,
// because no test listed those two. The remote is served on this machine
// behind a made-up credential: no network and no real credential.
func TestTheFullyConfiguredDaemonsListingIsWithinTheBudget(t *testing.T) {
	g := newGitPlace(t, "made-up", nil)
	endpoint, client, stop := g.start(t)
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: endpoint, Scratch: ".conformance-listing", ID: "test", Version: "test",
		HTTPClient: client, Only: []string{"ListingIsWithinBudget"}})
	require.NoError(t, err)
	require.Len(t, report.Checks, 1)
	assert.Equal(t, conformance.Passed, report.Checks[0].Status, "%v", report.Checks[0].Failures)
	for _, name := range []string{contract.ToolGitFetch, contract.ToolGitPush, contract.ToolFileSnapshots, contract.ToolRestoreFiles, contract.ToolShell} {
		assert.Contains(t, report.Tools, name)
	}
	assert.Len(t, report.Tools, len(contract.Tools())-len(contract.Unbuilt()), "every tool of the contract that is built")
	assert.LessOrEqual(t, report.Listing.BaselineCharacters, conformance.ListingBudget)
	t.Logf("the fully configured daemon lists %d tools in %d characters", len(report.Tools), report.Listing.BaselineCharacters)
	require.NoError(t, stop())
}

// change's description says that a directory a delete or a move empties is
// removed with rmdir in the shell: under the machine's confinement a
// command can, of a directory of the work tree, and the change tool cannot.
func TestAConfinedCommandRemovesAnEmptiedDirectory(t *testing.T) {
	g := newGitPlace(t, "made-up", nil)
	session, stop := g.connect(t)
	out, refused := called(t, session, "write", map[string]any{"path": "emptied/only.txt", "content": "one\n"})
	require.False(t, refused, out)
	listed, refused := called(t, session, "stat", map[string]any{"path": "emptied/only.txt"})
	require.False(t, refused, listed)
	version := regexp.MustCompile(`version:([0-9a-f]{12})`).FindStringSubmatch(listed)
	require.Len(t, version, 2, listed)
	out, refused = called(t, session, "change", map[string]any{"operations": []any{map[string]any{"op": "move", "path": "emptied/only.txt", "to": "moved.txt", "version": version[1]}}})
	require.False(t, refused, out)
	assert.DirExists(t, filepath.Join(g.root, "emptied"), "a directory a move empties stays")
	out, refused = called(t, session, "shell", map[string]any{"command": "rmdir emptied && echo removed"})
	require.False(t, refused, out)
	assert.Contains(t, out, "removed")
	assert.NoDirExists(t, filepath.Join(g.root, "emptied"))
	for _, def := range listedTools(t, session) {
		if def.Name == "change" {
			assert.Contains(t, def.Description, "remove it with rmdir in shell")
		}
	}
	require.NoError(t, stop())
}

func listedTools(t *testing.T, session *sdk.ClientSession) []*sdk.Tool {
	t.Helper()
	listed, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	return listed.Tools
}
