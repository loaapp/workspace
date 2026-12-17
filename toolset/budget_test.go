package toolset_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// undoTool is an embedder's tool that reverts a receipt, as the hosted sandbox service's
// undo does. Named in the configuration, it makes the changing tools'
// descriptions longer, so the fullest listing has one.
func undoTool() tool.Tool {
	return tool.Tool{Def: tool.Def{Name: "undo", Description: "Reverts a change by its receipt.",
		Input:  map[string]any{"type": "object", "properties": map[string]any{"receipt": map[string]any{"type": "string"}}, "required": []any{"receipt"}, "additionalProperties": false},
		Output: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Hints:  tool.Hints{Destructive: true}},
		Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]any{}, nil }}
}

// fullFixture is the workspace with everything the contract can list today:
// commands (so a change may carry a check), snapshots on, a remote with a
// credential and leave to push (so git_fetch and git_push are listed), and
// an embedder's tool that reverts a receipt. The remote is served on this
// machine by git's own HTTP backend behind a made-up credential: no network
// and no real credential. With offered false, no confinement is available
// and none was chosen: shell and the process tools are not listed, and
// `check` is not offered.
func fullFixture(t *testing.T, offered bool) *fixture {
	t.Helper()
	cfg := toolset.Config{Tools: []tool.Tool{undoTool()}, Revert: "undo"}
	return newFixtureWith(t, cfg, func(f *enginetest.Fixture) {
		if !offered {
			f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), ""
		}
		s := enginetest.ServeGit(t, f.Remote, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
		f.Config.Remote = &engine.Remote{URL: s.URL, Loopback: true, Push: true,
			Credential: func(context.Context) (string, error) { return enginetest.MadeUpCredential, nil }}
		f.Config.Snapshots = steady(engine.Snapshots{})
	})
}

// listing is the size of reg's list as the checker measures it, through the
// MCP binding as a client receives it, with the checks that hold the list
// itself run over it too: each tool declared, what workspace says of the
// tools it lists and of a change, and the list the same at the end.
func listing(t *testing.T, reg *tool.Registry) *conformance.Report {
	t.Helper()
	return listingAs(t, reg, "test")
}

// listingAs is listing with the run's id: two runs against one workspace
// each send ids of their own.
func listingAs(t *testing.T, reg *tool.Registry, id string) *conformance.Report {
	t.Helper()
	srv := httptest.NewServer(mcp.Handler(reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: "conformance-scratch", ID: id, Version: "test",
		Only: []string{"ToolsAreDeclared", "ChangesSayWhatIsKept", "ListingIsWithinBudget", "ListIsStable"}})
	require.NoError(t, err)
	require.Len(t, report.Checks, 4)
	return report
}

// The listing is held to its budget where it is largest: every tool the
// contract lists today, in a workspace that has all it takes to list them,
// with an embedder's revert tool named in the changing tools, and with
// `check` offered as well as not. Main once passed its own bound unseen, at
// twenty-four tools, because no test listed git_fetch and git_push.
//
// shell's description grows with what the workspace has to say (a
// confinement, hosts, secrets) up to the bound on one description, which a
// test here cannot build everywhere it runs: its room to grow is counted as
// though it were used.
func TestTheFullListingIsWithinTheBudget(t *testing.T) {
	t.Parallel()
	for _, offered := range []bool{false, true} {
		f := fullFixture(t, offered)
		report := listing(t, f.reg)
		for _, c := range report.Checks {
			assert.Equal(t, conformance.Passed, c.Status, "check offered %v: %s: %v", offered, c.Name, c.Failures)
		}
		l := report.Listing
		var listed []string
		for _, ts := range l.Tools {
			if ts.Baseline {
				listed = append(listed, ts.Name)
			}
		}
		var unlisted []string
		for _, name := range contract.Tools() {
			if !slices.Contains(listed, name) {
				unlisted = append(unlisted, name)
			}
		}
		if !offered {
			// without commands the baseline is the smaller, and is measured
			// for the figure
			t.Logf("check not offered, no commands: the baseline's %d tools in %d characters", len(listed), l.BaselineCharacters)
			assert.LessOrEqual(t, l.BaselineCharacters, conformance.ListingBudget)
			continue
		}
		assert.Equal(t, slices.Sorted(maps.Keys(contract.Unbuilt())), unlisted, "every tool of the contract that is built is listed")
		room := conformance.DescriptionBudget - len(f.describes(t, contract.ToolShell))
		assert.LessOrEqual(t, l.BaselineCharacters+room, conformance.ListingBudget,
			"check offered %v: the baseline's %d tools in %d characters, and shell's description may grow by %d", offered, len(listed), l.BaselineCharacters, room)
		t.Logf("check offered %v: the baseline's %d tools in %d characters (%d with shell's at its longest); the embedder's in %d",
			offered, len(listed), l.BaselineCharacters, l.BaselineCharacters+room, l.ExtensionCharacters)
	}
}

