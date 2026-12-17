package engine_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/sandbox"
)

// A workspace keeps the environment's coding.sandbox at its open, and its
// commands run under what the node answers for it: the strategy the node
// has and allows, or unavailable.sandbox naming what is missing. The open
// says which (or why none), so the agent and the console see it before any
// command.
func TestAWorkspaceRunsUnderTheSandboxTheNodeChooses(t *testing.T) {
	ctx := context.Background()
	f := newGitFixture(t)
	nodeOf := func(allowed ...string) *sandbox.Node {
		return sandbox.NewNode([]sandbox.Probe{{Name: sandbox.Seatbelt, Reason: "sandbox-exec is not on this node's PATH"},
			{Name: sandbox.Bubblewrap, Reason: "bwrap is not on this node's PATH"}}, allowed, nil)
	}
	open := func(t *testing.T, node *sandbox.Node, want, actor string) (*engine.Engine, map[string]any) {
		t.Helper()
		f.Policy.Sandbox = want
		f.Config.Sandbox = node
		raw, err := f.method(t, ctx, actor, engine.Call{}, "open", json.RawMessage(`{}`))
		require.NoError(t, err)
		var r struct {
			Result map[string]any `json:"result"`
		}
		require.NoError(t, json.Unmarshal(raw, &r))
		return f.eng(t, actor), r.Result
	}

	e, res := open(t, nodeOf(sandbox.Seatbelt, sandbox.Bubblewrap), "", "p.a1")
	assert.Contains(t, res["sandbox_error"], "sandbox-exec is not on this node's PATH", "auto with nothing: the reason, before any command")
	_, err := e.Strategy()
	require.True(t, fault.HasCode(err, sandbox.CodeUnavailable), "%v", err)

	e, res = open(t, nodeOf(sandbox.None), "none", "p.a2")
	assert.Equal(t, "none", res["sandbox"])
	s, err := e.Strategy()
	require.NoError(t, err)
	assert.Equal(t, sandbox.None, s.Name())

	e, res = open(t, nodeOf(sandbox.Seatbelt), "none", "p.a3")
	assert.Contains(t, res["sandbox_error"], "--coding-sandbox", "none must be listed by the node")
	_, err = e.Strategy()
	require.True(t, fault.HasCode(err, sandbox.CodeUnavailable), "%v", err)

	// an engine built with no sandboxes at all refuses every command
	e, _ = open(t, nil, "none", "p.a4")
	_, err = e.Strategy()
	require.True(t, fault.HasCode(err, sandbox.CodeUnavailable), "%v", err)
}
