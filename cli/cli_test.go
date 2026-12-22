package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/cli"
	"github.com/loaapp/workspace/standin"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = cli.Main(context.Background(), args, &out, &errOut, cli.Deps{
		NewID: func() string { return "test" }, Version: "0.0.0", Commit: "abc", Date: "2026-11-12",
	})
	return code, out.String(), errOut.String()
}

func standIn(t *testing.T) string {
	t.Helper()
	s, err := standin.New(standin.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestConformancePassesAgainstTheStandIn(t *testing.T) {
	code, stdout, stderr := run(t, "conformance", "--endpoint", standIn(t))
	if code != cli.ExitOK || stderr != "" {
		t.Fatalf("exit %d, stderr %q\n%s", code, stderr, stdout)
	}
	want := "ok    ToolsAreDeclared\nok    DescriptionsNameListedTools\nok    BadInputIsRefused\nok    ResultsFitTheirSchema\nok    RefusalsAreAnswers\nok    ResultsAreBounded\nok    ChangesSayWhatIsKept\n" +
		"skip  FilesAreFound: the server does not list stat, list, glob, grep\n" +
		"skip  EditsAreExact: the server does not list edit\n" +
		"skip  PatchesLandWhole: the server does not list patch\n" +
		"skip  ChangesLandWhole: the server does not list change\n" +
		"skip  ChecksPutChangesBack: workspace reports checks false: a change that carries a check is refused, which ChangesSayWhatIsKept holds\n" +
		"skip  CommandsAreProcesses: the server does not list shell, process_list, process_output, process_wait, process_kill\n" +
		"skip  CommandsArePutBack: the server does not list shell, file_snapshots, restore_files\n" +
		"skip  ProcessesListenOnTheirOwnPorts: the server does not list shell, process_wait, process_list, process_kill\n" +
		"skip  GitReadsWithoutChanging: the server does not list git_status, git_diff, git_log\n" +
		"skip  CommitsAreMade: the server does not list shell, git_status, git_log, git_commit\n" +
		"skip  HiddenPathsAreNotCommitted: the server does not list shell, git_status, git_log, git_commit\n" +
		"skip  ResetsMoveTheBranch: the server does not list git_log, git_commit, git_reset\n" +
		"ok    SameCallSameResult\n" +
		"skip  SecretsAreRedacted: workspace reports no secret exposed to commands, and the run was given no test secret to look for\n" +
		"skip  CallerCredentialIsNotEchoed: the server does not list git_fetch, git_push\n" +
		"skip  CallerCredentialIsRefusedOnOtherTools: the server does not list git_fetch, git_push\n" +
		"skip  MissingCallerCredentialNeedsOne: the server does not list git_fetch, git_push\n" +
		"skip  ExpiredCallerCredentialIsUnavailable: the server does not list git_fetch, git_push\n" +
		"skip  CallEnvIsRedactedFromOutput: the server does not list shell\n" +
		"skip  CallEnvIsRefusedWhereItCannotBeTaken: the server does not list shell\n" +
		"ok    ListingIsWithinBudget\nok    ListIsStable\n10 passed, 0 failed, 19 skipped\ntools: read, standin_shell, workspace, write\n"
	listing := "listing: "
	if i := strings.Index(stdout, listing); i < 0 || !strings.HasPrefix(stdout, want) {
		t.Fatalf("stdout:\n%s", stdout)
	} else if line := stdout[i:]; !strings.Contains(line, " characters in 4 tools; the baseline's are ") || !strings.Contains(line, " of a budget of 36000; the others' are ") ||
		!strings.HasSuffix(line, ", with no bound given for them\n") {
		t.Errorf("the listing's line: %q", line)
	}
	// what a person is to judge is listed, and is no failure (rule 1.4a)
	if !strings.Contains(stdout, "\nresult fields no description names, for a person to judge (rule 1.4a; not a failure):\n  ") {
		t.Errorf("the fields no description names are not listed:\n%s", stdout)
	}
	if !strings.Contains(stdout, "\nalso not offered: receipts, checks\n") {
		t.Errorf("what the stand-in leaves out beside tools is not said:\n%s", stdout)
	}
}

// The tools that are not the contract's are held to the bound the run is
// given for them: the stand-in's own command runner is past a bound of 10
// characters, and a bound below nothing is a usage error.
func TestConformanceHoldsTheOthersToTheirBound(t *testing.T) {
	endpoint := standIn(t)
	code, stdout, _ := run(t, "conformance", "--endpoint", endpoint, "--check", "ListingIsWithinBudget", "--extension-budget", "10")
	if code != cli.ExitFailed || !strings.Contains(stdout, "the tools that are not the contract's (standin_shell) are listed in ") ||
		!strings.Contains(stdout, " of a bound of 10\n") {
		t.Errorf("exit %d:\n%s", code, stdout)
	}
	code, stdout, _ = run(t, "conformance", "--endpoint", endpoint, "--check", "ListingIsWithinBudget", "--extension-budget", "100000")
	if code != cli.ExitOK || !strings.Contains(stdout, " of a bound of 100000\n") {
		t.Errorf("exit %d:\n%s", code, stdout)
	}
	if code, _, stderr := run(t, "conformance", "--endpoint", endpoint, "--extension-budget", "-1"); code != cli.ExitUsage || !strings.Contains(stderr, "--extension-budget") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestConformanceAsJSON(t *testing.T) {
	code, stdout, _ := run(t, "conformance", "--endpoint", standIn(t), "--json", "--check", "ToolsAreDeclared")
	if code != cli.ExitOK {
		t.Fatalf("exit %d", code)
	}
	var report struct {
		Tools  []string
		Checks []struct {
			Name, Status string
			Failures     []string
		}
		Passed, Failed, Skipped int
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, stdout)
	}
	if report.Passed != 1 || len(report.Checks) != 1 || report.Checks[0].Status != "ok" || report.Checks[0].Failures == nil {
		t.Errorf("report = %+v", report)
	}
}

func TestConformanceFailsAServerThatBreaksARule(t *testing.T) {
	// A tool with no result schema and no hints.
	s := sdk.NewServer(&sdk.Implementation{Name: "bad", Version: "1"}, nil)
	s.AddTool(&sdk.Tool{Name: "ping", Description: "Answers pong.", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "pong"}}}, nil
		})
	srv := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{Stateless: true}))
	defer srv.Close()
	code, stdout, stderr := run(t, "conformance", "--endpoint", srv.URL)
	if code != cli.ExitFailed {
		t.Fatalf("exit %d\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL  ToolsAreDeclared (rules 1.5, 5.1)") || !strings.Contains(stdout, "ping: no result schema") || !strings.Contains(stdout, "ping: no hints") {
		t.Errorf("stdout:\n%s", stdout)
	}
	if !strings.Contains(stdout, "skip  ResultsFitTheirSchema: the server does not list read, write") {
		t.Errorf("a skip does not say why:\n%s", stdout)
	}
	if stderr != "error: conformance: 1 of 29 checks failed\n" {
		t.Errorf("stderr: %q", stderr)
	}
}