// A directory a delete or a move of change empties stays, and change's
// description says to remove it with rmdir in shell, where shell is listed;
// where it is not, the description names no tool that is not there.
func TestChangeSaysHowAnEmptiedDirectoryIsRemoved(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	assert.Contains(t, f.describes(t, "change"), "one a delete or a move empties stays: remove it with rmdir in shell.")
	f.write(t, "emptied/only.txt", "one\n")
	f.ok(t, "change", map[string]any{"operations": []any{map[string]any{"op": "move", "path": "emptied/only.txt", "to": "moved.txt", "version": v(f.onDisk(t, "emptied/only.txt"))}}})
	assert.DirExists(t, filepath.Join(f.sp.Root, "emptied"))
	r := f.ok(t, "shell", map[string]any{"command": "rmdir emptied"})
	assert.Equal(t, float64(0), r["exit"], "%v", r)
	assert.NoDirExists(t, filepath.Join(f.sp.Root, "emptied"))

	bare := newFixture(t, func(f *enginetest.Fixture) { f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), "" })
	require.NotContains(t, bare.names(), "shell")
	d := bare.describes(t, "change")
	assert.Contains(t, d, "one a delete or a move empties stays. ")
	assert.NotContains(t, d, "shell")
}

// Where a check is offered, `check` is said in full once, on change, and
// shortly on write, edit and patch, which name change's for the rest; what
// a failed check does is said in each, where a model about to send one
// reads it; and its fields carry no description of their own. Where it is
// not offered, it is said as refused and nothing else.
func TestCheckIsSaidInFullOnce(t *testing.T) {
	t.Parallel()
	argument := func(d tool.Def) map[string]any {
		return d.Input["properties"].(map[string]any)["check"].(map[string]any)
	}
	f := newFixture(t, nil)
	for _, d := range f.reg.Defs() {
		if !slices.Contains([]string{"write", "edit", "patch", "change"}, d.Name) {
			continue
		}
		arg := argument(d)
		said := arg["description"].(string)
		assert.Contains(t, strings.ToLower(said), "exit non-zero and the change is put back and the call refused", d.Name)
		for field, f := range arg["properties"].(map[string]any) {
			assert.NotContains(t, f, "description", "%s: check.%s", d.Name, field)
		}
		assert.NotContains(t, d.Description, "`check`", "%s: the argument says it, and the description does not again", d.Name)
		switch d.Name {
		case "change":
			assert.Equal(t, "`{command, timeout?}`: a command, as shell takes it, run against the tree once the change is made, for at most `timeout` seconds (default and most 88); what it starts ends with it. "+
				"Exit non-zero and the change is put back and the call refused, `conflict.check_failed`, with the command's output; what the command itself wrote stays. "+
				"Passed, the result's `check` gives its `process`, `exit` and `output`. Other changes wait while it runs.", said)
		case "edit":
			assert.Contains(t, said, "as change's `check` says. With it, the edits land all or none.")
		default:
			assert.True(t, strings.HasSuffix(said, "as change's `check` says."), said)
		}
	}
	g := newFixture(t, func(f *enginetest.Fixture) { f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), "" })
	require.NotContains(t, g.names(), "shell")
	for _, d := range g.reg.Defs() {
		if slices.Contains([]string{"write", "edit", "patch", "change"}, d.Name) {
			assert.Equal(t, "(Not offered here: a call that sends it is refused.)", argument(d)["description"], d.Name)
		}
	}
}

