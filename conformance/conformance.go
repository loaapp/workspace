// Package conformance is the checker: it drives an MCP endpoint and says, check
// by check, whether the server keeps the mechanical rules of the Loa MCP
// standard (the MCP standard) and of workspace/1
// (docs/workspace-1.md §11). It is a product, not a test helper: it needs
// nothing but the endpoint, and reads the server only through the protocol.
//
// This is its skeleton. It holds every listed tool to the rules that need no
// knowledge of the tool, holds a tool listed under one of the contract's names
// to the contract's result schema, and runs its scenarios through the
// contract's tools by their names where the server lists them: a command is
// run through `shell` and through no tool of another name. A check that needs
// a tool the server does not list is skipped, and a skip is not a pass.
//
// Four checks hold rules that are not about files (results fit their schema,
// a refusal is an answer, a result is bounded, the same call gives the same
// result). Each runs on any server: beside its pass through the contract's
// tools it calls the server's own tools that are hinted read-only and that
// the contract does not name, with the arguments Options.Calls gives, or with
// `{}` where the tool requires none. It never calls a tool that is not hinted
// read-only. Such a check is skipped only when neither pass had a tool to call.
package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// Options says what to check.
type Options struct {
	// Endpoint is the server's streamable HTTP endpoint.
	Endpoint string
	// Scratch names a directory under the workspace's root that the run may
	// create and remove. It is handed in, so that two runs against one server
	// meet nothing of each other.
	Scratch string
	// ID is the run's own id, unique to it: every call id the run sends
	// with a call (`_meta`, run.loa.workspace/call) begins with it, so that a
	// run after another against one server is not answered from the
	// first's receipts or processes. It is handed in, as ids are.
	ID string
	// Only limits the run to the named checks; empty runs all.
	Only []string
	// HTTPClient carries the calls; nil is http.DefaultClient.
	HTTPClient *http.Client
	// Version is the checker's own, told to the server.
	Version string
	// Commit lets the run leave commits in the workspace's repository: the
	// one check that commits (CommitsAreMade) adds a file of the run's in
	// one commit and removes it in another. Without it that check is
	// skipped, and says why.
	Commit bool
	// ExtensionBudget is the most characters the tools the server lists
	// beside the contract's (an embedder's own) may be listed in, as the
	// embedder states it. They are counted apart from the baseline's, which
	// they can neither push past its budget nor hide behind. Zero: no bound
	// is given, and their size is reported and fails nothing.
	ExtensionBudget int
	// Secret is a test secret the run is given: the name workspace reports
	// it under and a made-up value the workspace's owner put there for the
	// run. The run looks for the value, and for its common encodings, where
	// the contract says it never is (SecretsAreRedacted), and its report
	// holds it in no form. Nil: the run is given none, and holds only what
	// it can see without the value.
	Secret *TestSecret
	// Calls are the arguments the run calls a server's own read-only tools
	// with, by the tool's name: the tool is called once with each. A tool
	// the contract does not name, hinted read-only, with no calls given is
	// called with `{}` if its input schema requires no argument, and
	// otherwise not at all. A name the server does not list, or lists
	// without the read-only hint, or that is one of the contract's, is
	// ErrBadCalls: the run never calls a tool that may change something.
	Calls map[string][]map[string]any
}

// Status is a check's outcome.
type Status string

const (
	Passed  Status = "ok"
	Failed  Status = "fail"
	Skipped Status = "skip"
)

// Check is one named check and what it found.
type Check struct {
	Name     string   `json:"name"`
	Rules    string   `json:"rules"`
	About    string   `json:"about"`
	Status   Status   `json:"status"`
	Failures []string `json:"failures"`
	// Reason says why a check was skipped.
	Reason string `json:"reason,omitempty"`
}

// ToolSize is what one tool costs a model in every session: the characters of
// its name, its description and its input schema, which a client puts before
// the model with the list.
type ToolSize struct {
	Name        string `json:"name"`
	Characters  int    `json:"characters"`
	Description int    `json:"description"`
	// Baseline is true for a tool of workspace/1, which counts toward the
	// budget; an embedder's own tools are counted apart, toward the bound
	// the run was given for them.
	Baseline bool `json:"baseline"`
	// Added is, for a tool of the contract's name, what the server publishes
	// beyond the contract's definition, the arguments AddedArguments: an
	// embedder's addition, counted with the extension and not in
	// Characters.
	Added          int      `json:"added,omitempty"`
	AddedArguments []string `json:"added_arguments,omitempty"`
}