// A test secret is named with --secret and its value read from the file
// --secret-file names, never from the command line; the one without the
// other is a usage error, and the value is in nothing the run prints.
func TestConformanceTakesATestSecretFromAFile(t *testing.T) {
	const value = "fake-cli-secret-5be1"
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	endpoint := standIn(t)
	for _, args := range [][]string{{"--secret", "TEST_SECRET"}, {"--secret-file", file}} {
		code, _, stderr := run(t, append([]string{"conformance", "--endpoint", endpoint}, args...)...)
		if code != cli.ExitUsage || !strings.Contains(stderr, "--secret") {
			t.Errorf("%v: exit %d, stderr %q", args, code, stderr)
		}
	}
	if code, _, stderr := run(t, "conformance", "--endpoint", endpoint, "--secret", "S", "--secret-file", filepath.Join(t.TempDir(), "none")); code != cli.ExitUsage || !strings.Contains(stderr, "the test secret's file could not be read") {
		t.Errorf("a file that is not there: exit %d, stderr %q", code, stderr)
	}
	// the stand-in has no such secret, and the run says so
	for _, asJSON := range []bool{false, true} {
		args := []string{"conformance", "--endpoint", endpoint, "--check", "SecretsAreRedacted", "--secret", "TEST_SECRET", "--secret-file", file}
		if asJSON {
			args = append(args, "--json")
		}
		code, stdout, stderr := run(t, args...)
		if code != cli.ExitFailed || !strings.Contains(stdout, `the run was given the secret \"TEST_SECRET\"`) && !strings.Contains(stdout, `the run was given the secret "TEST_SECRET"`) {
			t.Errorf("exit %d:\n%s", code, stdout)
		}
		if strings.Contains(stdout+stderr, value) {
			t.Errorf("what the run printed holds the test secret")
		}
	}
}

