package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/loaapp/workspace/daemon"
)

// The exit codes of the CLI standard that the secret commands add.
const (
	ExitDenied   = 3
	ExitNotFound = 4
)

func newSecret(deps Deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secret",
		Short: "Set, list and remove the secrets the daemon keeps, such as its git token",
		Long: "The daemon's secrets are values only the daemon reads. The configuration's\n" +
			"secrets.source says where they are kept: `keychain`, the macOS login keychain\n" +
			"(service run.loa.workspace, the default on a Mac), or `file`, a file each in\n" +
			"the directory secrets.dir names. A secret is named by lowercase letters,\n" +
			"digits and `-`. The configuration names the secret that holds the git token\n" +
			"with `git.credential: <name>`. A value is never taken as an argument: it comes\n" +
			"from a file or from standard input, and no command prints it.\n\n" +
			"Run these as the daemon's user. The daemon learns at its start whether a secret\n" +
			"is set, so a first one needs a restart; it reads the value at each operation.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usagef("unknown command %q; run `workspace secret --help`", args[0])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newSecretSet(deps), newSecretList(), newSecretRm())
	return cmd
}

// openSecretSource opens the source of a configuration; a test replaces it
// (export_test.go).
var openSecretSource = daemon.OpenSecrets

// openSecrets is the source the configuration names.
func openSecrets(config string) (daemon.SecretSource, daemon.Config, error) {
	cfg, err := loadConfig(config)
	if err != nil {
		return nil, cfg, err
	}
	src, err := openSecretSource(cfg)
	if err != nil {
		return nil, cfg, usagef("%s: %v", config, err)
	}
	return src, cfg, nil
}

// secretFailed is an error of the secret source as an exit.
func secretFailed(err error, next string) error {
	code := ExitFailed
	switch {
	case errors.Is(err, daemon.ErrSecretName), errors.Is(err, daemon.ErrSecretValue):
		code = ExitUsage
	case errors.Is(err, daemon.ErrSecretNotSet):
		code = ExitNotFound
	case errors.Is(err, fs.ErrPermission), errors.Is(err, daemon.ErrKeychainUnavailable):
		code = ExitDenied
	}
	msg := err.Error()
	if next != "" {
		msg += ". " + next
	}
	return &exitError{code: code, msg: msg}
}

func writeJSON(w io.Writer, v any) error {
	return json.NewEncoder(w).Encode(v)
}

func newSecretSet(deps Deps) *cobra.Command {
	var config, from string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Set a secret from a file, or from standard input with `-`",
		Long: "Sets the secret <name> to the value in the file, which is one line: a token, or\n" +
			"user:token. `--from-file -` reads standard input. A trailing newline is\n" +
			"taken off. An empty value, one of several lines, one over 4 KiB and a private\n" +
			"key are refused. A secret that is set is replaced.\n\n" +
			"The value is never an argument and is never printed. With the file source the\n" +
			"secrets directory is made, mode 0700, if it is not there, and the secret is\n" +
			"written to a file of its own, mode 0600, which replaces the old one whole.\n" +
			"With the keychain source it is a generic password in the login keychain,\n" +
			"service run.loa.workspace, account <name>.\n\n" +
			"The daemon learns at its start whether a secret is set: git_push is listed\n" +
			"only from a start that found it. So a first secret needs a restart of the\n" +
			"daemon, and one that replaces another does not: the daemon reads the value\n" +
			"again at each operation.\n\n" +
			"Exit codes: 0 it is set, 1 it could not be written, 2 usage, a configuration\n" +
			"that is not valid, a name or a value that is refused, 3 not permitted or the\n" +
			"keychain locked.",
		Example: "  workspace secret set git --from-file ~/git-token --config /etc/workspace/workspace.yaml\n" +
			"  pbpaste | workspace secret set git --from-file - --config /etc/workspace/workspace.yaml",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if from == "" {
				return usagef("no value; pass --from-file <path>, or `--from-file -` for standard input. A value is never an argument")
			}
			if err := daemon.ValidSecretName(name); err != nil {
				return usagef("%v", err)
			}
			src, cfg, err := openSecrets(config)
			if err != nil {
				return err
			}
			raw, err := readValue(cmd, from)
			if err != nil {
				return err
			}
			value, err := daemon.ParseSecretValue(raw)
			if err != nil {
				return secretFailed(fmt.Errorf("%s: %w", from, err), "Give the value on one line")
			}
			names, err := src.List()
			if err != nil {
				return secretFailed(err, "")
			}
			replaced := slices.Contains(names, name)
			if err := src.Set(name, value); err != nil {
				return secretFailed(err, "")
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeJSON(out, map[string]any{"set": name, "replaced": replaced})
			}
			where := ""
			if cfg.Secrets.Source == daemon.SourceKeychain {
				where = " in the login keychain under service " + daemon.KeychainService
			}
			if replaced {
				fmt.Fprintf(out, "secret %s is replaced%s. The daemon reads the new value at its next operation; no restart is needed\n", name, where)
				return nil
			}
			fmt.Fprintf(out, "secret %s is set%s. The daemon finds it at its next start: %s\n", name, where, restartHint(deps.GOOS))
			return nil
		},
	}
	cmd.Flags().StringVar(&config, "config", "", "the daemon's configuration file")
	cmd.Flags().StringVar(&from, "from-file", "", "the file that holds the value, or - for standard input")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

