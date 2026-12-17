// Package standin is a small MCP server of four tools: read a file, write a
// file, say what this workspace is, and run a command. It is not the
// workspace engine. It exists to prove the conformance checker, and to let an
// embedder build against the engine's face: constructed from a configuration,
// handing back an http.Handler, with no listener, no flags, no globals and no
// check of the caller (docs/embedders.md).
//
// What it leaves out, on purpose: confinement of commands, processes that
// outlive a call, snapshots, the change set, events, and any state on disk
// beside the files under its root. A tool it lists under one of the names of
// workspace/1 is the contract's (docs/workspace-1.md): `read`, `write` and
// `workspace` have the contract's definitions, `read` answers in its text
// form, `write` in the form of a server without the change set (§10a), and
// `workspace` says what is left out. Its command runner is not the contract's
// `shell`, which has processes, so it has a name of its own, standin_shell.
package standin

import (
	"errors"
	"net/http"
	"sort"
	"time"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
)

// Config is what a stand-in is constructed from.
type Config struct {
	// Root is the directory the tools work under. It must exist.
	Root string
	// KeepAlive is passed to the MCP binding; zero means mcp.DefaultKeepAlive,
	// negative turns it off.
	KeepAlive time.Duration
	// Tools are added beside the four: the first shape of the seam by which an
	// embedder lists tools of its own in the same server.
	Tools []tool.Tool
}

// Server is one stand-in.
type Server struct {
	reg  *tool.Registry
	opts mcp.Options
}

// Version is what the stand-in reports of itself to a client.
const Version = "0.1.0"

// New constructs a stand-in. It fails when the root is not a directory, or when
// an added tool's definition is bad or takes one of the four names.
func New(cfg Config) (*Server, error) {
	root, err := resolveRoot(cfg.Root)
	if err != nil {
		return nil, err
	}
	reg := tool.NewRegistry()
	fs := &files{root: root}
	names := []string{contract.ToolRead, shellName, contract.ToolWorkspace, contract.ToolWrite}
	for _, t := range cfg.Tools {
		names = append(names, t.Def.Name)
	}
	sort.Strings(names)
	for _, t := range []tool.Tool{fs.readTool(), fs.writeTool(), shellTool(root), workspaceTool(root, names)} {
		if err := reg.Add(t); err != nil {
			return nil, err
		}
	}
	for _, t := range cfg.Tools {
		if err := reg.Add(t); err != nil {
			return nil, errors.Join(errors.New("an added tool was refused"), err)
		}
	}
	keep := cfg.KeepAlive
	switch {
	case keep == 0:
		keep = mcp.DefaultKeepAlive
	case keep < 0:
		keep = 0
	}
	return &Server{reg: reg, opts: mcp.Options{Name: "workspace-standin", Version: Version, KeepAlive: keep}}, nil
}

// Handler returns the stand-in's MCP server over streamable HTTP.
func (s *Server) Handler() http.Handler { return mcp.Handler(s.reg, s.opts) }

// Defs returns the definitions of every tool the server lists, the added ones
// included, sorted by name: the list an embedder generates its own forms from.
func (s *Server) Defs() []tool.Def { return s.reg.Defs() }

// Registry returns the tools for a caller in process, which meets the same
// checks and the same refusals as a caller over MCP.
func (s *Server) Registry() *tool.Registry { return s.reg }