func TestUsageErrorsExitTwoAndSayWhatToRun(t *testing.T) {
	for name, args := range map[string][]string{
		"no endpoint":        {"conformance"},
		"an unknown check":   {"conformance", "--endpoint", "http://127.0.0.1:1/", "--check", "Nope"},
		"an unknown flag":    {"conformance", "--bogus"},
		"an unknown command": {"bogus"},
		"a stray argument":   {"conformance", "extra", "--endpoint", "http://127.0.0.1:1/"},
	} {
		code, stdout, stderr := run(t, args...)
		if code != cli.ExitUsage || stdout != "" || !strings.HasPrefix(stderr, "error: ") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
	}
}

func TestAnEndpointThatDoesNotAnswerExitsSix(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	code, stdout, stderr := run(t, "conformance", "--endpoint", srv.URL)
	if code != cli.ExitUnavailable || stdout != "" || !strings.HasPrefix(stderr, "error: ") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestVersion(t *testing.T) {
	code, stdout, _ := run(t, "--version")
	if code != cli.ExitOK || !strings.Contains(stdout, "0.0.0 (commit abc, built 2026-11-12)") {
		t.Errorf("exit %d, %q", code, stdout)
	}
}

// The help of the top-level command is checked in, so a change to the surface
// is seen in review (the CLI standard, "Testing").
func TestHelpIsTheGoldenFile(t *testing.T) {
	for name, args := range map[string][]string{
		"help.golden":             {"help"},
		"help-conformance.golden": {"conformance", "--help"},
		"help-secret.golden":      {"secret", "--help"},
		"help-secret-set.golden":  {"secret", "set", "--help"},
		"help-secret-list.golden": {"secret", "list", "--help"},
		"help-secret-rm.golden":   {"secret", "rm", "--help"},
		"help-serve.golden":       {"serve", "--help"},
		"help-token-new.golden":   {"token", "new", "--help"},
	} {
		code, stdout, _ := run(t, args...)
		if code != cli.ExitOK {
			t.Fatalf("%s: exit %d", name, code)
		}
		path := "testdata/" + name
		if *update {
			if err := os.WriteFile(path, []byte(stdout), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if stdout != string(want) {
			t.Errorf("%s differs from the help now printed; run `go test ./cli -update` if the change is meant:\n%s", name, stdout)
		}
	}
}

// --calls is a JSON file of the arguments the server's own read-only tools
// are called with; a name the server does not list is a usage error.
func TestConformanceTakesCallsFromAFile(t *testing.T) {
	endpoint := standIn(t)
	dir := t.TempDir()
	write := func(name, body string) string {
		f := filepath.Join(dir, name)
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	for name, body := range map[string]string{"nope.json": `{"nope": [{}]}`, "shape.json": `{"nope": 3}`, "text.json": `not json`} {
		code, _, stderr := run(t, "conformance", "--endpoint", endpoint, "--calls", write(name, body))
		if code != cli.ExitUsage || !strings.Contains(stderr, "calls") {
			t.Errorf("%s: exit %d, stderr %q", name, code, stderr)
		}
	}
	if code, _, stderr := run(t, "conformance", "--endpoint", endpoint, "--calls", filepath.Join(dir, "none")); code != cli.ExitUsage || !strings.Contains(stderr, "the calls' file could not be read") {
		t.Errorf("a file that is not there: exit %d, stderr %q", code, stderr)
	}
	if code, _, stderr := run(t, "conformance", "--endpoint", endpoint, "--calls", write("empty.json", `{}`), "--check", "ToolsAreDeclared"); code != cli.ExitOK {
		t.Errorf("an empty object: exit %d, stderr %q", code, stderr)
	}
}
