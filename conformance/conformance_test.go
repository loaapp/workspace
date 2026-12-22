package conformance_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/contract"
	enginefiles "github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/standin"
	"github.com/loaapp/workspace/tool"
)

func runAgainst(t *testing.T, h http.Handler, only ...string) *conformance.Report {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	report, err := conformance.Run(context.Background(), conformance.Options{
		Endpoint: srv.URL, Scratch: ".conformance-test", ID: "test", Only: only, Version: "test",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return report
}

func describe(r *conformance.Report) string {
	var b strings.Builder
	for _, c := range r.Checks {
		fmt.Fprintf(&b, "%s %s %s\n", c.Status, c.Name, c.Reason)
		for _, f := range c.Failures {
			fmt.Fprintf(&b, "    %s\n", f)
		}
	}
	return b.String()
}

func TestTheStandInPassesEveryCheck(t *testing.T) {
	root := t.TempDir()
	s, err := standin.New(standin.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	report := runAgainst(t, s.Handler())
	// The stand-in lists four tools, three of them the contract's. The
	// scenarios of the tools it does not list are skipped, each saying which
	// tool is missing, and none is counted as passed. Its command runner is
	// not the contract's shell: no scenario runs a command through it.
	skipped := map[string]string{}
	for _, c := range report.Checks {
		if c.Status == conformance.Skipped {
			skipped[c.Name] = c.Reason
		}
	}
	for _, name := range []string{"FilesAreFound", "EditsAreExact", "PatchesLandWhole", "ChangesLandWhole", "CommandsAreProcesses", "CommandsArePutBack", "ProcessesListenOnTheirOwnPorts", "GitReadsWithoutChanging", "CommitsAreMade"} {
		if !strings.HasPrefix(skipped[name], "the server does not list ") {
			t.Errorf("%s: want a skip that names the missing tools, got %q", name, skipped[name])
		}
	}
	// it has no secret, and the run was given none to look for
	if got := skipped["SecretsAreRedacted"]; got != "workspace reports no secret exposed to commands, and the run was given no test secret to look for" {
		t.Errorf("SecretsAreRedacted: want a skip that says there is no secret, got %q", got)
	}
	// the four cases of a credential on a call need the two gated git tools,
	// which it does not list: each is skipped, and says which are missing
	for _, name := range []string{"CallerCredentialIsNotEchoed", "CallerCredentialIsRefusedOnOtherTools", "MissingCallerCredentialNeedsOne", "ExpiredCallerCredentialIsUnavailable"} {
		if skipped[name] != "the server does not list git_fetch, git_push" {
			t.Errorf("%s: want a skip that names git_fetch and git_push, got %q", name, skipped[name])
		}
	}
	// the two of environment values for a call need shell, which it does not list
	for _, name := range []string{"CallEnvIsRedactedFromOutput", "CallEnvIsRefusedWhereItCannotBeTaken"} {
		if skipped[name] != "the server does not list shell" {
			t.Errorf("%s: want a skip that names shell, got %q", name, skipped[name])
		}
	}
	if report.Failed != 0 || report.Skipped != 19 || report.Passed != len(conformance.CheckNames())-19 {
		t.Fatalf("want every check the stand-in's tools allow passed, and nineteen skipped:\n%s", describe(report))
	}
	if got := strings.Join(report.Tools, ","); got != "read,standin_shell,workspace,write" {
		t.Errorf("tools = %s", got)
	}
	for _, name := range []string{"CommandsAreProcesses", "CommandsArePutBack", "ProcessesListenOnTheirOwnPorts", "CommitsAreMade"} {
		if !strings.HasPrefix(skipped[name], "the server does not list shell, ") {
			t.Errorf("%s: want a skip that names shell, got %q", name, skipped[name])
		}
	}
	if !slices.Contains(report.NotOffered, "shell") {
		t.Errorf("shell is not reported as not offered: %v", report.NotOffered)
	}
	// What the stand-in says a change does not keep is reported, as a tool
	// it does not list is. It lists no shell, so it says nothing of output.
	if got := strings.Join(report.Without, ","); got != "receipts,checks" {
		t.Errorf("without = %s", got)
	}
	// The run removes what it wrote through shell, which the stand-in does
	// not list: what it wrote stays, and the report says so.
	if !strings.HasPrefix(report.Left, "the server lists no shell, so the ") {
		t.Errorf("left = %q", report.Left)
	}
	if _, err := os.Stat(filepath.Join(root, ".conformance-test")); err != nil {
		t.Errorf("the report says the run's files stay, and they are not there: %v", err)
	}
}

func TestAStandInWithAnAddedToolPasses(t *testing.T) {
	s, err := standin.New(standin.Config{Root: t.TempDir(), Tools: []tool.Tool{{
		Def: tool.Def{
			Name:        "greet",
			Description: "Returns a greeting for a name.",
			Input:       map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}, "required": []any{"name"}},
			Output:      map[string]any{"type": "object", "properties": map[string]any{"greeting": map[string]any{"type": "string"}}, "required": []any{"greeting"}},
			Hints:       tool.Hints{ReadOnly: true, Idempotent: true},
		},
		Handler: func(_ context.Context, args json.RawMessage) (any, error) {
			var a struct{ Name string }
			_ = json.Unmarshal(args, &a)
			return map[string]any{"greeting": "hello, " + a.Name}, nil
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	report := runAgainst(t, s.Handler())
	if report.Failed != 0 {
		t.Fatalf("want no failure:\n%s", describe(report))
	}
	if got := strings.Join(report.Tools, ","); got != "greet,read,standin_shell,workspace,write" {
		t.Errorf("tools = %s", got)
	}
	// The embedder's tool, and the stand-in's own, are reported and do not
	// count toward the budget.
	l := report.Listing
	var own, counted int
	for _, ts := range l.Tools {
		if ts.Name == "greet" || ts.Name == "standin_shell" {
			own += ts.Characters
			if ts.Baseline {
				t.Errorf("%s, not a tool of the contract, was counted as the baseline's", ts.Name)
			}
		} else {
			counted += ts.Characters
		}
	}
	if own == 0 || l.Characters != counted+own || l.BaselineCharacters != counted || l.Budget != conformance.ListingBudget {
		t.Errorf("listing = %+v", l)
	}
	// they are summed apart, and with no bound given for them their size
	// fails nothing, and the report says no bound was given
	if l.ExtensionCharacters != own || l.ExtensionBudget != 0 || !strings.Contains(l.ExtensionNote, "no bound was given") {
		t.Errorf("the tools that are not the contract's: %d characters, bound %d, %q; want %d, none, said", l.ExtensionCharacters, l.ExtensionBudget, l.ExtensionNote, own)
	}
}

// An embedder's own tools are held to a bound of their own, which the run
// is given: they cannot push the baseline past its budget, and they cannot
// hide behind it.
func TestAnEmbeddersToolsAreHeldToTheirOwnBound(t *testing.T) {
	big := tool.Tool{
		Def: tool.Def{
			Name:        "greet",
			Description: strings.Repeat("Returns a greeting for a name. ", 40),
			Input:       map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}, "required": []any{"name"}},
			Output:      map[string]any{"type": "object", "properties": map[string]any{"greeting": map[string]any{"type": "string"}}, "required": []any{"greeting"}},
			Hints:       tool.Hints{ReadOnly: true, Idempotent: true},
		},
		Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]any{"greeting": "hello"}, nil },
	}
	s, err := standin.New(standin.Config{Root: t.TempDir(), Tools: []tool.Tool{big}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	run := func(bound int) *conformance.Report {
		report, err := conformance.Run(context.Background(), conformance.Options{
			Endpoint: srv.URL, Scratch: ".conformance-test", ID: fmt.Sprintf("bound-%d", bound), Only: []string{"ListingIsWithinBudget"}, Version: "test", ExtensionBudget: bound,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		return report
	}
	none := run(0)
	own := none.Listing.ExtensionCharacters
	if own < 1300 || none.Failed != 0 {
		t.Fatalf("with no bound: %d characters of the embedder's, and want no failure:\n%s", own, describe(none))
	}
	if r := run(own); r.Failed != 0 || r.Listing.ExtensionBudget != own || r.Listing.ExtensionNote != "" {
		t.Errorf("at its bound exactly: want a pass, the bound reported and no note:\n%s%+v", describe(r), r.Listing)
	}
	r := run(1000)
	if r.Failed != 1 {
		t.Fatalf("past its bound: want ListingIsWithinBudget failed:\n%s", describe(r))
	}
	want := fmt.Sprintf("the tools that are not the contract's (greet, standin_shell) are listed in %d characters, past the bound of 1000 given for them, over it by %d", own, own-1000)
	if !strings.Contains(describe(r), want) {
		t.Errorf("want %q:\n%s", want, describe(r))
	}
	// and the baseline's sum is the contract's tools alone, whatever the
	// embedder's come to
	if r.Listing.BaselineCharacters+own != r.Listing.Characters {
		t.Errorf("listing = %+v", r.Listing)
	}
}

// Each fault breaks one rule, and exactly the named check must fail for it.
func TestEachBrokenRuleFailsItsCheck(t *testing.T) {
	cases := []struct{ fault, check, says string }{ // check: the checks that must fail, comma-separated
		{"no-result-schema", "ToolsAreDeclared", "no result schema"},
		{"text-form-with-structured", "ResultsFitTheirSchema", "sent a structured part"},
		{"no-hints", "ToolsAreDeclared", "no hints"},
		{"no-description", "ToolsAreDeclared", "no description"},
		{"bad-input-accepted", "BadInputIsRefused", "expected a refusal"},
		{"result-off-schema", "ResultsFitTheirSchema", "does not fit the contract's schema"},
		// its schema is published open (rule 5.2a); the result is held to it closed
		{"result-undeclared-field", "ResultsFitTheirSchema", "closed to the fields it names"},
		{"text-differs", "ResultsFitTheirSchema", "different data"},
		// a tool under the contract's name is the contract's, whatever it publishes
		{"schema-of-its-own", "ToolsAreDeclared", "write: its published result schema is not the contract's"},
		{"result-off-contract", "ToolsAreDeclared,ResultsFitTheirSchema", `missing properties: ["executable"]`},
		{"no-text", "ResultsFitTheirSchema", "no text content"},
		{"refusal-is-prose", "BadInputIsRefused,RefusalsAreAnswers", "not in the refusal's form"},
		{"refusal-no-next", "BadInputIsRefused,RefusalsAreAnswers", "no next step"},
		{"refusal-bad-code", "BadInputIsRefused,RefusalsAreAnswers", "the code"},
		{"refusal-no-retry", "BadInputIsRefused,RefusalsAreAnswers", "retry is"},
		{"refusal-no-structured", "BadInputIsRefused,RefusalsAreAnswers", "no structured part"},
		{"refusal-parts-disagree", "BadInputIsRefused,RefusalsAreAnswers", "disagree"},
		{"never-cuts", "ResultsAreBounded", "past the bound"},
		{"cut-unsaid", "ResultsAreBounded", "does not say it was cut"},
		{"cut-without-next", "ResultsAreBounded", "does not say how to get the rest"},
		{"past-the-end-is-empty", "RefusalsAreAnswers", "expected a refusal, got a result"},
		{"unstable-result", "SameCallSameResult", "different results"},
		{"lines-unsaid", "ResultsAreBounded", "does not say which lines it holds"},
		{"kept-unsaid", "ChangesSayWhatIsKept", "does not say whether a change keeps a receipt"},
		{"tools-misnamed", "ChangesSayWhatIsKept", "and the server lists"},
		{"receipt-unkept", "ChangesSayWhatIsKept", "carries a receipt, and workspace reports that this server keeps none"},
		{"receipt-missing", "ChangesSayWhatIsKept", "receipts are kept, and the result carries none"},
		{"files-unsaid", "ChangesSayWhatIsKept", "names 0 changed files"},
		{"before-kept-unkept", "ChangesSayWhatIsKept", "says `before_kept` and carries no receipt"},
		{"keeps-before-kept-true", "ChangesSayWhatIsKept", "says `before_kept` true; it is present only as false"},
		{"keeps-made-twice", "ChangesSayWhatIsKept", "sent again with the id it carried, the call was refused, and it is answered from its receipt"},
		{"keeps-unmarked", "ChangesSayWhatIsKept", "sent again with the id it carried, the answer is not marked as a repeat"},
		{"check-ignored", "ChangesSayWhatIsKept", "a change that carries one was accepted"},
		{"check-unknown", "ChangesSayWhatIsKept", "expected one beginning unavailable.check"},
		{"check-refused-and-written", "ChangesSayWhatIsKept", "the change was refused, and the file is there"},
		{"shell-and-drops-unsaid", "ChangesSayWhatIsKept", "does not say what becomes of a process whose output passes the ceiling"},
		{"long-description", "ListingIsWithinBudget", "its description is"},
		{"list-past-budget", "ListingIsWithinBudget", "past the budget of 36000, over it by "},
		{"list-past-budget", "ListingIsWithinBudget", "; the largest: write "},
		{"list-changes", "ListIsStable", "changed during the run"},
		{"patch-not-whole", "PatchesLandWhole", "patch(a second file that does not apply): " + ".conformance-test/patch-a.txt holds"},
		{"patch-files-unsaid", "PatchesLandWhole", "expected each path, sorted, with its kind and its versions"},
		{"patch-applied-is-success", "PatchesLandWhole", "expected a refusal, got a result"},
		{"patch-refusal-no-next", "BadInputIsRefused,RefusalsAreAnswers", "no next step"},
		{"patch-check-ignored", "ChangesSayWhatIsKept", "patch(check=map[command:true], patch=*** Begin Patch | *** Add File: .conforman…): workspace reports that this server runs no check, and a change that carries one was accepted"},
		{"patch-receipt-unkept", "ChangesSayWhatIsKept", "patch(path=.conformance-test/kept-patch.txt): the result carries a receipt, and workspace reports that this server keeps none"},
		{"keeps-patch-made-twice", "ChangesSayWhatIsKept", "sent again with the id it carried, the call was refused"},
		{"patch-long-description", "ListingIsWithinBudget", "its description is"},
		{"change-not-whole", "ChangesLandWhole", "change(a delete that names no version): .conformance-test/change-a.txt holds"},
		{"change-files-unsaid", "ChangesLandWhole", "expected each path, sorted, with its kind and its versions"},
		{"change-unversioned-delete", "RefusalsAreAnswers,ChangesLandWhole", "change(operations=[map[op:delete path:.conformance-test/re…): expected a refusal, got a result"},
		{"change-version-unsaid", "ChangesLandWhole", "change(a delete at a version the file is not at): the refusal does not say"},
		{"change-unnamed-operation", "ChangesLandWhole", "the refusal does not name the operation it refuses, operations[2]"},
		{"change-check-ignored", "ChangesSayWhatIsKept", "workspace reports that this server runs no check, and a change that carries one was accepted"},
		{"change-receipt-unkept", "ChangesSayWhatIsKept", "change(path=.conformance-test/kept-change.txt): the result carries a receipt, and workspace reports that this server keeps none"},
		{"keeps-change-made-twice", "ChangesSayWhatIsKept", "sent again with the id it carried, the call was refused"},
		{"change-long-description", "ListingIsWithinBudget", "its description is"},
		// an id names one call with its arguments (§3.7)
		{"keeps-other-args", "ChangesSayWhatIsKept", "write(content=other, path=.conformance-test/again.txt): sent with the id of an earlier call with other arguments, it was answered"},
		{"keeps-patch-other-args", "ChangesSayWhatIsKept", "patch(patch=*** Begin Patch | *** Add File: .conforman…): sent with the id of an earlier call with other arguments, it was answered"},
		// what workspace says of a secret is in its form (§6.1)
		{"secret-how-unknown", "SecretsAreRedacted", "workspace: secrets[0] (A_TOKEN) says it reaches the work by shared, which is none of exposed, gated and git"},
		{"secret-how-proxied", "SecretsAreRedacted", "workspace: secrets[0] (A_TOKEN) says it reaches the work by proxied, which is none of exposed, gated and git"},
		{"secret-unnamed", "SecretsAreRedacted", "workspace: secrets[0] names no secret (`name`)"},
		{"secret-git-not-an-operation", "SecretsAreRedacted", "workspace: secrets[0] (github.com) is a git secret for git_clone, which is no git operation (git_fetch, git_push)"},
		{"secret-git-for-nothing", "SecretsAreRedacted", "workspace: secrets[0] (github.com) is a git secret, and does not say the tools that use it (`operations`)"},
		{"secret-gated-for-no-host", "SecretsAreRedacted", "workspace: secrets[0] (STRIPE_TEST_KEY) is gated, and does not say the hosts it is attached to requests to (`hosts`)"},
		{"secret-gated-empty-host", "SecretsAreRedacted", "workspace: secrets[0] (STRIPE_TEST_KEY) is gated to a host that is empty (`hosts`)"},
		{"keeps-change-other-args", "ChangesSayWhatIsKept", "change(operations=[map[content:other |  op:write path:.confo…): sent with the id of an earlier call with other arguments, it was answered"},
	}
	for _, c := range cases {
		t.Run(c.fault, func(t *testing.T) {
			report := runAgainst(t, faulty(c.fault))
			var failed []string
			for _, ch := range report.Checks {
				if ch.Status == conformance.Failed {
					failed = append(failed, ch.Name)
				}
			}
			if strings.Join(failed, ",") != c.check {
				t.Fatalf("want only %s to fail, got %v:\n%s", c.check, failed, describe(report))
			}
			if !strings.Contains(describe(report), c.says) {
				t.Errorf("want a failure saying %q:\n%s", c.says, describe(report))
			}
		})
	}
}

// A server that lists neither git tool and reports a git secret for their
// operations has it attached outside the machine, to git's own requests
// whoever makes them: it passes (docs/workspace-1.md §6.1, §11).
func TestAGitSecretAttachedOutsideTheMachinePasses(t *testing.T) {
	report := runAgainst(t, faulty("secret-git-outside"), "SecretsAreRedacted")
	if len(report.Checks) != 1 || report.Checks[0].Status == conformance.Failed {
		t.Fatalf("want SecretsAreRedacted not failed:\n%s", describe(report))
	}
}

func TestAFaultlessStandInOfTheTestPasses(t *testing.T) {
	// The faulty server with no fault must pass, or the cases above prove
	// nothing. It lists no shell and no patch, and their checks are skipped.
	report := runAgainst(t, faulty(""))
	if report.Failed != 0 || report.Skipped != 19 || report.Passed != len(conformance.CheckNames())-19 {
		t.Fatalf("want every check its three tools allow passed:\n%s", describe(report))
	}
}

// The same, keeping receipts and answering a change sent again from its
// receipt: what the checker asks of that is met by the faultless one.
func TestAFaultlessStandInThatKeepsReceiptsPasses(t *testing.T) {
	report := runAgainst(t, faulty("keeps"))
	if report.Failed != 0 || report.Skipped != 19 || report.Passed != len(conformance.CheckNames())-19 {
		t.Fatalf("want every check its three tools allow passed:\n%s", describe(report))
	}
	if got := strings.Join(report.Without, ","); got != "checks" {
		t.Errorf("without = %s", got)
	}
}

// A server that lists patch, faultless, passes what the checker asks of
// patch; one that keeps receipts answers a patch sent again from its
// receipt. With no shell, the run removes its files with patch, and says
// that the directories it made stay.
func TestAFaultlessStandInWithPatchPasses(t *testing.T) {
	for _, fault := range []string{"patch", "keeps-patch"} {
		report := runAgainst(t, faulty(fault))
		if report.Failed != 0 || report.Skipped != 18 || report.Passed != len(conformance.CheckNames())-18 {
			t.Fatalf("%s: want every check its four tools allow passed:\n%s", fault, describe(report))
		}
		if !strings.HasPrefix(report.Left, "the server lists no shell, so the run removed its files with patch, which removes no directory") || strings.Contains(report.Left, "could not be removed") {
			t.Errorf("%s: left = %q", fault, report.Left)
		}
	}
}

// A server that lists change, faultless, passes what the checker asks of
// change; one that keeps receipts answers a change sent again from its
// receipt and refuses its id sent with other arguments. With no shell, the
// run removes its files with change deletes, each naming the version the
// file is at, and says that the directories it made stay.
func TestAFaultlessStandInWithChangePasses(t *testing.T) {
	for _, fault := range []string{"change", "keeps-change"} {
		report := runAgainst(t, faulty(fault))
		if report.Failed != 0 || report.Skipped != 18 || report.Passed != len(conformance.CheckNames())-18 {
			t.Fatalf("%s: want every check its four tools allow passed:\n%s", fault, describe(report))
		}
		if !strings.HasPrefix(report.Left, "the server lists no shell, so the run removed its files with change, which removes no directory") || strings.Contains(report.Left, "could not be removed") {
			t.Errorf("%s: left = %q", fault, report.Left)
		}
	}
}

// pingServer lists one tool of its own, `ping`, with the hint given.
func pingServer(hint bool) http.Handler {
	s := sdk.NewServer(&sdk.Implementation{Name: "other", Version: "1"}, nil)
	s.AddTool(&sdk.Tool{
		Name: "ping", Description: "Answers pong.",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
		Annotations:  &sdk.ToolAnnotations{ReadOnlyHint: hint},
	}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "{}"}}, StructuredContent: json.RawMessage("{}")}, nil
	})
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{Stateless: true})
}

// A server with none of the contract's tools but a read-only tool of its own
// has the four general checks run on it, and the checks that need the
// contract's tools are skipped, not passed.
func TestAServerWithAReadOnlyToolOfItsOwnHasTheGeneralChecksRunAndTheRestSkipped(t *testing.T) {
	report := runAgainst(t, pingServer(true))
	if report.Failed != 0 || report.Passed != 8 || report.Skipped != len(conformance.CheckNames())-8 {
		t.Fatalf("want 8 passed (declared, named, the four general, budget, stable) and the rest skipped:\n%s", describe(report))
	}
	if report.Without != nil {
		t.Errorf("nothing said what a change keeps, and the report says %v", report.Without)
	}
}

// With no tool the run may call, the four general checks are skipped, saying
// to give arguments with --calls, and are not passed.
func TestAServerWithNoReadOnlyToolTheRunCanCallSkipsTheFourGeneralChecks(t *testing.T) {
	report := runAgainst(t, pingServer(false))
	if report.Failed != 0 || report.Passed != 4 || report.Skipped != len(conformance.CheckNames())-4 {
		t.Fatalf("want 4 passed (declared, named, budget, stable) and the rest skipped:\n%s", describe(report))
	}
	for _, c := range report.Checks {
		for _, name := range []string{"ResultsFitTheirSchema", "RefusalsAreAnswers", "ResultsAreBounded", "SameCallSameResult"} {
			if c.Name == name && (c.Status != conformance.Skipped || !strings.Contains(c.Reason, "no read-only tool the run can call: give arguments with --calls")) {
				t.Errorf("%s: %s %q", name, c.Status, c.Reason)
			}
		}
	}
}

// fakeSecret is the made-up value of the test secret a run is given here.
const fakeSecret = "fake-test-secret-91d2e0"

// A run given a test secret looks for it in every refusal of the run, and
// the report holds it in no form, whatever the server sent: here a server
// whose refusals carry it, in their form and as prose, which another check
// quotes in its failure.
func TestATestSecretIsFoundAndNeverReported(t *testing.T) {
	for _, fault := range []string{"secret-in-refusals", "refusal-is-prose-secret-in-refusals"} {
		srv := httptest.NewServer(faulty(fault))
		report, err := conformance.Run(context.Background(), conformance.Options{
			Endpoint: srv.URL, Scratch: ".conformance-test", ID: "test", Version: "test",
			Secret: &conformance.TestSecret{Name: "TEST_SECRET", Value: fakeSecret},
		})
		srv.Close()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		said := describe(report)
		if !strings.Contains(said, "fail SecretsAreRedacted") || !strings.Contains(said, `read: a refusal carries the test secret "TEST_SECRET" (its value)`) {
			t.Errorf("%s: want SecretsAreRedacted failed for the refusal:\n%s", fault, said)
		}
		if strings.Contains(said, "workspace: secrets[0]") {
			t.Errorf("%s: a gated secret that says its hosts is in its form:\n%s", fault, said)
		}
		raw, _ := json.Marshal(report)
		for _, form := range []string{fakeSecret, base64.StdEncoding.EncodeToString([]byte(fakeSecret)), hex.EncodeToString([]byte(fakeSecret))} {
			if strings.Contains(string(raw), form) {
				t.Errorf("%s: the report holds the test secret:\n%s", fault, said)
			}
		}
		if fault == "refusal-is-prose-secret-in-refusals" && !strings.Contains(said, "[the test secret]") {
			t.Errorf("%s: the failure that quotes the refusal does not say where the secret was:\n%s", fault, said)
		}
	}
	// a value the contract does not hide is no test secret
	_, err := conformance.Run(context.Background(), conformance.Options{Endpoint: "http://127.0.0.1:1/", Scratch: "x", ID: "x", Secret: &conformance.TestSecret{Name: "S", Value: "abc"}})
	if err == nil || !strings.Contains(err.Error(), "at least 4 characters") {
		t.Errorf("a short test secret: %v", err)
	}
}

func TestOnlyRunsTheNamedChecks(t *testing.T) {
	s, _ := standin.New(standin.Config{Root: t.TempDir()})
	report := runAgainst(t, s.Handler(), "RefusalsAreAnswers")
	if len(report.Checks) != 1 || report.Checks[0].Name != "RefusalsAreAnswers" || report.Passed != 1 {
		t.Fatalf("got:\n%s", describe(report))
	}
}

func TestAnUnknownCheckAndADeadEndpoint(t *testing.T) {
	_, err := conformance.Run(context.Background(), conformance.Options{Endpoint: "http://127.0.0.1:1/", Scratch: "x", ID: "x", Only: []string{"Nope"}})
	if !errors.Is(err, conformance.ErrUnknownCheck) {
		t.Errorf("unknown check: %v", err)
	}
	// a run's id is handed in, so that its call ids are its own
	if _, err := conformance.Run(context.Background(), conformance.Options{Endpoint: "http://127.0.0.1:1/", Scratch: "x"}); err == nil || !strings.Contains(err.Error(), "no id for the run") {
		t.Errorf("no id: %v", err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens there now
	_, err = conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: "x", ID: "x"})
	if !errors.Is(err, conformance.ErrUnreachable) {
		t.Errorf("dead endpoint: %v", err)
	}
}

// faulty is a server of workspace, read and write over files in memory, written straight
// on the SDK so that it can break a rule the tool layer would never let out.
func faulty(fault string) http.Handler {
	var (
		mu    sync.Mutex
		files = map[string]string{}
		reads int
		// a server whose fault begins "keeps" keeps a receipt of each write,
		// and answers a call sent again with its id from it
		keeps  = strings.HasPrefix(fault, "keeps")
		byCall = map[string]map[string]any{}
		// asked is what each call id was first sent with, by the tool's name
		// and the id: an id names one call with its arguments, and the same
		// id with others is refused, except by a server whose fault is
		// keeps-<tool>-other-args (keeps-other-args for write)
		asked = map[string]string{}
		// a server whose fault names patch lists patch too, and one whose
		// fault names change lists change
		patches = strings.Contains(fault, "patch")
		changes = strings.Contains(fault, "change") && fault != "list-changes"
	)
	// sentAgain says the call of the tool name with the id it carried is the
	// same call sent again, answered from what it made; another call under
	// that id is refused, nothing changed, where the server keeps the rule
	sentAgain := func(name, id string, args json.RawMessage) (bool, bool) {
		otherArgs := fault == "keeps-"+name+"-other-args" || (name == "write" && fault == "keeps-other-args")
		var canon any
		_ = json.Unmarshal(args, &canon)
		raw, _ := json.Marshal(canon)
		k := name + "/" + id
		was, seen := asked[k]
		if !seen {
			asked[k] = string(raw)
			return false, false
		}
		return true, was != string(raw) && !otherArgs
	}
	version := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:])[:12] }
	obj := func(required []any, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	str, integer := map[string]any{"type": "string"}, map[string]any{"type": "integer"}
	ok := func(v map[string]any) *sdk.CallToolResult {
		raw, _ := json.Marshal(v)
		res := &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}, StructuredContent: json.RawMessage(raw)}
		switch fault {
		case "text-differs":
			res.Content = []sdk.Content{&sdk.TextContent{Text: `{"something":"else"}`}}
		case "no-text":
			res.Content = []sdk.Content{}
		}
		return res
	}
	refuse := func(code, reason, now, next string) *sdk.CallToolResult {
		if strings.HasSuffix(fault, "secret-in-refusals") {
			reason += " (the store holds " + fakeSecret + ")"
		}
		ref := &tool.Refusal{Code: code, Reason: reason, Now: now, Next: next, Retry: tool.RetryNo}
		text := ref.Text()
		switch fault {
		case "refusal-is-prose", "refusal-is-prose-secret-in-refusals":
			text = "Error: " + reason
		case "refusal-no-next":
			ref.Next = ""
			text = ref.Text()
		case "refusal-bad-code":
			ref.Code = "Not Found"
			text = ref.Text()
		case "refusal-no-retry":
			ref.Retry = ""
			text = ref.Text()
		}
		raw, _ := json.Marshal(ref)
		res := &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: text}}, StructuredContent: json.RawMessage(raw)}
		switch fault {
		case "refusal-no-structured":
			res.StructuredContent = nil
		case "refusal-parts-disagree":
			other := *ref
			other.Reason = "another reason"
			raw, _ := json.Marshal(&other)
			res.StructuredContent = json.RawMessage(raw)
		}
		return res
	}
	outside := func(path string) bool { return strings.HasPrefix(path, "..") || strings.HasPrefix(path, "/") }

	read := func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var a struct {
			Path   *string `json:"path"`
			Offset int     `json:"offset"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &a)
		mu.Lock()
		defer mu.Unlock()
		if a.Path == nil {
			if fault == "bad-input-accepted" {
				return ok(map[string]any{"path": "", "version": "absent", "lines": "1-0", "total_lines": 0, "cut": false, "content": ""}), nil
			}
			return refuse("req.invalid.params", "read needs a path", "nothing was read", "call read with a path"), nil
		}
		if outside(*a.Path) {
			return refuse("req.invalid.path", "the path is outside the workspace", "the root is /", "name a path relative to the root"), nil
		}
		content, found := files[*a.Path]
		if !found {
			return refuse("not_found.file", "there is no file at "+*a.Path, "nothing was read", "check the path"), nil
		}
		lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
		offset := max(a.Offset, 1)
		if offset > len(lines) && fault != "past-the-end-is-empty" {
			return refuse("req.invalid.params", "the offset is past the end of the file", fmt.Sprintf("the file has %d lines", len(lines)), "read with a smaller offset"), nil
		}
		limit := 2000
		if fault == "never-cuts" {
			limit = len(lines)
		}
		end := min(offset+limit-1, len(lines))
		var b strings.Builder
		for i := offset; i <= end; i++ {
			fmt.Fprintf(&b, "%d: %s\n", i, lines[i-1])
		}
		out := map[string]any{"path": *a.Path, "version": version(content), "lines": fmt.Sprintf("%d-%d", offset, end), "total_lines": len(lines), "cut": end < len(lines), "content": b.String()}
		if end < len(lines) {
			out["next_offset"] = end + 1
		}
		switch fault {
		case "result-off-schema":
			out["version"] = 12 // a number where the schema says a string
		case "result-undeclared-field":
			out["encoding"] = "utf-8" // a field the schema does not name
		case "cut-unsaid":
			out["cut"] = false
			delete(out, "next_offset")
		case "cut-without-next":
			delete(out, "next_offset")
		case "lines-unsaid":
			out["lines"] = fmt.Sprintf("from %d", offset)
		case "unstable-result":
			reads++
			out["content"] = fmt.Sprintf("%s(read %d)\n", b.String(), reads)
		}
		return ok(out), nil
	}
	write := func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var a struct {
			Path, Content *string
			Version       string
			Check         json.RawMessage
		}
		_ = json.Unmarshal(req.Params.Arguments, &a)
		mu.Lock()
		defer mu.Unlock()
		id, _ := req.Params.Meta[contract.MetaCall].(string)
		if keeps && id != "" {
			if again, other := sentAgain("write", id, req.Params.Arguments); other {
				return refuse("req.invalid.params", "the id was used for another call", "nothing was changed", "send the call with an id of its own"), nil
			} else if was, seen := byCall[id]; again && seen && fault != "keeps-made-twice" {
				res := ok(was)
				if fault != "keeps-unmarked" {
					res.Meta = sdk.Meta{contract.MetaRepeated: true}
				}
				return res, nil
			}
		}
		if a.Path == nil || a.Content == nil {
			if fault == "bad-input-accepted" {
				return ok(map[string]any{"path": "", "version": "absent", "files": []any{}}), nil
			}
			return refuse("req.invalid.params", "write needs a path and content", "nothing was written", "call write with both"), nil
		}
		before := "absent"
		if current, found := files[*a.Path]; found {
			before = version(current)
		}
		if a.Version == "" && before != "absent" {
			return refuse("conflict.version_required", "overwriting needs the version you read", "version "+before, "read the file, then write with that version"), nil
		}
		if a.Version != "" && a.Version != before {
			return refuse("conflict.version", "the file is not at that version", "version "+before, "read the file, then write with that version"), nil
		}
		if len(a.Check) > 0 && fault != "check-ignored" {
			if fault == "check-refused-and-written" {
				files[*a.Path] = *a.Content
			}
			if fault == "check-unknown" {
				return refuse("req.invalid.params", "write takes no check", "nothing was written", "call write without check"), nil
			}
			return refuse("unavailable.check", "no check is run here", "nothing was written", "call write without check"), nil
		}
		files[*a.Path] = *a.Content
		out := map[string]any{"path": *a.Path, "version": version(*a.Content),
			"files": []any{map[string]any{"path": *a.Path, "before": before, "after": version(*a.Content)}},
			"bytes": len(*a.Content), "lines": strings.Count(*a.Content, "\n"), "executable": false}
		if keeps {
			out["receipt"] = fmt.Sprintf("r%d", len(byCall)+1)
			byCall[id] = out
		}
		switch fault {
		case "receipt-unkept":
			out["receipt"] = "c1"
		case "before-kept-unkept":
			out["before_kept"] = false
		case "keeps-before-kept-true":
			out["before_kept"] = true
		case "files-unsaid":
			out["files"] = []any{}
		case "result-off-contract":
			// what its own schema asks and the contract's does not
			delete(out, "executable")
		}
		return ok(out), nil
	}
	patch := func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var a struct {
			Patch *string
			Check json.RawMessage
		}
		_ = json.Unmarshal(req.Params.Arguments, &a)
		mu.Lock()
		defer mu.Unlock()
		refuse := refuse
		if fault == "patch-refusal-no-next" {
			refuse = func(code, reason, now, _ string) *sdk.CallToolResult {
				ref := &tool.Refusal{Code: code, Reason: reason, Now: now, Retry: tool.RetryNo}
				raw, _ := json.Marshal(ref)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: ref.Text()}}, StructuredContent: json.RawMessage(raw)}
			}
		}
		id, _ := req.Params.Meta[contract.MetaCall].(string)
		if keeps && id != "" {
			if again, other := sentAgain("patch", id, req.Params.Arguments); other {
				return refuse("req.invalid.params", "the id was used for another call", "nothing was changed", "send the call with an id of its own"), nil
			} else if was, seen := byCall["patch/"+id]; again && seen && fault != "keeps-patch-made-twice" {
				res := ok(was)
				res.Meta = sdk.Meta{contract.MetaRepeated: true}
				return res, nil
			}
		}
		if a.Patch == nil {
			return refuse("req.invalid.params", "patch needs a patch", "nothing was changed", "call patch with a patch"), nil
		}
		if len(a.Check) > 0 && fault != "patch-check-ignored" {
			return refuse("unavailable.check", "no check is run here", "nothing was changed", "call patch without check"), nil
		}
		hunks, err := enginefiles.ParsePatch(*a.Patch)
		if err != nil {
			return refuse("req.invalid.patch", "the patch does not parse", "nothing was changed", "correct the patch"), nil
		}
		next := map[string]string{}
		for k, v := range files {
			next[k] = v
		}
		var out []map[string]any
		for _, h := range hunks {
			before, found := next[h.Path]
			if fault == "patch-not-whole" {
				// what the hunks before this one did stays, whatever follows
				for k, v := range next {
					files[k] = v
				}
				for k := range files {
					if _, ok := next[k]; !ok {
						delete(files, k)
					}
				}
			}
			switch h.Op {
			case enginefiles.PatchAdd:
				if found && before == h.Add && fault == "patch-applied-is-success" {
					// a patch whose add is in the tree already is taken as done
					return ok(map[string]any{"files": []any{}}), nil
				}
				if found {
					return refuse("conflict.patch_verification", h.Path+" exists", "nothing was changed", "update it"), nil
				}
				next[h.Path] = h.Add
				out = append(out, map[string]any{"path": h.Path, "op": "A", "before": "absent", "after": version(h.Add)})
			case enginefiles.PatchDelete:
				if !found {
					return refuse("conflict.patch_verification", h.Path+" does not exist", "nothing was changed", "read it"), nil
				}
				delete(next, h.Path)
				out = append(out, map[string]any{"path": h.Path, "op": "D", "before": version(before), "after": "absent"})
			default:
				if !found {
					return refuse("conflict.patch_verification", h.Path+" does not exist", "nothing was changed", "add it"), nil
				}
				lines := strings.Split(strings.TrimSuffix(before, "\n"), "\n")
				at := 0
				for _, c := range h.Chunks {
					old, repl := c.Old(), c.New()
					i := at
					for ; i+len(old) <= len(lines); i++ {
						if slices.Equal(lines[i:i+len(old)], old) {
							break
						}
					}
					if i+len(old) > len(lines) {
						return refuse("conflict.patch_verification", "a hunk is not in "+h.Path, "nothing was changed", "read it"), nil
					}
					lines = append(append(append([]string{}, lines[:i]...), repl...), lines[i+len(old):]...)
					at = i + len(repl)
				}
				after := strings.Join(lines, "\n") + "\n"
				if h.MoveTo == "" {
					next[h.Path] = after
					out = append(out, map[string]any{"path": h.Path, "op": "M", "before": version(before), "after": version(after)})
					break
				}
				if _, there := next[h.MoveTo]; there {
					return refuse("conflict.exists", h.MoveTo+" exists", "nothing was changed", "move it elsewhere"), nil
				}
				delete(next, h.Path)
				next[h.MoveTo] = after
				out = append(out, map[string]any{"path": h.Path, "op": "R", "before": version(before), "after": "absent", "moved_to": h.MoveTo})
				if fault != "patch-files-unsaid" {
					out = append(out, map[string]any{"path": h.MoveTo, "op": "R", "before": "absent", "after": version(after)})
				}
			}
		}
		for k := range files {
			delete(files, k)
		}
		for k, v := range next {
			files[k] = v
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["path"].(string) < out[j]["path"].(string) })
		listed := make([]any, len(out))
		for i, f := range out {
			listed[i] = f
		}
		res := map[string]any{"files": listed}
		if keeps || fault == "patch-receipt-unkept" {
			res["receipt"] = fmt.Sprintf("p%d", len(byCall)+1)
		}
		if keeps && id != "" {
			byCall["patch/"+id] = res
		}
		return ok(res), nil
	}
	change := func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var a struct {
			Operations []struct {
				Op, Path, To, Version string
				Content               *string
			}
			Check json.RawMessage
		}
		_ = json.Unmarshal(req.Params.Arguments, &a)
		mu.Lock()
		defer mu.Unlock()
		id, _ := req.Params.Meta[contract.MetaCall].(string)
		if keeps && id != "" {
			if again, other := sentAgain("change", id, req.Params.Arguments); other {
				return refuse("req.invalid.params", "the id was used for another call", "nothing was changed", "send the call with an id of its own"), nil
			} else if was, seen := byCall["change/"+id]; again && seen && fault != "keeps-change-made-twice" {
				res := ok(was)
				res.Meta = sdk.Meta{contract.MetaRepeated: true}
				return res, nil
			}
		}
		if len(a.Operations) == 0 {
			return refuse("req.invalid.params", "change needs operations", "nothing was changed", "call change with operations"), nil
		}
		if len(a.Check) > 0 && fault != "change-check-ignored" {
			return refuse("unavailable.check", "no check is run here", "nothing was changed", "call change without check"), nil
		}
		next := map[string]string{}
		for k, v := range files {
			next[k] = v
		}
		named := map[string]bool{}
		var out []map[string]any
		for i, op := range a.Operations {
			name := fmt.Sprintf("operations[%d] (%s %s): ", i, op.Op, op.Path)
			if fault == "change-unnamed-operation" {
				name = ""
			}
			no := func(code, reason, now, next string) *sdk.CallToolResult {
				return refuse(code, name+reason, "nothing was changed; "+now, next)
			}
			if fault == "change-not-whole" {
				// what the operations before this one did stays, whatever follows
				for k := range files {
					delete(files, k)
				}
				for k, v := range next {
					files[k] = v
				}
			}
			if named[op.Path] || (op.To != "" && named[op.To]) {
				return no("req.invalid.params", "a path is named twice", "the list names it twice", "name each path once"), nil
			}
			named[op.Path], named[op.To] = true, op.To != ""
			before, found := next[op.Path]
			current := "absent"
			if found {
				current = version(before)
			}
			at := current
			if fault == "change-version-unsaid" {
				at = "another version"
			}
			held := func(required bool) *sdk.CallToolResult {
				switch {
				case op.Version == "" && required && fault != "change-unversioned-delete":
					return no("conflict.version_required", "a version is required", op.Path+" is at version "+at, "read it, then name its version")
				case op.Version != "" && op.Version != current:
					return no("conflict.version", "the file is not at that version", op.Path+" is at version "+at, "read it, then name its version")
				}
				return nil
			}
			switch op.Op {
			case "write":
				if op.Content == nil {
					return no("req.invalid.params", "a write needs content", "no content was given", "give content"), nil
				}
				if ref := held(found); ref != nil {
					return ref, nil
				}
				next[op.Path] = *op.Content
				kind, was := "M", current
				if !found {
					kind = "A"
				}
				out = append(out, map[string]any{"path": op.Path, "op": kind, "before": was, "after": version(*op.Content)})
			case "delete", "move":
				if !found {
					return no("not_found.file", "there is no file at "+op.Path, "nothing is there", "check the path"), nil
				}
				if ref := held(true); ref != nil {
					return ref, nil
				}
				delete(next, op.Path)
				if op.Op == "delete" {
					out = append(out, map[string]any{"path": op.Path, "op": "D", "before": current, "after": "absent"})
					break
				}
				if _, there := next[op.To]; there || op.To == "" {
					return no("conflict.exists", op.To+" exists", op.To+" is there", "move it elsewhere"), nil
				}
				next[op.To] = before
				out = append(out, map[string]any{"path": op.Path, "op": "R", "before": current, "after": "absent", "moved_to": op.To})
				if fault != "change-files-unsaid" {
					out = append(out, map[string]any{"path": op.To, "op": "R", "before": "absent", "after": current})
				}
			default:
				return no("req.invalid.params", "no such operation", "the operation is "+op.Op, "give write, delete or move"), nil
			}
		}
		for k := range files {
			delete(files, k)
		}
		for k, v := range next {
			files[k] = v
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["path"].(string) < out[j]["path"].(string) })
		listed := make([]any, len(out))
		for i, f := range out {
			listed[i] = f
		}
		res := map[string]any{"files": listed}
		if keeps || fault == "change-receipt-unkept" {
			res["receipt"] = fmt.Sprintf("c%d", len(byCall)+1)
		}
		if keeps && id != "" {
			byCall["change/"+id] = res
		}
		return ok(res), nil
	}
	workspace := func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		out := map[string]any{"contract": contract.Name, "root": "/", "repositories": []any{}, "secrets": []any{},
			"confinement":    map[string]any{"strategy": "none", "network": false, "outside": contract.OutsideNone, "hosts": []any{}},
			"file_snapshots": map[string]any{"on": false}, "receipts": false, "checks": false, "tools": []any{"read", "workspace", "write"},
			"limits": map[string]any{"text_bytes": contract.TextBytes, "read_lines": contract.ReadLines, "read_bytes": contract.TextBytes, "line_chars": contract.LineChars}}
		if fault == "shell-and-drops-unsaid" {
			out["tools"] = []any{"read", "shell", "workspace", "write"}
		}
		switch fault {
		case "kept-unsaid":
			delete(out, "receipts")
		case "tools-misnamed":
			out["tools"] = []any{"read", "shell", "workspace", "write"}
		case "receipt-missing":
			out["receipts"] = true
		}
		if keeps {
			out["receipts"] = true
		}
		switch fault {
		case "secret-in-refusals", "refusal-is-prose-secret-in-refusals":
			out["secrets"] = []any{map[string]any{"name": "TEST_SECRET", "how": "gated", "hosts": []any{"api.example.com"}}}
		case "secret-how-unknown":
			out["secrets"] = []any{map[string]any{"name": "A_TOKEN", "how": "shared"}}
		case "secret-how-proxied":
			out["secrets"] = []any{map[string]any{"name": "A_TOKEN", "how": "proxied"}}
		case "secret-unnamed":
			out["secrets"] = []any{map[string]any{"name": "", "how": "gated", "hosts": []any{"api.example.com"}}}
		case "secret-git-not-an-operation":
			out["secrets"] = []any{map[string]any{"name": "github.com", "how": "git", "operations": []any{"git_clone"}}}
		case "secret-git-outside":
			out["secrets"] = []any{map[string]any{"name": "github.com", "how": "git", "operations": []any{"git_fetch", "git_push"}}}
		case "secret-git-for-nothing":
			out["secrets"] = []any{map[string]any{"name": "github.com", "how": "git"}}
		case "secret-gated-for-no-host":
			out["secrets"] = []any{map[string]any{"name": "STRIPE_TEST_KEY", "how": "gated"}}
		case "secret-gated-empty-host":
			out["secrets"] = []any{map[string]any{"name": "STRIPE_TEST_KEY", "how": "gated", "hosts": []any{" "}}}
		}
		if patches {
			out["tools"] = []any{"patch", "read", "workspace", "write"}
		}
		if changes {
			out["tools"] = []any{"change", "read", "workspace", "write"}
		}
		return ok(out), nil
	}

	// The healthy server's tools are the contract's: its input schemas, and
	// its result schemas with only the closing removed (rule 5.2a).
	def := func(name string) tool.Def { d, _ := contract.Def(name); return d }
	readDef := &sdk.Tool{
		Name: "read", Description: "Reads a file as numbered lines, at most 2,000 a call.",
		InputSchema: def("read").Input, OutputSchema: tool.Open(def("read").Output),
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}
	writeDef := &sdk.Tool{
		Name: "write", Description: "Creates or overwrites a file.",
		InputSchema: def("write").Input, OutputSchema: tool.Open(def("write").Output),
		Annotations: &sdk.ToolAnnotations{IdempotentHint: true},
	}
	workspaceDef := &sdk.Tool{
		Name: "workspace", Description: "Says what this workspace is and what a change keeps.",
		InputSchema: def("workspace").Input, OutputSchema: tool.Open(def("workspace").Output),
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}
	patchDef := &sdk.Tool{
		Name: "patch", Description: "Changes several files in one call, whole or not at all.",
		InputSchema: def("patch").Input, OutputSchema: tool.Open(def("patch").Output),
		Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true)},
	}
	changeDef := &sdk.Tool{
		Name: "change", Description: "Writes, deletes and moves files in one call, whole or not at all, each held to a version.",
		InputSchema: def("change").Input, OutputSchema: tool.Open(def("change").Output),
		Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true)},
	}
	switch fault {
	case "change-long-description":
		changeDef.Description = strings.Repeat("Changes several files in one call. ", 50)
	case "patch-long-description":
		patchDef.Description = strings.Repeat("Changes several files in one call. ", 50)
	case "no-result-schema":
		// write is not one of the contract's four text-form tools, which
		// alone may list none
		writeDef.OutputSchema = nil
	case "text-form-with-structured":
		// read may list no result schema, and then answers text alone
		readDef.OutputSchema = nil
	case "schema-of-its-own", "result-off-contract":
		// write under the contract's name with a result schema of its own,
		// which leaves out a field the contract requires
		writeDef.OutputSchema = obj([]any{"path", "version", "files"}, map[string]any{"path": str, "version": str, "receipt": str, "files": map[string]any{"type": "array"},
			"bytes": integer, "lines": integer, "executable": map[string]any{"type": "boolean"}})
	case "no-hints":
		writeDef.Annotations = nil
	case "no-description":
		writeDef.Description = ""
	case "long-description":
		writeDef.Description = strings.Repeat("Creates or overwrites a file. ", 60) // 1,800 characters
	case "list-past-budget":
		// No one description is too long; the two input schemas together
		// are, in the descriptions of the contract's own arguments: an
		// argument the contract has not is an embedder's, counted apart
		for _, d := range []*sdk.Tool{readDef, writeDef} {
			props := d.InputSchema.(map[string]any)["properties"].(map[string]any)
			path := props["path"].(map[string]any)
			path["description"] = strings.Repeat("The path, relative to the workspace's root, described at length. ", 300)
		}
	}

	build := func(description string, _ []string) *sdk.Server {
		s := sdk.NewServer(&sdk.Implementation{Name: "faulty", Version: "1"}, nil)
		rd := *readDef
		if description != "" {
			rd.Description = description
		}
		s.AddTool(&rd, read)
		s.AddTool(writeDef, write)
		s.AddTool(workspaceDef, workspace)
		if patches {
			s.AddTool(patchDef, patch)
		}
		if changes {
			s.AddTool(changeDef, change)
		}
		if fault == "shell-and-drops-unsaid" {
			// it lists shell, so every other tool refuses the environment key as the contract says
			s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
				return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
					if call, ok := req.(*sdk.CallToolRequest); ok && call.Params.Name != "shell" {
						if _, has := call.Params.Meta[contract.MetaEnv]; has {
							ref := &tool.Refusal{Code: "req.invalid.params", Reason: call.Params.Name + " takes no environment values", Now: "nothing was done",
								Next: "call " + call.Params.Name + " again without the key", Retry: tool.RetryNo, Details: map[string]any{"field": "_meta." + contract.MetaEnv}}
							raw, _ := json.Marshal(ref)
							return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: ref.Text()}}, StructuredContent: json.RawMessage(raw)}, nil
						}
					}
					return next(ctx, method, req)
				}
			})
			// a shell that answers what the other checks ask of one, on a
			// server whose workspace does not say what becomes of long output;
			// it takes no watch, whose description names process_wait, which
			// this server does not list
			input := def("shell").Input
			delete(input["properties"].(map[string]any), "watch")
			s.AddTool(&sdk.Tool{
				Name: "shell", Description: "Runs a command.",
				InputSchema: input, OutputSchema: tool.Open(def("shell").Output),
				Annotations: &sdk.ToolAnnotations{},
			}, func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				if _, has := req.Params.Meta[contract.MetaEnv]; has {
					// it takes no environment values with a call, and says so as a server does
					ref := &tool.Refusal{Code: "req.invalid.params", Reason: "this shell takes no environment values with a call", Now: "nothing ran",
						Next: "call shell again without the key", Retry: tool.RetryNo, Details: map[string]any{"field": "_meta." + contract.MetaEnv}}
					raw, _ := json.Marshal(ref)
					return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: ref.Text()}}, StructuredContent: json.RawMessage(raw)}, nil
				}
				var a struct{ Command *string }
				_ = json.Unmarshal(req.Params.Arguments, &a)
				if a.Command == nil {
					return refuse("req.invalid.params", "shell needs a command", "nothing ran", "call shell with a command"), nil
				}
				return ok(map[string]any{"process": "p1", "state": "exited", "exit": 0, "changed": 0, "output_bytes": 12, "elapsed_seconds": 0,
					"output": "conformance\n", "cut": true}), nil
			})
		}
		return s
	}
	steady := build("", nil)
	changed := build("Reads a file. Now with a new description.", nil)
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server {
		mu.Lock()
		defer mu.Unlock()
		// The description changes once anything has been written.
		if fault == "list-changes" && len(files) > 0 {
			return changed
		}
		return steady
	}, &sdk.StreamableHTTPOptions{Stateless: true})
}

func ptr[T any](v T) *T { return &v }
