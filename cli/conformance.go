package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/loaapp/workspace/conformance"
)

func newConformance(deps Deps) *cobra.Command {
	var (
		endpoint string
		only     []string
		asJSON   bool
		timeout  time.Duration
		token    string
		commit   bool
		others   int
		secret   string
		file     string
		calls    string
	)
	cmd := &cobra.Command{
		Use:   "conformance",
		Short: "Check an MCP server against the rules of workspace/1",
		Long: "Runs the conformance checker against an MCP server over streamable HTTP and\n" +
			"says, check by check, whether it keeps the mechanical rules of the Loa MCP\n" +
			"standard: every tool declared, a refusal that is an answer, results that fit\n" +
			"their schema and are bounded, and a list of tools that does not change and\n" +
			"does not cost a model more than its budget. A tool listed under one of the\n" +
			"contract's names is held to the contract's result schema, whatever schema it\n" +
			"publishes. Where the server says through workspace what a change keeps (a\n" +
			"receipt, a check), its changing tools are held to it, and what it does not\n" +
			"keep is reported as not offered.\n\n" +
			"It needs nothing but the endpoint. Where the server lists the tools read,\n" +
			"write and shell it works in a directory of its own under the server's root,\n" +
			"and removes it when the server has a shell (with patch and no shell, its\n" +
			"files and not its directories). A check that needs a tool the server does not\n" +
			"list is skipped, and a skip is not a pass.\n\n" +
			"Four checks hold rules that are not about files: results fit their schema,\n" +
			"a refusal is an answer, a result is bounded, the same call gives the same\n" +
			"result. They run on any server, beside the pass through the contract's tools:\n" +
			"the server's own tools that it hints read-only, and the contract does not\n" +
			"name, are called, and no other tool is ever called. A tool whose input\n" +
			"requires no argument is called with none; --calls gives the others theirs, a\n" +
			"JSON file of an object whose keys are tool names and whose values are lists\n" +
			"of argument objects, each call made once for each:\n" +
			"{\"lookup\": [{\"id\": \"a\"}, {\"id\": \"b\"}]}. A name in it that the server does not\n" +
			"list, or lists without the read-only hint, or that the contract names, is\n" +
			"refused before the run begins. The four are skipped only where neither pass\n" +
			"had a tool to call.\n\n" +
			"Then the scenarios of workspace/1, for the tools the server lists: files found,\n" +
			"edited and patched, commands as processes, git read without being changed.\n" +
			"One check commits, and so leaves two commits in the workspace's repository\n" +
			"(one adds a file of the run's, the next removes it): it runs only with\n" +
			"--commit.\n\n" +
			"The list of tools is measured as a client receives it. The contract's tools\n" +
			"are held to its budget; the others, an embedder's own, are summed apart and\n" +
			"held to the bound --extension-budget gives, which the embedder states. With\n" +
			"no bound given their size is reported and fails nothing.\n\n" +
			"Where workspace reports a secret exposed to commands, a command prints it and\n" +
			"the run holds that it comes back as its variable's name in brackets; the run\n" +
			"never learns the value. Given a test secret, --secret with the name workspace\n" +
			"reports it under and --secret-file with a file holding a made-up value the\n" +
			"owner put there for the run, it also looks for the value, and its common\n" +
			"encodings, where the contract says it never is. The report never holds it.\n\n" +
			"Where the server lists git_fetch and git_push, four checks hold a git credential\n" +
			"a caller supplies beside a call (its _meta, run.loa.workspace/credential), with\n" +
			"a token the run makes up: it is echoed nowhere, any other tool refuses the key,\n" +
			"a call with none is needs.credential, and one that has ended is\n" +
			"unavailable.credential. No remote knows the token, and none of the four pushes.\n\n" +
			"Where the server lists shell, two checks hold environment values a caller\n" +
			"supplies for one call (its _meta, run.loa.workspace/env), with a value the run\n" +
			"makes up: a command has it and prints it as [NAME], no answer carries it, any\n" +
			"other tool refuses the key, and a name such as PATH or LD_PRELOAD is refused. A\n" +
			"server that takes none is skipped, saying so.\n\n" +
			"The checks: " + strings.Join(conformance.CheckNames(), ", ") + ".\n\n" +
			"A server whose workspace is not placed yet answers 503 and lists no tools\n" +
			"(docs/workspace-1.md §3.1). The checker says so, and does not call it a\n" +
			"failure or an endpoint that is wrong: wait until the server's status says\n" +
			"ready, then run it again.\n\n" +
			"Exit codes: 0 no check failed, 1 a check failed, 2 usage, 6 the server could\n" +
			"not be reached, 7 the server is up and its workspace is not ready.",
		Example: "  workspace conformance --endpoint http://127.0.0.1:7443/mcp\n" +
			"  workspace conformance --endpoint http://127.0.0.1:7443/ --token-file ~/.workspace-token\n" +
			"  workspace conformance --endpoint http://127.0.0.1:7443/mcp --check RefusalsAreAnswers --json\n" +
			"  workspace conformance --endpoint https://tools.example/mcp --token-file ~/.token --calls calls.json",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if endpoint == "" {
				return usagef("no endpoint; pass --endpoint <url>, and see `workspace conformance --help`")
			}
			if others < 0 {
				return usagef("--extension-budget is %d; it is a number of characters, at least 1, or 0 for no bound", others)
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			id := deps.NewID()
			opts := conformance.Options{
				Endpoint: endpoint,
				Scratch:  ".conformance-" + id,
				ID:       id,
				Only:     only,
				Version:  deps.Version,
				Commit:   commit,

				ExtensionBudget: others,
			}
			if (secret == "") != (file == "") {
				return usagef("a test secret needs both --secret, the name workspace reports it under, and --secret-file, the file that holds its value")
			}
			if file != "" {
				// the value is read from a file, never a flag's value, which
				// every process on the machine could read
				raw, err := os.ReadFile(file)
				if err != nil {
					return usagef("the test secret's file could not be read: %v", err)
				}
				opts.Secret = &conformance.TestSecret{Name: secret, Value: strings.TrimRight(string(raw), "\r\n")}
			}
			if calls != "" {
				raw, err := os.ReadFile(calls)
				if err != nil {
					return usagef("the calls' file could not be read: %v", err)
				}
				if err := json.Unmarshal(raw, &opts.Calls); err != nil {
					return usagef("the calls' file is not a JSON object of tool names and lists of argument objects: %v", err)
				}
			}
			if token != "" {
				// the token is read from a file, never a flag's value, which
				// every process on the machine could read
				raw, err := os.ReadFile(token)
				if err != nil {
					return usagef("the token's file could not be read: %v", err)
				}
				opts.HTTPClient = &http.Client{Transport: bearer{token: strings.TrimSpace(string(raw)), next: http.DefaultTransport}}
			}
			report, err := conformance.Run(ctx, opts)
			switch {
			case errors.Is(err, conformance.ErrUnknownCheck), errors.Is(err, conformance.ErrBadSecret), errors.Is(err, conformance.ErrBadCalls):
				return usagef("%v", err)
			case errors.Is(err, conformance.ErrNotReady):
				return &exitError{code: ExitNotReady, msg: err.Error()}
			case errors.Is(err, conformance.ErrUnreachable):
				return &exitError{code: ExitUnavailable, msg: err.Error()}
			case errors.Is(err, context.DeadlineExceeded):
				return &exitError{code: ExitUnavailable, msg: fmt.Sprintf("the run did not end within %s; pass --timeout for longer", timeout)}
			case err != nil:
				return err
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				if err := enc.Encode(report); err != nil {
					return err
				}
			} else {
				printReport(cmd.OutOrStdout(), report)
			}
			if report.Failed > 0 {
				return &exitError{code: ExitFailed, msg: fmt.Sprintf("conformance: %d of %d checks failed", report.Failed, len(report.Checks))}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&endpoint, "endpoint", "", "the server's streamable HTTP endpoint")
	cmd.Flags().StringArrayVar(&only, "check", nil, "run only this check (repeatable)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the report as one JSON document")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "how long the whole run may take")
	cmd.Flags().StringVar(&token, "token-file", "", "a file holding the bearer token the server asks for")
	cmd.Flags().BoolVar(&commit, "commit", false, "let the run leave two commits in the workspace's repository, to check git_commit")
	cmd.Flags().StringVar(&secret, "secret", "", "the name workspace reports a test secret under, whose value --secret-file holds")
	cmd.Flags().StringVar(&file, "secret-file", "", "a file holding a made-up value of at least 4 characters, put in the workspace for the run")
	cmd.Flags().StringVar(&calls, "calls", "", "a JSON file of tool name to a list of argument objects: what the server's own read-only tools are called with")
	cmd.Flags().IntVar(&others, "extension-budget", 0, "the most characters the tools that are not the contract's may be listed in (0: no bound)")
	return cmd
}

// bearer sends a token with every request.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func printReport(w io.Writer, r *conformance.Report) {
	for _, c := range r.Checks {
		switch c.Status {
		case conformance.Passed:
			fmt.Fprintf(w, "ok    %s\n", c.Name)
		case conformance.Skipped:
			fmt.Fprintf(w, "skip  %s: %s\n", c.Name, c.Reason)
		default:
			fmt.Fprintf(w, "FAIL  %s (rules %s): %s\n", c.Name, c.Rules, c.About)
			for _, f := range c.Failures {
				fmt.Fprintf(w, "        %s\n", f)
			}
		}
	}
	fmt.Fprintf(w, "%d passed, %d failed, %d skipped\n", r.Passed, r.Failed, r.Skipped)
	fmt.Fprintf(w, "tools: %s\n", strings.Join(r.Tools, ", "))
	if len(r.NotOffered) > 0 {
		fmt.Fprintf(w, "not offered, of workspace/1's %d: %s\n", len(r.Tools)+len(r.NotOffered)-extras(r), strings.Join(r.NotOffered, ", "))
	}
	if len(r.Without) > 0 {
		fmt.Fprintf(w, "also not offered: %s\n", strings.Join(r.Without, ", "))
	}
	if len(r.Unnamed) > 0 {
		fmt.Fprintln(w, "result fields no description names, for a person to judge (rule 1.4a; not a failure):")
		for _, u := range r.Unnamed {
			fmt.Fprintf(w, "  %s: %s\n", u.Tool, strings.Join(u.Fields, ", "))
		}
	}
	if r.Left != "" {
		fmt.Fprintf(w, "left behind: %s\n", r.Left)
	}
	fmt.Fprintf(w, "listing: %d characters in %d tools; the baseline's are %d of a budget of %d; the others' are %d",
		r.Listing.Characters, len(r.Listing.Tools), r.Listing.BaselineCharacters, r.Listing.Budget, r.Listing.ExtensionCharacters)
	if r.Listing.AddedCharacters > 0 {
		var added []string
		for _, t := range r.Listing.Tools {
			if t.Added > 0 {
				added = append(added, fmt.Sprintf("%s %d (%s)", t.Name, t.Added, strings.Join(t.AddedArguments, ", ")))
			}
		}
		fmt.Fprintf(w, ", %d of them added to the contract's tools (%s)", r.Listing.AddedCharacters, strings.Join(added, "; "))
	}
	if r.Listing.ExtensionBudget > 0 {
		fmt.Fprintf(w, " of a bound of %d\n", r.Listing.ExtensionBudget)
	} else {
		fmt.Fprintln(w, ", with no bound given for them")
	}
}

// extras counts the tools a server lists that are not the contract's.
func extras(r *conformance.Report) int {
	n := 0
	for _, t := range r.Listing.Tools {
		if !t.Baseline {
			n++
		}
	}
	return n
}