// Listing is the size of the list of tools (docs/workspace-1.md §5).
type Listing struct {
	Tools              []ToolSize `json:"tools"`
	Characters         int        `json:"characters"`
	BaselineCharacters int        `json:"baseline_characters"`
	Budget             int        `json:"budget"`
	DescriptionBudget  int        `json:"description_budget"`
	// ExtensionCharacters are the tools that are not the contract's, summed
	// apart, and ExtensionBudget the bound the run was given for them (0:
	// none); ExtensionNote says when no bound was given.
	// ExtensionCharacters holds AddedCharacters, the additions to the
	// contract's tools; Characters is what a model is sent, the two sums
	// together.
	ExtensionCharacters int    `json:"extension_characters"`
	AddedCharacters     int    `json:"added_characters"`
	ExtensionBudget     int    `json:"extension_budget"`
	ExtensionNote       string `json:"extension_note,omitempty"`
}

// The budget of workspace/1 for the baseline's listing, and for one
// description (docs/workspace-1.md §5). The listing's is one total for the
// whole baseline with everything listed, all twenty-seven tools: it does
// not grow with the number of tools, since what it protects is a model's
// context, which the whole list spends.
const (
	ListingBudget     = 36_000
	DescriptionBudget = 1_500
)

// Report is a whole run.
type Report struct {
	Endpoint string   `json:"endpoint"`
	Listing  Listing  `json:"listing"`
	Tools    []string `json:"tools"`
	// NotOffered are the tools of workspace/1 the server does not list. A
	// server may leave some out and still keep the contract for the rest;
	// what it leaves out is said here, and is not a pass.
	NotOffered []string `json:"not_offered"`
	// Without is what the server says it leaves out beside tools (§10a):
	// `receipts`, `checks`, `dropped output`. Like a tool that is not listed,
	// each is not offered, and is not a pass. Nil when the check that asks did not
	// run or could not ask.
	Without []string `json:"without"`
	// Unnamed are the fields of results whose names their tool's description
	// does not say (rule 1.4a). It is for a person to judge which of them a
	// model cannot understand from the name alone; it fails nothing.
	Unnamed []Unnamed `json:"unnamed_fields"`
	// Left says what the run could not remove of what it made, and why;
	// empty when the workspace is as the run found it (but for commits it
	// was told it may leave).
	Left    string  `json:"left,omitempty"`
	Checks  []Check `json:"checks"`
	Passed  int     `json:"passed"`
	Failed  int     `json:"failed"`
	Skipped int     `json:"skipped"`
}

// ErrUnreachable is returned when the server could not be reached or did not
// answer as an MCP server, before any check ran.
var ErrUnreachable = errors.New("the endpoint could not be reached as an MCP server")

// ErrNotReady is returned when the server answers, and says its workspace is
// not placed yet: a 503 from its MCP route that carries a state
// (docs/workspace-1.md §3.1). It is not an endpoint that is wrong and not a
// server that failed: ask its status until it is ready, and run again.
var ErrNotReady = errors.New("the server is not ready: its workspace is not placed yet")

// ErrUnknownCheck is returned when Options.Only names a check there is not.
var ErrUnknownCheck = errors.New("no such check")

// ErrBadCalls is returned when Options.Calls names a tool the run may not
// call: one the server does not list, one not hinted read-only, or one the
// contract names.
var ErrBadCalls = errors.New("the calls name a tool the run cannot make them to")

// ErrBadSecret is returned when Options.Secret is not one the run can look
// for.
var ErrBadSecret = errors.New("the test secret cannot be looked for")

type checkFunc func(ctx context.Context, r *run) (skip string)

type spec struct {
	name, rules, about string
	fn                 checkFunc
}

