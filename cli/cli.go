// Package cli is the command tree of the `workspace` binary, by the Loa CLI
// standard (the CLI standard): the result on stdout and nothing else,
// one `error:` line on stderr, and an exit code that says what happened.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"
)

// The exit codes of the CLI standard that this binary uses.
const (
	ExitOK          = 0
	ExitFailed      = 1
	ExitUsage       = 2
	ExitUnavailable = 6
	// ExitNotReady is a server that answers and says its workspace is not
	// placed yet: not a failed run, and not an endpoint that is wrong.
	ExitNotReady  = 7
	ExitCancelled = 130
)

// Deps is what main hands in: randomness and the build's stamp are not made in
// this package.
type Deps struct {
	// NewID returns a short random id, for names a run must have to itself.
	NewID func() string
	// Version, Commit and Date are stamped at build.
	Version, Commit, Date string
	// Clock is the clock, and Random fills its argument with randomness: a
	// daemon's and a token's, made in main.
	Clock  interface{ Now() time.Time }
	Random func([]byte) error
	// Helper is the argv that runs this binary as the confinement's helper,
	// and GOOS the machine's OS.
	Helper []string
	GOOS   string
	// Stdin is what `--from-file -` reads; nil is the process's own.
	Stdin io.Reader
}

// exitError carries an exit code with the line to print.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func usagef(format string, args ...any) error {
	return &exitError{code: ExitUsage, msg: fmt.Sprintf(format, args...)}
}

// Main runs the command line and returns the exit code.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer, deps Deps) int {
	root := newRoot(deps)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if deps.Stdin != nil {
		root.SetIn(deps.Stdin)
	}
	err := root.ExecuteContext(ctx)
	if err == nil {
		return ExitOK
	}
	var exit *exitError
	switch {
	case errors.As(err, &exit):
		if exit.msg != "" {
			fmt.Fprintln(stderr, "error: "+exit.msg)
		}
		return exit.code
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(stderr, "error: cancelled")
		return ExitCancelled
	default:
		// What cobra itself refuses: an unknown flag, a missing argument.
		fmt.Fprintf(stderr, "error: %v; run `workspace help` for the commands\n", err)
		return ExitUsage
	}
}

func newRoot(deps Deps) *cobra.Command {
	root := &cobra.Command{
		Use:   "workspace",
		Short: "Loa Workspace: a place for an agent to work on code without living there",
		Long: "Loa Workspace: a place for an agent to work on code without living there.\n\n" +
			"`workspace serve` serves one workspace on a machine its owner controls, to\n" +
			"the sessions that hold its token. `workspace secret set` sets the git token it\n" +
			"uses, from a file. `workspace conformance` says whether an MCP\n" +
			"server keeps the rules of workspace/1.",
		Version:       fmt.Sprintf("%s (commit %s, built %s)", deps.Version, deps.Commit, deps.Date),
		SilenceUsage:  true,
		SilenceErrors: true,
		// An unknown subcommand is a usage error, not help and exit 0.
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usagef("unknown command %q; run `workspace help` for the commands", args[0])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.AddCommand(newConformance(deps), newSecret(deps), newServe(deps), newToken(deps))
	return root
}
