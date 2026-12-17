package standin

import (
	"context"
	"encoding/json"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// workspaceTool is the contract's `workspace` for the stand-in: the root, the
// tools it lists, and what it does not keep. A command run by standin_shell is
// not confined and reaches whatever the machine it runs on reaches. The
// stand-in lists no `shell`, so it says nothing of dropped output.
func workspaceTool(root string, names []string) tool.Tool {
	def := contract.Workspace()
	def.Description = "Says what this workspace is: its root, the tools this server lists (`tools`), and the limits a call is held to. " +
		"This is a stand-in and not the workspace engine: it has no repository and no secrets, a command is not confined and reaches whatever this machine reaches, " +
		"a change keeps no receipt and carries no check (`receipts` and `checks` are false). It lists none of the contract's command tools: its own standin_shell runs a command and waits for it. Takes no arguments."
	return tool.Tool{Def: def, Handler: func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{
			"contract":       contract.Name,
			"root":           root,
			"repositories":   []any{},
			"secrets":        []any{},
			"confinement":    map[string]any{"strategy": "none", "network": true, "outside": contract.OutsideAny, "hosts": []any{}},
			"file_snapshots": map[string]any{"on": false},
			"receipts":       false,
			"checks":         false,
			"drops_output":   false,
			"tools":          names,
			"limits":         map[string]any{"text_bytes": maxTextBytes, "read_lines": maxReadLines, "read_bytes": maxTextBytes, "line_chars": maxLineChars},
		}, nil
	}}
}