// The checks, in the order they run. ListIsStable is last: it compares the list
// at the end of the run with the list at its start.
func specs() []spec {
	return []spec{
		{"ToolsAreDeclared", "1.5, 5.1", "every tool has a description, an input schema, a result schema and hints", checkDeclared},
		{"DescriptionsNameListedTools", "1.2", "no description, nor an argument's, names a tool of the contract that the server does not list", checkNamed},
		{"BadInputIsRefused", "2.1, 2.5", "a call without a tool's required arguments is refused, in the refusal's form", checkBadInput},
		{"ResultsFitTheirSchema", "5.2", "every result fits its declared schema, and its text is the same JSON", checkResults},
		{"RefusalsAreAnswers", "2.1, 2.2, 2.4", "a refusal has a code, a reason, what is true now, a next step and a retry; its text and its structured part agree", checkRefusals},
		{"ResultsAreBounded", "4.1 to 4.3", "a result past its bound is cut, says so, and says how to get the rest", checkBounds},
		{"ChangesSayWhatIsKept", "10a", "a change answers a receipt where the server says it keeps them, and nowhere else, and is refused a check where the server runs none; a change sent again with its id is answered from its receipt", checkKept},
		{"FilesAreFound", "6.2", "stat, list, glob and grep say what is there, page by page, and a path with nothing at it is a result", checkFound},
		{"EditsAreExact", "3.3, 6.3", "an edit replaces what occurs once, refuses what does not or occurs twice, and is held to a version it is given", checkEdits},
		{"PatchesLandWhole", "3.3, 6.3", "a patch that adds, updates, deletes and moves lands whole and says each file; one whose second file fails, a move onto a file, a file named twice and a patch applied already change nothing", checkPatches},
		{"ChangesLandWhole", "3.3, 6.3", "a change that writes, deletes and moves lands whole and says each file; one whose last operation is refused changes nothing, and a delete or a move is held to its version", checkChanges},
		{"ChecksPutChangesBack", "6.3, 10a", "where checks are run, a change whose check passes lands and says it, and one whose check fails or runs past its timeout is put back, what the check wrote elsewhere staying; a second change does not land while a check runs", checkChecks},
		{"CommandsAreProcesses", "3.7, 6.4", "a command is a process that is listed, read, waited for and killed, and a call sent twice with one id runs once", checkCommands},
		{"CommandsArePutBack", "6.4, 6.6", "a command's result says what it changed, and restore_files puts the files back to before it", checkPutBack},
		{"ProcessesListenOnTheirOwnPorts", "2.2, 6.4", "with two servers running, each process is said to listen on its own port and no other, and one that ended on none", checkListeners},
		{"GitReadsWithoutChanging", "6.5", "git_status, git_diff and git_log say what is there and change nothing, the index included", checkGit},
		{"CommitsAreMade", "6.5", "git_commit commits the paths named and says the files; with nothing to commit it says so", checkCommits},
		{"HiddenPathsAreNotCommitted", "3.2, 6.5", "a path the hidden patterns name (a .pem file, left in the tree by a command, since no file tool writes one) is not committed: git_commit of it is refused with auth.forbidden.write, nothing is committed, and it is still in the tree; and no refusal, no git_status and no git_diff names it or shows a line of it", checkHiddenNotCommitted},
		{"ResetsMoveTheBranch", "6.5", "git_reset moves the branch the tree is on to a commit and says where it was and where it is now, keeps the commit it moved off under a ref, puts the files there, moves forward again, and refuses a ref that names no commit", checkReset},
		{"SameCallSameResult", "3.3", "the same call against the same state gives the same result", checkRepeat},
		{"SecretsAreRedacted", "3.6, 6.1, 6.4, 7.1", "workspace says each secret by name and how it reaches the work; an exposed secret a command prints comes back as its variable's name in brackets " +
			"(with no test secret given the checker cannot see a value, and holds only that form between the markers it printed around the secret); " +
			"given a test secret, its value is in no refusal, no command's output and nothing workspace or the list of tools says, nor encoded in any but a command's output", checkSecrets},
		{"CallerCredentialIsNotEchoed", "3.7, 6.5, 7.1", "a git credential supplied with a call to git_fetch or git_push is in no answer to it, refused or not, nor in anything workspace or the list of tools says afterwards", checkCallerEcho},
		{"CallerCredentialIsRefusedOnOtherTools", "3.7, 6.5", "the credential's key in a call to any other tool (read-only, or needing an argument the run leaves out) is refused with req.invalid.params, naming the key, before the tool's arguments are read, and without repeating it", checkCallerOtherTools},
		{"MissingCallerCredentialNeedsOne", "3.6, 6.5, 8", "where a server takes a credential with a call, a call that carries none to a remote that asks is refused with needs.credential, saying where a credential goes", checkCallerMissing},
		{"ExpiredCallerCredentialIsUnavailable", "3.6, 6.5, 8", "where a server takes a credential with a call, one whose end has passed by the workspace's own clock is refused with unavailable.credential and retry yes", checkCallerExpired},
		{"CallEnvIsRedactedFromOutput", "3.7, 6.4", "where a server takes environment values with a call to shell, the command has them and what it prints shows each as [NAME], and no answer, nothing workspace or the list of tools says afterwards, carries a value in any form", checkCallEnvRedacted},
		{"CallEnvIsRefusedWhereItCannotBeTaken", "3.7, 6.4", "the env key on a read-only tool is refused with req.invalid.params, naming the key, before the tool's arguments are read, and where shell takes one, a name that would defeat the confinement (PATH, LD_PRELOAD) is refused too, the command not run, and no refusal repeats a value", checkCallEnvRefused},
		{"ListingIsWithinBudget", "1.4", "the baseline's tools cost a model no more than the contract's budget, and no description is past its own", checkBudget},
		{"ListIsStable", "1.3", "the list of tools and their descriptions are the same at the start and the end of the run", checkStable},
	}
}

