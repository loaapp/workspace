package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
)

// The fixture of the engine's behaviour tests: enginetest's, which places a
// repository for each workspace a test opens and constructs an engine over
// it, with what an embedder does around the engine written here plainly:
// the reply of an open, and a close that asks for a last checkpoint first.

// gitFixture is the fixture with the local clone a local open works beside.
type gitFixture struct {
	*enginetest.Fixture
	local string
}

func newGitFixture(t *testing.T) *gitFixture {
	t.Helper()
	return &gitFixture{Fixture: enginetest.NewFixture(t)}
}

// openInput is a workspace's open as its caller asks it: beside the local
// clone or from the remote; the ref and the branch.
type openInput struct {
	Local  bool   `json:"local,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Branch string `json:"branch,omitempty"`
}

// open opens the workspace named name as an embedder does: its repository
// placed, its engine constructed under the fixture's policy. A name that is
// open already answers the workspace there.
func (f *gitFixture) open(t testing.TB, name string, in openInput) (*enginetest.Space, error) {
	t.Helper()
	o := enginetest.Open{Ref: in.Ref, Branch: in.Branch}
	if in.Local {
		o.Local = f.local
	}
	return f.Open(t, name, o)
}

// eng is the engine of the workspace named name, which the test opened.
func (f *gitFixture) eng(t testing.TB, name string) *engine.Engine {
	t.Helper()
	sp := f.Space(name)
	require.NotNil(t, sp, "the test did not open the workspace %s", name)
	return sp.Engine
}

// method is a workspace's method as an embedder makes it: open (the
// repository placed, the engine constructed, and where it stands answered),
// close (a last checkpoint asked for, then the engine closed), checkpoint,
// or an operation; the reply encoded, a refusal a reply.
func (f *gitFixture) method(t testing.TB, ctx context.Context, name string, c engine.Call, method string, args json.RawMessage) (json.RawMessage, error) {
	t.Helper()
	switch method {
	case "open":
		var in openInput
		if err := engine.DecodeArgs(args, &in); err != nil {
			return engine.Encode(engine.Refusal(err))
		}
		sp, err := f.open(t, name, in)
		if err != nil {
			return engine.Encode(engine.Refusal(err))
		}
		st, err := sp.Engine.Standing(ctx)
		if err != nil {
			return engine.Encode(engine.Refusal(err))
		}
		result := map[string]any{"local": st.Local, "branch": st.Branch, "base": sp.Placed.Base, "head": st.Head, "dirty": st.Dirty,
			"text": fmt.Sprintf("workspace open on %s at %s", st.Branch, st.Head)}
		if st.Sandbox != "" {
			result["sandbox"] = st.Sandbox
		} else {
			result["sandbox_error"] = st.SandboxError
		}
		body := map[string]any{"local": st.Local, "remote": sp.Placed.Remote, "branch": st.Branch, "base": sp.Placed.Base, "head": st.Head}
		dirty := st.Dirty
		return engine.Encode(engine.Reply{Result: mustRaw(result), Fact: &engine.Fact{Kind: engine.FactOpen, Body: mustRaw(body)},
			State: engine.StateDelta{Local: st.Local, Branch: st.Branch, Head: st.Head, Dirty: &dirty}}, nil)
	case "close":
		e := f.eng(t, name)
		raw, err := e.Checkpoint(ctx, "the workspace ended")
		if err != nil {
			return nil, err
		}
		var cp struct {
			Result struct {
				Hash string `json:"hash"`
			} `json:"result"`
			Error *engine.ReplyError `json:"error"`
		}
		if err := json.Unmarshal(raw, &cp); err != nil {
			return nil, err
		}
		if cp.Error != nil && cp.Error.Code != engine.CodeClosed {
			return raw, nil
		}
		if err := e.Close(ctx, "the workspace ended"); err != nil {
			return engine.Encode(engine.Refusal(err))
		}
		body := map[string]any{"reason": "the workspace ended"}
		if cp.Result.Hash != "" {
			body["checkpoint"] = cp.Result.Hash
		}
		return engine.Encode(engine.Reply{Result: mustRaw(body), Fact: &engine.Fact{Kind: engine.FactClose, Body: mustRaw(body)}}, nil)
	case "checkpoint":
		var in struct {
			Reason string `json:"reason"`
		}
		_ = engine.DecodeArgs(args, &in)
		return f.eng(t, name).Checkpoint(ctx, in.Reason)
	}
	return f.eng(t, name).Method(ctx, c, method, args)
}

// do makes method on the workspace named name as the call callID and
// decodes its reply.
func (f *gitFixture) do(t testing.TB, name, callID, method string, args any) reply {
	t.Helper()
	raw, _ := json.Marshal(args)
	out, err := f.method(t, context.Background(), name, engine.Call{ID: callID}, method, raw)
	require.NoError(t, err, method)
	var r reply
	require.NoError(t, json.Unmarshal(out, &r), string(out))
	return r
}

type reply struct {
	Result map[string]json.RawMessage `json:"result"`
	Error  *engine.ReplyError         `json:"error"`
	Fact   *struct {
		Kind string                     `json:"kind"`
		Body map[string]json.RawMessage `json:"body"`
	} `json:"fact"`
	Facts []struct {
		Kind string                     `json:"kind"`
		Body map[string]json.RawMessage `json:"body"`
	} `json:"facts"`
	State engine.StateDelta `json:"state"`
}

func (r reply) text(t testing.TB) string {
	t.Helper()
	var s string
	require.NoError(t, json.Unmarshal(r.Result["text"], &s))
	return s
}

func (r reply) str(t testing.TB, key string) string {
	t.Helper()
	var s string
	require.NoError(t, json.Unmarshal(r.Result[key], &s), key)
	return s
}

func (r reply) num(t testing.TB, key string) int {
	t.Helper()
	var n int
	require.NoError(t, json.Unmarshal(r.Result[key], &n), key)
	return n
}

var callIDs atomic.Int64

// call makes method on the workspace p.w1, each call its own id, as each
// recorded call has.
func call(t testing.TB, f *gitFixture, method string, args any) reply {
	t.Helper()
	return f.do(t, "p.w1", fmt.Sprintf("x%d", callIDs.Add(1)), method, args)
}

func mustRaw(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// hasCode says a reply's refusal has the code.
func hasCode(r reply, code string) bool { return r.Error != nil && r.Error.Code == code }

var _ = fault.HasCode

// isSecretRef is the embedder's word for which values of a policy's env are
// references: here two forms, "secret:<ref>" and a value carrying
// "${NAME}". The engine has none of its own (Config.IsSecretRef).
func isSecretRef(v string) bool {
	return strings.HasPrefix(v, "secret:") || regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`).MatchString(v)
}