// No description names a tool the server does not list (rule 1.2), in the
// fullest workspace and the barest: no commands, no git and no snapshots.
// The checker's rule finds a tool's name where a text sends a model to it;
// here, where the texts are ours, shell is held closer: the word is in no
// description of a server that does not list it.
func TestNoDescriptionNamesAToolThatIsNotListed(t *testing.T) {
	t.Parallel()
	least := newFixture(t, func(f *enginetest.Fixture) {
		f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), ""
		f.Config.GitMissing = "git is not installed on this machine"
	})
	assert.Equal(t, []string{"change", "edit", "glob", "grep", "list", "outline", "patch", "read", "stat", "workspace", "write"}, least.names(),
		"the least a workspace lists")
	for _, f := range []*fixture{fullFixture(t, true), least} {
		listed := f.names()
		for _, d := range f.reg.Defs() {
			for _, text := range texts(d) {
				assert.Empty(t, conformance.NamedUnlisted(text, listed), "%s: %q", d.Name, text)
				if !slices.Contains(listed, "shell") {
					assert.NotContains(t, strings.ToLower(text), "shell", "%s: %q", d.Name, text)
				}
			}
		}
	}
}

// texts are a tool's description and its arguments'.
func texts(d tool.Def) []string {
	out := []string{d.Description}
	var walk func(s map[string]any)
	walk = func(s map[string]any) {
		props, _ := s["properties"].(map[string]any)
		for _, p := range props {
			if p, ok := p.(map[string]any); ok {
				if said, ok := p["description"].(string); ok {
					out = append(out, said)
				}
				walk(p)
			}
		}
		if items, ok := s["items"].(map[string]any); ok {
			walk(items)
		}
	}
	walk(d.Input)
	return out
}

// sandboxed is the tools as the hosted sandbox service's edge lists them: each with an
// argument of the edge's own, `sandbox`, which it takes out before the call.
func sandboxed(t *testing.T, reg *tool.Registry) *tool.Registry {
	t.Helper()
	out := tool.NewRegistry()
	for _, d := range reg.Defs() {
		def := d
		input := map[string]any{}
		raw, _ := json.Marshal(d.Input)
		require.NoError(t, json.Unmarshal(raw, &input))
		props, _ := input["properties"].(map[string]any)
		if props == nil {
			props = map[string]any{}
			input["properties"] = props
		}
		props["sandbox"] = map[string]any{"type": "string", "description": "Which bound sandbox, by id or name. May be left out while exactly one sandbox is bound to this session."}
		def.Input = input
		name := d.Name
		require.NoError(t, out.Add(tool.Tool{Def: def, Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args map[string]any
			_ = json.Unmarshal(raw, &args)
			delete(args, "sandbox")
			raw, _ = json.Marshal(args)
			got, ref := reg.Call(ctx, name, raw)
			if ref != nil {
				return nil, ref
			}
			return got, nil
		}}))
	}
	return out
}

