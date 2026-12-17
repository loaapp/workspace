package cli

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/loaapp/workspace/daemon"
)

type idGen func() string

func (f idGen) NewID() string { return f() }

func newServe(deps Deps) *cobra.Command {
	var config string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve one workspace over MCP to the sessions that hold its token",
		Long: "Serves the workspace the configuration names: one directory holding one git\n" +
			"repository, reached over MCP (workspace/1) by callers that present its token.\n\n" +
			"It listens on a loopback address, or on a Unix socket in a directory of its\n" +
			"own, and is reached through a tunnel, such as\n" +
			"`ssh -L 7443:127.0.0.1:7443 <machine>` or\n" +
			"`ssh -L 7443:/run/workspace/mcp.sock <machine>`. Every request must carry the token\n" +
			"that `workspace token new` printed (Authorization: Bearer <token>); the\n" +
			"daemon keeps only the token's hash.\n\n" +
			"With `setup: first_call` the directory is empty and the daemon serves only its\n" +
			"control routes until the embedder that holds the token places the workspace\n" +
			"with PUT /control/setup; GET /control/status says when it is ready. Its MCP\n" +
			"route answers 503 and lists no tools until then.\n\n" +
			"The confinement the configuration asks for is probed at the start. If the\n" +
			"machine cannot give it, the daemon does not start. It runs until it is\n" +
			"interrupted, then stops taking calls, lets the calls in flight answer, and\n" +
			"ends the workspace's processes. Its log is on stderr: one line for each call,\n" +
			"with the tool and the refusal's code, never an argument or a header.\n\n" +
			"Exit codes: 0 it was stopped, 1 it could not start or failed, 2 usage or a\n" +
			"configuration that is not valid, 6 the address could not be listened on.",
		Example: "  workspace token new --config /etc/workspace/workspace.yaml\n" +
			"  workspace serve --config /etc/workspace/workspace.yaml",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(config)
			if err != nil {
				return err
			}
			log := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))
			d, err := daemon.New(cmd.Context(), cfg, daemon.Deps{
				Clock: deps.Clock, IDs: idGen(deps.NewID), Helper: deps.Helper, GOOS: deps.GOOS, Logger: log, Version: deps.Version,
			})
			if err != nil {
				return &exitError{code: ExitFailed, msg: err.Error()}
			}
			ln, err := cfg.Listener()
			if err != nil {
				d.Close(cmd.Context())
				return &exitError{code: ExitUnavailable, msg: fmt.Sprintf("the daemon could not listen on %s: %v", cfg.Listen, err)}
			}
			if err := d.Serve(cmd.Context(), ln); err != nil {
				return &exitError{code: ExitFailed, msg: err.Error()}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&config, "config", "", "the daemon's configuration file")
	return cmd
}

// loadConfig reads the configuration a command names, as a usage error
// when it names none or the file is not valid.
func loadConfig(path string) (daemon.Config, error) {
	if path == "" {
		return daemon.Config{}, usagef("no configuration; pass --config <file>")
	}
	cfg, err := daemon.LoadConfig(path)
	if err != nil {
		return daemon.Config{}, usagef("%s: %v", path, err)
	}
	return cfg, nil
}

func newToken(deps Deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Make the token that callers of a workspace present",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usagef("unknown command %q; run `workspace token --help`", args[0])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	var config string
	create := &cobra.Command{
		Use:   "new",
		Short: "Make a new token for the workspace, and print it once",
		Long: "Makes a new token for the workspace the configuration names and prints it,\n" +
			"alone, on stdout. This is the only time the token is shown: the daemon keeps\n" +
			"its hash under its data directory and nothing else, so a token that is lost\n" +
			"is replaced by making another. A new token takes the place of the one before,\n" +
			"which stops working when the daemon next starts. A running daemon keeps the token\n" +
			"it started with until it restarts. Where the workspace was placed by its first\n" +
			"call, the new hash is put in the daemon's record of the setup too, and the\n" +
			"daemon's own later writes of it keep it; if the record cannot be read, nothing\n" +
			"is changed and no token is made.\n\n" +
			"Run it as the daemon's user. Give the token to the sessions that may call the\n" +
			"workspace, and keep it out of the workspace itself.",
		Example: "  workspace token new --config /etc/workspace/workspace.yaml",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(config)
			if err != nil {
				return err
			}
			if deps.Random == nil {
				return errors.New("no source of randomness")
			}
			token, err := daemon.NewToken(cfg.Data, deps.Random)
			if err != nil {
				return &exitError{code: ExitFailed, msg: err.Error()}
			}
			fmt.Fprintln(cmd.OutOrStdout(), token)
			return nil
		},
	}
	create.Flags().StringVar(&config, "config", "", "the daemon's configuration file")
	cmd.AddCommand(create)
	return cmd
}