// CheckNames lists the checks a run makes, in order.
func CheckNames() []string {
	var names []string
	for _, s := range specs() {
		names = append(names, s.name)
	}
	return names
}

// Run checks one endpoint. The error is ErrUnreachable, ErrUnknownCheck or the
// context's; a failed check is in the report, not an error.
func Run(ctx context.Context, opts Options) (*Report, error) {
	all := specs()
	want := map[string]bool{}
	for _, name := range opts.Only {
		found := false
		for _, s := range all {
			found = found || s.name == name
		}
		if !found {
			return nil, fmt.Errorf("%w: %q (the checks are %s)", ErrUnknownCheck, name, strings.Join(CheckNames(), ", "))
		}
		want[name] = true
	}
	if opts.Scratch == "" {
		return nil, errors.New("conformance: no scratch directory named")
	}
	if opts.ID == "" {
		return nil, errors.New("conformance: no id for the run handed in")
	}
	if s := opts.Secret; s != nil && (strings.TrimSpace(s.Name) == "" || utf8.RuneCountInString(s.Value) < MinSecretChars) {
		return nil, fmt.Errorf("%w: it needs the name workspace reports it under and a value of at least %d characters, which the contract hides (§6.4)", ErrBadSecret, MinSecretChars)
	}
	connect := func(ctx context.Context) (*sdk.ClientSession, error) {
		client := sdk.NewClient(&sdk.Implementation{Name: "workspace-conformance", Version: opts.Version}, nil)
		return client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: opts.Endpoint, HTTPClient: opts.HTTPClient}, nil)
	}
	session, err := connect(ctx)
	if err != nil {
		if state, ok := notReadyState(ctx, opts); ok {
			return nil, fmt.Errorf("%w: %s says its workspace is %s; wait until its status says ready (GET /control/status?wait=25s), then run the checker again", ErrNotReady, opts.Endpoint, state)
		}
		return nil, fmt.Errorf("%w: %s: %v", ErrUnreachable, opts.Endpoint, err)
	}
	defer session.Close()

	r := &run{session: session, connect: connect, scratch: strings.Trim(opts.Scratch, "/"), id: opts.ID, commits: opts.Commit, extensionBudget: opts.ExtensionBudget}
	if opts.Secret != nil {
		r.secret, r.forms = opts.Secret, secretForms(opts.Secret.Value)
	}
	if r.tools, err = r.list(ctx); err != nil {
		return nil, fmt.Errorf("%w: %s: listing its tools: %v", ErrUnreachable, opts.Endpoint, err)
	}
	if err := checkCalls(r.tools, opts.Calls); err != nil {
		return nil, err
	}
	r.calls = opts.Calls
	report := &Report{Endpoint: opts.Endpoint, Listing: measureListing(r.tools, opts.ExtensionBudget), NotOffered: notOffered(r.tools), Unnamed: unnamedFields(r.tools), Checks: []Check{}}
	for _, t := range r.tools {
		report.Tools = append(report.Tools, t.Name)
	}
	for _, s := range all {
		if len(want) > 0 && !want[s.name] {
			continue
		}
		r.failures = nil
		skip := s.fn(ctx, r)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c := Check{Name: s.name, Rules: s.rules, About: s.about, Failures: r.failures}
		switch {
		case len(r.failures) > 0:
			c.Status = Failed
			report.Failed++
		case skip != "":
			c.Status, c.Reason, c.Failures = Skipped, r.scrub(skip), []string{}
			report.Skipped++
		default:
			c.Status, c.Failures = Passed, []string{}
			report.Passed++
		}
		report.Checks = append(report.Checks, c)
	}
	report.Without = r.without
	report.Left = r.scrub(r.cleanup(ctx))
	return report, nil
}

