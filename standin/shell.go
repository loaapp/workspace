package standin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// shellName is the stand-in's command runner's name. It is not the
// contract's `shell`, which has processes, snapshots and a text form: a tool
// listed under the contract's name is held to the contract.
const shellName = "standin_shell"

// The bounds of standin_shell, stated in its description.
const (
	maxOutputBytes    = 30_000
	defaultTimeoutSec = 120
	maxTimeoutSec     = 600
)

type shellArgs struct {
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type shellResult struct {
	Exit        int    `json:"exit"`
	TimedOut    bool   `json:"timed_out"`
	OutputBytes int    `json:"output_bytes"`
	Cut         bool   `json:"cut"`
	CutBytes    int    `json:"cut_bytes,omitempty"`
	Output      string `json:"output"`
}

func shellTool(root string) tool.Tool {
	return tool.Tool{
		Def: tool.Def{
			Name: shellName,
			Description: fmt.Sprintf("The stand-in's own command runner, not workspace/1's tool of processes: it runs one command under `sh -c` in the workspace's root and waits for it, and starts no process that outlives the call. "+
				"Each call is on its own: a `cd` or an exported variable does not carry to the next call. Not interactive. "+
				"This stand-in does not confine the command and keeps no snapshot: what a command changes cannot be put back here. "+
				"The command is killed after `timeout` seconds (default %d, ceiling %d). "+
				"Returns the exit code and the output, standard output and error together; past %d bytes the middle is left out, `cut` is true and `cut_bytes` says how much.",
				defaultTimeoutSec, maxTimeoutSec, maxOutputBytes),
			Input: object(props{
				"command": str("The command line, as `sh -c` takes it."),
				"timeout": integer(fmt.Sprintf("Seconds before the command is killed. Default %d, ceiling %d.", defaultTimeoutSec, maxTimeoutSec), 1),
			}, "command"),
			Output: object(props{
				"exit":         integer("The command's exit code; -1 when it was killed.", -1),
				"timed_out":    boolean("True when the command was killed at its timeout."),
				"output_bytes": integer("How many bytes the command printed in all.", 0),
				"cut":          boolean("True when the middle of the output was left out."),
				"cut_bytes":    integer("How many bytes were left out, when cut.", 0),
				"output":       str("The output, or its head and tail."),
			}, "exit", "timed_out", "output_bytes", "cut", "output"),
			Hints: tool.Hints{Destructive: true, OpenWorld: true},
		},
		Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
			var a shellArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			return runShell(ctx, root, a)
		},
	}
}

func runShell(ctx context.Context, root string, a shellArgs) (*shellResult, error) {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = defaultTimeoutSec
	}
	if timeout > maxTimeoutSec {
		return nil, &tool.Refusal{
			Code:    contract.CodeParams,
			Reason:  fmt.Sprintf("a timeout of %d seconds is past the ceiling of %d", timeout, maxTimeoutSec),
			Now:     "nothing ran",
			Next:    fmt.Sprintf("call standin_shell with a timeout of at most %d", maxTimeoutSec),
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": "timeout"},
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", a.Command)
	cmd.Dir = root
	// Nothing of the server's own environment reaches the command.
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + root, "LANG=C.UTF-8", "PAGER=cat", "NO_COLOR=1", "CI=1"}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	// Give a killed command's children a moment to let go of the output pipe.
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	res := &shellResult{OutputBytes: out.Len()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Exit, res.TimedOut = -1, true
	case errors.As(err, &exitErr):
		res.Exit = exitErr.ExitCode()
	default:
		return nil, &tool.Refusal{
			Code:   contract.CodeNoShell,
			Reason: "the command could not be started",
			Now:    "nothing ran",
			Next:   "check that sh is installed where the stand-in runs",
			Retry:  tool.RetryNo,
		}
	}
	res.Output, res.CutBytes = headAndTail(out.Bytes(), maxOutputBytes)
	res.Cut = res.CutBytes > 0
	return res, nil
}

// headAndTail keeps the first and the last half of the bound and says how many
// bytes between were left out. It cuts on bytes, then drops a rune it split.
func headAndTail(b []byte, bound int) (string, int) {
	if len(b) <= bound {
		return string(bytes.ToValidUTF8(b, nil)), 0
	}
	half := bound / 2
	head, tail := b[:half], b[len(b)-half:]
	cut := len(b) - 2*half
	return string(bytes.ToValidUTF8(head, nil)) +
		fmt.Sprintf("\n…[%d bytes left out]…\n", cut) +
		string(bytes.ToValidUTF8(tail, nil)), cut
}