// What an embedder adds to a tool of the contract's name is the embedder's
// cost (§5): an argument the contract's tool has not is taken out of that
// tool's size and counted with the embedder's own tools, and the two sums
// are what a model is sent. The edge's `sandbox` on every tool leaves the
// baseline as it was.
func TestAnArgumentAnEmbedderAddsIsCountedAsItsOwn(t *testing.T) {
	t.Parallel()
	f := fullFixture(t, true)
	plain := listingAs(t, f.reg, "plain").Listing
	report := listingAs(t, sandboxed(t, f.reg), "sandboxed")
	for _, c := range report.Checks {
		assert.Equal(t, conformance.Passed, c.Status, "%s: %v", c.Name, c.Failures)
	}
	l := report.Listing
	assert.Equal(t, plain.BaselineCharacters, l.BaselineCharacters, "the baseline is the contract's text")
	// the argument as compact JSON, with the comma it takes in the schema
	each := len(`,"sandbox":{"description":"Which bound sandbox, by id or name. May be left out while exactly one sandbox is bound to this session.","type":"string"}`)
	added, own, with := 0, 0, 0
	for _, ts := range l.Tools {
		if ts.Baseline {
			want := each
			if ts.Name == "workspace" {
				want-- // its only argument, so no comma
			}
			assert.Equal(t, want, ts.Added, ts.Name)
			assert.Equal(t, []string{"sandbox"}, ts.AddedArguments, ts.Name)
			added += ts.Added
			with++
		} else {
			own += ts.Characters
		}
	}
	assert.Equal(t, 148, each)
	assert.Equal(t, added, l.AddedCharacters)
	assert.Equal(t, plain.ExtensionCharacters+each+added, l.ExtensionCharacters, "the additions are the extension's, beside its own tool, which has the argument too")
	assert.Equal(t, l.BaselineCharacters+l.ExtensionCharacters, l.Characters, "and the two sums are what a model is sent")
	assert.Greater(t, own, 0)
	t.Logf("baseline %d, extension %d (%d of it added to the contract's %d tools), sent %d", l.BaselineCharacters, l.ExtensionCharacters, added, with, l.Characters)
}

// Every string of the configuration a description says has a bound, and
// with each at its bound every description is within 1,500 characters and
// the listing within its budget: a remote's URL, the author, the hosts and
// the secrets' names, and the name of an embedder's tool that reverts a
// receipt. A name past its bound is refused when the tools are made.
func TestEveryConfiguredStringAtItsBoundFits(t *testing.T) {
	t.Parallel()
	at := func(c byte, n int) string { return strings.Repeat(string(c), n) }
	undo := undoTool()
	undo.Def.Name = "u" + at('n', toolset.MaxToolName-1)
	env := map[string]string{}
	var hosts []string
	for i := range 40 {
		env[fmt.Sprintf("S%02d", i)+at('E', engine.MaxEnvName-3)] = "secret:s"
		hosts = append(hosts, fmt.Sprintf("h%02d", i)+at('h', engine.MaxHost-3))
	}
	f := newFixtureWith(t, toolset.Config{Tools: []tool.Tool{undo}, Revert: undo.Def.Name}, func(f *enginetest.Fixture) {
		s := enginetest.ServeGit(t, f.Remote, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
		url := s.URL + "/" + at('q', engine.MaxRemoteURL-len(s.URL)-1) // past the repository: only what is said of it is tried here
		f.Config.Remote = &engine.Remote{URL: url, Loopback: true, Push: true,
			Credential: func(context.Context) (string, error) { return enginetest.MadeUpCredential, nil }}
		f.Config.Snapshots = steady(engine.Snapshots{})
		f.Config.Author = gitws.Identity{Name: at('n', engine.MaxAuthorName), Email: at('e', engine.MaxAuthorEmail-len("@b.test")) + "@b.test"}
		f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
		f.Config.Secrets = func(context.Context, string) (string, error) { return "value", nil }
		f.Policy.Env, f.Policy.Allow = env, hosts
	})
	require.Contains(t, f.names(), "git_push")
	for _, d := range f.reg.Defs() {
		assert.LessOrEqual(t, len(d.Description), conformance.DescriptionBudget, d.Name)
	}
	l := listing(t, f.reg).Listing
	room := conformance.DescriptionBudget - len(f.describes(t, contract.ToolShell))
	assert.LessOrEqual(t, l.BaselineCharacters+room, conformance.ListingBudget)
	t.Logf("at every bound: the baseline in %d characters (%d with shell's at its longest)", l.BaselineCharacters, l.BaselineCharacters+room)

	long := undoTool()
	long.Def.Name = at('u', toolset.MaxToolName+1)
	_, err := toolset.New(toolset.Config{Engine: f.sp.Engine, Tools: []tool.Tool{long}, Revert: long.Def.Name})
	assert.ErrorContains(t, err, fmt.Sprintf("named in %d characters, and a name the descriptions say is at most %d", toolset.MaxToolName+1, toolset.MaxToolName))
}