// readValue reads the value's source, at most a little over what a secret
// may hold.
func readValue(cmd *cobra.Command, from string) ([]byte, error) {
	var r io.Reader
	if from == "-" {
		r = cmd.InOrStdin()
	} else {
		f, err := os.Open(from)
		if err != nil {
			return nil, &exitError{code: ExitUsage, msg: fmt.Sprintf("%s cannot be read (%v). Name a file that holds the value", from, errCause(err))}
		}
		defer f.Close()
		r = f
	}
	raw, err := io.ReadAll(io.LimitReader(r, daemon.MaxSecretBytes+3))
	if err != nil {
		return nil, &exitError{code: ExitFailed, msg: fmt.Sprintf("%s cannot be read (%v)", from, errCause(err))}
	}
	return raw, nil
}

func errCause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

func restartHint(goos string) string {
	if goos == "linux" {
		return "`systemctl restart workspace`"
	}
	return "restart the daemon"
}

func newSecretList() *cobra.Command {
	var config string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the names of the secrets that are set",
		Long: "Lists the names of the secrets that are set, one to a line, sorted. It reads\n" +
			"no value. With --json the document is {\"secrets\": [...]}, empty when none is\n" +
			"set.",
		Example: "  workspace secret list --config /etc/workspace/workspace.yaml",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			src, _, err := openSecrets(config)
			if err != nil {
				return err
			}
			names, err := src.List()
			if err != nil {
				return secretFailed(err, "")
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeJSON(out, map[string][]string{"secrets": names})
			}
			for _, n := range names {
				fmt.Fprintln(out, n)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&config, "config", "", "the daemon's configuration file")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the names as JSON")
	return cmd
}

func newSecretRm() *cobra.Command {
	var config string
	var asJSON, yes bool
	cmd := &cobra.Command{
		Use:   "rm <name>",
		Short: "Remove a secret",
		Long: "Removes the secret <name>. It cannot be undone, so it takes --yes. A daemon\n" +
			"whose git.credential names the secret then starts without a credential: no\n" +
			"git_push is listed, until the secret is set again.\n\n" +
			"Exit codes: 0 it is removed, 2 usage or no --yes, 4 it was not set.",
		Example: "  workspace secret rm git --yes --config /etc/workspace/workspace.yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := daemon.ValidSecretName(name); err != nil {
				return usagef("%v", err)
			}
			if !yes {
				return usagef("this would remove the secret %s, which cannot be undone; pass --yes to remove it", name)
			}
			src, _, err := openSecrets(config)
			if err != nil {
				return err
			}
			if err := src.Remove(name); err != nil {
				return secretFailed(err, "")
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeJSON(out, map[string]string{"removed": name})
			}
			fmt.Fprintf(out, "removed %s\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&config, "config", "", "the daemon's configuration file")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm the removal")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}