// run is the state of one run.
type run struct {
	session *sdk.ClientSession
	// connect opens another client, which has cached nothing of the server.
	connect func(context.Context) (*sdk.ClientSession, error)
	scratch string
	// id is the run's own, which every call id it sends begins with.
	id    string
	tools []*sdk.Tool
	// calls are the arguments the general pass was given (Options.Calls).
	calls    map[string][]map[string]any
	failures []string
	// holdSchema is set by the one check that holds results to their schema,
	// so that the others, which write a file only to set a scene, do not each
	// report the same defect.
	holdSchema bool
	// without is what the server says a change does not keep (§10a).
	without []string
	// commits says the run may leave commits in the workspace's repository.
	commits bool
	// extensionBudget is the bound given for the tools that are not the
	// contract's; 0 when none was given.
	extensionBudget int
	// made are the files the run made, to remove when it ends.
	made []string
	// secret is the test secret the run was given, nil for none; forms are
	// it and its encodings; leaks where the run met one of them where the
	// contract says it never is.
	secret *TestSecret
	forms  []secretForm
	leaks  []string
	// extra are forms of a token the run itself made up and supplied with a
	// call (credential.go), which its report holds in no form.
	extra []secretForm
}

// failf records a failure, saying the test secret, wherever the server put
// it, only as what stands for it.
func (r *run) failf(format string, args ...any) {
	r.failures = append(r.failures, r.scrub(fmt.Sprintf(format, args...)))
}

// list reads the whole list of tools, page by page.
func (r *run) list(ctx context.Context) ([]*sdk.Tool, error) {
	return listTools(ctx, r.session)
}

