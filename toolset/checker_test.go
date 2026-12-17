package toolset_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
)

// intercepted is a call as a broken server's tool meets it: its arguments,
// which it may change, and the call of the real tool, which it may make or
// not.
type intercepted struct {
	ctx  context.Context
	name string
	args map[string]any
	reg  *tool.Registry
	root string
}

// real calls the real tool with the arguments as they are now.
func (c *intercepted) real() (map[string]any, *tool.Refusal) {
	raw, _ := json.Marshal(c.args)
	out, ref := c.reg.Call(c.ctx, c.name, raw)
	if ref != nil {
		return nil, ref
	}
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	return m, nil
}

// command is the command of the check the call carries, "" for none.
func (c *intercepted) command() string {
	check, _ := c.args["check"].(map[string]any)
	s, _ := check["command"].(string)
	return s
}

// broken is the tools with one of them answering through fn, and every
// description passed through describe where it is given.
func broken(t *testing.T, reg *tool.Registry, root, name string, fn func(c *intercepted) (any, error), describe func(d tool.Def) tool.Def) *tool.Registry {
	t.Helper()
	out := tool.NewRegistry()
	for _, d := range reg.Defs() {
		def := d
		if describe != nil {
			def = describe(d)
		}
		require.NoError(t, out.Add(tool.Tool{Def: def, Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
			if d.Name != name || fn == nil {
				got, ref := reg.Call(ctx, d.Name, raw)
				if ref != nil {
					return nil, ref
				}
				return got, nil
			}
			var args map[string]any
			_ = json.Unmarshal(raw, &args)
			got, err := fn(&intercepted{ctx: ctx, name: d.Name, args: args, reg: reg, root: root})
			if ref, ok := got.(*tool.Refusal); ok && ref != nil {
				return nil, ref
			}
			return got, err
		}}))
	}
	return out
}

// answer is what a broken tool answers: its result or its refusal.
func answerOf(m map[string]any, ref *tool.Refusal) (any, error) {
	if ref != nil {
		return nil, ref
	}
	return m, nil
}

// The checker holds a server that runs checks to what a check does (§6.3),
// and every server to naming only the tools it lists (rule 1.2): a server
// wrong in one of these ways fails the check that holds it. Each case is a
// run of that check against a server of its own, in parallel; that no other
// check fails a server whose tools are right is TestTheCheckerHoldsTheTools'.
func TestTheCheckerCatchesACheckThatIsWrong(t *testing.T) {
	t.Parallel()
	cases := []struct {
		lie, tool, check, says string
		fn                     func(c *intercepted) (any, error)
		describe               func(d tool.Def) tool.Def
	}{
		{"write takes a check and does not run it", "write", "ChecksPutChangesBack", "expected a refusal, got a result",
			func(c *intercepted) (any, error) { delete(c.args, "check"); return answerOf(c.real()) }, nil},
		{"edit refuses a failed check and keeps the change", "edit", "ChecksPutChangesBack", "edit with a check that failed, having rewritten its file: ",
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				if ref != nil && ref.Code == "conflict.check_failed" {
					delete(c.args, "check")
					c.real()
				}
				return answerOf(m, ref)
			}, nil},
		{"patch's refusal leaves out what the check printed", "patch", "ChecksPutChangesBack", "the refusal does not carry what it printed",
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				if ref != nil && ref.Code == "conflict.check_failed" {
					ref.Now = "the change was put back"
				}
				return answerOf(m, ref)
			}, nil},
		{"change puts back what the check wrote elsewhere", "change", "ChecksPutChangesBack", "elsewhere.txt could not be read back",
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				if ref != nil && strings.Contains(c.command(), "elsewhere") {
					_ = os.Remove(filepath.Join(c.root, "conformance-scratch", "check-change-elsewhere.txt"))
				}
				return answerOf(m, ref)
			}, nil},
		{"write leaves its file as a failed check rewrote it", "write", "ChecksPutChangesBack", "holds \"by-the-check\\n\"",
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				if ref != nil && strings.Contains(c.command(), "by-the-check") {
					_ = os.WriteFile(filepath.Join(c.root, c.args["path"].(string)), []byte("by-the-check\n"), 0o644)
				}
				return answerOf(m, ref)
			}, nil},
		{"write lets a check run past its timeout", "write", "ChecksPutChangesBack", "write with a check past its timeout",
			func(c *intercepted) (any, error) {
				if check, _ := c.args["check"].(map[string]any); check != nil && check["timeout"] == float64(1) {
					delete(c.args, "check")
				}
				return answerOf(c.real())
			}, nil},
		{"edit does not say a check that passed", "edit", "ChecksPutChangesBack", "does not say what it came to (`check`)",
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				delete(m, "check")
				return answerOf(m, ref)
			}, nil},
		{"patch's passed check names no snapshot and says none", "patch", "ChecksPutChangesBack", "names no snapshot taken before it and does not say why none was",
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				if check, _ := m["check"].(map[string]any); check != nil {
					delete(check, "snapshot")
					delete(check, "no_snapshot")
				}
				return answerOf(m, ref)
			}, nil},
		{"write lands while another change's check runs", "write", "ChecksPutChangesBack", "a second change landed while the check ran",
			func(c *intercepted) (any, error) {
				if p, _ := c.args["path"].(string); strings.HasSuffix(p, "check-other.txt") {
					// past the lock and the queue, as a server that holds neither
					abs := filepath.Join(c.root, p)
					_ = os.WriteFile(abs, []byte("other\n"), 0o644)
					v := "absent"
					return map[string]any{"path": p, "version": v, "files": []any{}, "bytes": 6, "lines": 1, "executable": false}, nil
				}
				return answerOf(c.real())
			}, nil},
		{"write runs no check where the file holds the content", "write", "ChecksPutChangesBack", "a model would take it that a check passed that did not run",
			func(c *intercepted) (any, error) {
				p, _ := c.args["path"].(string)
				if b, err := os.ReadFile(filepath.Join(c.root, p)); err == nil && string(b) == c.args["content"] {
					delete(c.args, "check")
				}
				return answerOf(c.real())
			}, nil},
		{"a description names a tool that is not listed", "", "DescriptionsNameListedTools", "stat: the description names git_push, which this server does not list", nil,
			func(d tool.Def) tool.Def {
				if d.Name == "stat" {
					d.Description += " Then git_push it."
				}
				return d
			}},
	}
	for _, c := range cases {
		t.Run(c.lie, func(t *testing.T) {
			t.Parallel()
			f := snapFixture(t, engine.Snapshots{})
			srv := httptest.NewServer(mcp.Handler(broken(t, f.reg, f.sp.Root, c.tool, c.fn, c.describe), mcp.Options{Name: "workspace-test", Version: "0"}))
			defer srv.Close()
			report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: "conformance-scratch", ID: "test", Version: "test", Only: []string{c.check}})
			require.NoError(t, err)
			noneSkipped(t, report)
			var failed []string
			said := ""
			for _, ch := range report.Checks {
				if ch.Status == conformance.Failed {
					failed = append(failed, ch.Name)
					said += strings.Join(ch.Failures, "\n")
				}
			}
			assert.Equal(t, []string{c.check}, failed, said)
			assert.Contains(t, said, c.says)
		})
	}
}