func listTools(ctx context.Context, session *sdk.ClientSession) ([]*sdk.Tool, error) {
	var tools []*sdk.Tool
	cursor := ""
	for range 1000 {
		res, err := session.ListTools(ctx, &sdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		tools = append(tools, res.Tools...)
		if res.NextCursor == "" {
			return tools, nil
		}
		cursor = res.NextCursor
	}
	return nil, errors.New("the list of tools did not end after 1,000 pages")
}

func (r *run) tool(name string) *sdk.Tool {
	for _, t := range r.tools {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// need returns a reason to skip when the server lacks one of the tools.
func (r *run) need(names ...string) string {
	var missing []string
	for _, n := range names {
		if r.tool(n) == nil {
			missing = append(missing, n)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return "the server does not list " + strings.Join(missing, ", ")
}

// answer is one call's result, read off the wire.
type answer struct {
	isError    bool
	text       string
	hasText    bool
	structured any
	raw        json.RawMessage
	// meta is the result's `_meta`.
	meta map[string]any
}

func (r *run) call(ctx context.Context, name string, args map[string]any) (*answer, error) {
	return r.callMeta(ctx, name, args, nil)
}

// callMeta is call with a `_meta` of the caller's on the call.
func (r *run) callMeta(ctx context.Context, name string, args, meta map[string]any) (*answer, error) {
	res, err := r.session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args, Meta: meta})
	if err != nil {
		return nil, err
	}
	return r.answered(name, args, res)
}

// answered is a call's result read off the wire, and what the run keeps of
// it: the files a write, a patch or a change left, to remove at the end. It
// is called on the run's own goroutine, for a call made on another.
func (r *run) answered(name string, args map[string]any, res *sdk.CallToolResult) (*answer, error) {
	a := &answer{isError: res.IsError, meta: res.Meta}
	if p, _ := args["path"].(string); name == "write" && !res.IsError && !slices.Contains(r.made, p) {
		r.made = append(r.made, p)
	}
	for _, c := range res.Content {
		if t, ok := c.(*sdk.TextContent); ok {
			a.text, a.hasText = t.Text, true
			break
		}
	}
	if res.StructuredContent != nil {
		raw, err := json.Marshal(res.StructuredContent)
		if err != nil {
			return nil, err
		}
		a.raw = raw
		if err := json.Unmarshal(raw, &a.structured); err != nil {
			return nil, err
		}
	}
	if (name == "patch" || name == "change") && !res.IsError {
		r.patched(a)
	}
	r.lookFor(name, a)
	return a, nil
}

// result calls a tool and expects a result, not a refusal. It records a failure
// and returns nil otherwise. Rule 5.2 is held where holdSchema is set.
func (r *run) result(ctx context.Context, name string, args map[string]any) map[string]any {
	obj, _ := r.resultMeta(ctx, name, args, nil)
	return obj
}

// resultMeta is result with a `_meta` of the caller's on the call, and
// whether the result's `_meta` marks it a repeat (§3.7).
func (r *run) resultMeta(ctx context.Context, name string, args, meta map[string]any) (map[string]any, bool) {
	obj, a := r.resultOf(ctx, name, args, meta)
	return obj, a != nil && a.meta[contract.MetaRepeated] == true
}

func (r *run) resultOf(ctx context.Context, name string, args, meta map[string]any) (map[string]any, *answer) {
	a, err := r.callMeta(ctx, name, args, meta)
	if err != nil {
		r.failf("%s%s: the call failed at the protocol: %v", name, show(args), err)
		return nil, nil
	}
	if a.isError {
		r.failf("%s%s: expected a result, got a refusal: %s", name, show(args), oneLine(a.text))
		return nil, nil
	}
	if r.holdSchema {
		r.holdToSchema(name, args, a)
	}
	form := r.textForm(name)
	if form != nil && a.structured != nil && r.holdSchema {
		r.failf("%s%s: the tool lists no result schema, so its result is the contract's text form, and it sent a structured part beside it", name, show(args))
	}
	if form != nil && a.structured == nil && a.hasText {
		// one of the contract's four tools whose result is text alone: the
		// header's facts and the text are the result
		obj, err := form.ParseText(a.text)
		if err != nil {
			r.failf("%s%s: the result is neither structured nor the contract's text form: %v", name, show(args), err)
			return nil, nil
		}
		if def, ok := contract.Def(name); ok && r.holdSchema {
			r.fits(name, args, obj, def.Output, "the contract's schema")
		}
		return obj, a
	}
	obj, ok := a.structured.(map[string]any)
	if !ok {
		r.failf("%s%s: the result has no structured part that is an object", name, show(args))
		return nil, nil
	}
	return obj, a
}

// textForm is the contract's text form for a tool the server lists without a
// result schema, nil for any other tool.
func (r *run) textForm(name string) *tool.TextForm {
	if t := r.tool(name); t == nil || t.OutputSchema != nil {
		return nil
	}
	return contract.TextForm(name)
}

// holdToSchema checks rule 5.2 on one result: a structured part that fits the
// declared schema, and text that is the same JSON.
func (r *run) holdToSchema(name string, args map[string]any, a *answer) {
	t := r.tool(name)
	if t == nil || t.OutputSchema == nil {
		return // ToolsAreDeclared reports a missing schema
	}
	if a.structured == nil {
		r.failf("%s%s: the tool declares a result schema and the result has no structured part", name, show(args))
		return
	}
	// A server publishes its result schemas open, so that a client holding an
	// older list takes a result that gained a field (rule 5.2a). A tool under
	// the contract's name is held to the contract's schema, which is closed,
	// whatever it published (ToolsAreDeclared compares the two); any other
	// tool is held to what it published, closed again: a field nobody
	// declared is a failure here, as it is in the server.
	if def, ok := contract.Def(name); ok {
		r.fits(name, args, a.structured, def.Output, "the contract's schema")
	} else {
		r.fits(name, args, a.structured, closed(t.OutputSchema), "the declared schema")
	}
	if !a.hasText {
		r.failf("%s%s: the result has no text content beside its structured part, so a client that reads only text gets nothing", name, show(args))
		return
	}
	var fromText any
	if err := json.Unmarshal([]byte(a.text), &fromText); err != nil {
		r.failf("%s%s: the text content is not the result's JSON: %v", name, show(args), err)
		return
	}
	if !sameJSON(fromText, a.structured) {
		r.failf("%s%s: the text content and the structured part are different data", name, show(args))
	}
}

// fits holds one result to a schema, said in a failure as held.
func (r *run) fits(name string, args map[string]any, result, schema any, held string) {
	resolved, err := resolveSchema(schema)
	if err != nil {
		return // ToolsAreDeclared reports a schema that does not resolve
	}
	if err := resolved.Validate(result); err != nil {
		r.failf("%s%s: the result does not fit %s, closed to the fields it names: %v", name, show(args), held, err)
	}
}

func (r *run) path(name string) string { return r.scratch + "/" + name }

// callID is the id of the run's call for what, its own: no other run's.
func (r *run) callID(what string) map[string]any {
	return map[string]any{contract.MetaCall: "conformance-" + r.id + "-" + what}
}

// cleanup removes what the run made, by name, through the server's own
// shell: each file, then each directory it made once it is empty. It
// removes nothing by a recursive delete, which a workspace may hold for a
// person's approval and which could take what the run did not make. It
// answers what is left and why, "" when nothing is.
func (r *run) cleanup(ctx context.Context) string {
	if len(r.made) == 0 {
		return ""
	}
	if r.tool("shell") == nil {
		if r.tool("change") != nil && (r.tool("stat") != nil || r.tool("read") != nil) {
			return r.cleanupByChange(ctx)
		}
		if r.tool("patch") != nil {
			return r.cleanupByPatch(ctx)
		}
		return fmt.Sprintf("the server lists no shell, so the %d files the run wrote stay under %s", len(r.made), r.scratch)
	}
	dirs := map[string]bool{r.scratch: true}
	var files []string
	for _, f := range r.made {
		files = append(files, shellQuote(f))
		for d := path.Dir(f); len(d) > len(r.scratch) && strings.HasPrefix(d, r.scratch+"/"); d = path.Dir(d) {
			dirs[d] = true
		}
	}
	var deepest []string
	for d := range dirs {
		deepest = append(deepest, d)
	}
	sort.Slice(deepest, func(i, j int) bool {
		if len(deepest[i]) != len(deepest[j]) {
			return len(deepest[i]) > len(deepest[j])
		}
		return deepest[i] < deepest[j]
	})
	for i, d := range deepest {
		deepest[i] = shellQuote(d)
	}
	command := "rm -f -- " + strings.Join(files, " ") + "; rmdir -- " + strings.Join(deepest, " ") + "; test ! -e " + shellQuote(r.scratch)
	a, err := r.call(ctx, "shell", map[string]any{"command": command})
	switch {
	case err != nil:
		return fmt.Sprintf("the run's files under %s could not be removed: %v", r.scratch, err)
	case a.isError:
		return fmt.Sprintf("the run's files under %s could not be removed: %s", r.scratch, oneLine(a.text))
	}
	sh, _ := a.structured.(map[string]any)
	if form := r.textForm("shell"); form != nil && a.structured == nil {
		sh, _ = form.ParseText(a.text)
	}
	if exit, has := sh["exit"]; has && number(exit) != 0 {
		out, _ := sh["output"].(string)
		return fmt.Sprintf("the run's directory %s is still there after its files were removed: %s", r.scratch, oneLine(out))
	}
	return ""
}

func resolveSchema(schema any) (*jsonschema.Resolved, error) {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return s.Resolve(nil)
}

// closed is a published schema with every object that names its properties
// taking no others; the schema as it is where it is not an object.
func closed(schema any) any {
	raw, err := json.Marshal(schema)
	if err != nil {
		return schema
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return schema
	}
	return tool.Closed(m)
}

func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

func show(args map[string]any) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		v := fmt.Sprint(args[k])
		if len(v) > 40 {
			v = v[:40] + "…"
		}
		parts = append(parts, k+"="+oneLine(v))
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func oneLine(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " | ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// notReadyState asks the endpoint what a client's first request would be
// answered, and says whether it is the answer of a server whose workspace is
// not placed: 503, JSON, the code unavailable.workspace_not_ready and a
// state. The state is the server's word and is shown as one word.
func notReadyState(ctx context.Context, opts Options) (string, bool) {
	client := opts.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, opts.Endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		return "", false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		return "", false
	}
	var body struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil || json.Unmarshal(raw, &body) != nil || body.Code != "unavailable.workspace_not_ready" || body.State == "" {
		return "", false
	}
	for _, r := range body.State {
		if r < 'a' || r > 'z' {
			return "unknown", true
		}
	}
	return body.State, true
}
