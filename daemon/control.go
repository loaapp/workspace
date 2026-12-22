package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/tool"
)

// The control routes (docs/serve.md, "Control routes"): what an embedder asks
// of the daemon beside the tools, on the listener the tools are on and behind
// the same token (and, in a container, the same Host check, both made before
// a route is reached). They are not tools: a model never sees one, no listing
// names one, and the contract does not know them. Each is a POST of a JSON
// body that answers JSON, a refusal in the contract's fields (code, reason,
// now, next, retry).
//
// A secret is never in a URL: a route takes no query but the one it names
// (status takes wait). What a body carries is never logged, never answered,
// never written. The daemon's record of a route holds the route, the
// milliseconds, the status and the refusal's code.

// controlPrefix is where the routes are.
const controlPrefix = "/control/"

// controlRoute is one route: its path, the method it takes, the query keys it
// takes (none: a query is refused), and the handler, which answers the
// status and the body, and the code of the refusal when it is one.
type controlRoute struct {
	path   string
	method string
	query  []string
	handle func(ctx context.Context, w http.ResponseWriter, r *http.Request) (status int, body any, code string)
}

// controlRoutes are the routes.
func (d *Daemon) controlRoutes() []controlRoute {
	return []controlRoute{
		{path: controlPrefix + "save", method: http.MethodPost, handle: d.saveRoute},
		{path: controlPrefix + "setup", method: http.MethodPut, handle: d.setupRoute},
		{path: controlPrefix + "status", method: http.MethodGet, query: []string{"wait"}, handle: d.statusRoute},
	}
}

// isControl says the request is for a control route, whether there is one by
// that name or not.
func isControl(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, controlPrefix) || r.URL.Path == strings.TrimSuffix(controlPrefix, "/")
}

// serveControl answers a request for a control route. It runs after the
// token and the Host were checked.
func (d *Daemon) serveControl(w http.ResponseWriter, r *http.Request) {
	began := d.deps.Clock.Now()
	route := "unknown"
	status, code := 0, ""
	defer func() {
		attrs := []any{slog.String("route", route), slog.Int64("ms", d.deps.Clock.Now().Sub(began).Milliseconds()), slog.Int("status", status)}
		if code != "" {
			attrs = append(attrs, slog.String("refused", code))
		}
		d.log.Info("control", attrs...)
	}()
	var found *controlRoute
	for _, c := range d.controlRoutes() {
		if c.path == r.URL.Path {
			c := c
			found, route = &c, c.path
		}
	}
	var body any
	switch {
	case found == nil:
		status, code = http.StatusNotFound, "not_found.route"
		body = controlRefusal(code, "this workspace has no such control route", "nothing was done", "use a route that docs/serve.md lists", tool.RetryNo, nil)
	case r.Method != found.method:
		w.Header().Set("Allow", found.method)
		status, code = http.StatusMethodNotAllowed, "req.invalid.params"
		body = controlRefusal(code, "this control route takes a "+found.method, "nothing was done", "send the request as a "+found.method+found.shape(), tool.RetryNo, nil)
	case !found.takesQuery(r):
		// a credential is never in a URL, and nothing of the query is said back
		status, code = http.StatusBadRequest, "req.invalid.params"
		reason, next := "a control route takes no query: what it needs is in its JSON body", "send the request again with no query"
		if len(found.query) > 0 {
			reason, next = "this control route takes only the query "+strings.Join(found.query, ", "), "send the request again with no other query"
		}
		body = controlRefusal(code, reason, "nothing was done", next, tool.RetryNo, map[string]any{"field": "query"})
	default:
		ctx, cancel := context.WithTimeout(r.Context(), d.cfg.CallBound)
		defer cancel()
		status, body, code = found.handle(ctx, w, r)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		status, code = http.StatusInternalServerError, contract.CodeInternal
		raw, _ = json.Marshal(controlRefusal(code, "the answer could not be written", "what was asked may have been done", "ask the workspace's owner", tool.RetryNo, nil))
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// shape says what a route's request is, after its method.
func (c controlRoute) shape() string {
	if c.method == http.MethodGet {
		return ""
	}
	return " with a JSON body"
}

// takesQuery says the request's query holds only keys the route takes. Its
// values are never looked at here and never said back.
func (c controlRoute) takesQuery(r *http.Request) bool {
	if r.URL.RawQuery == "" {
		return true
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return false
	}
	for k := range values {
		if !slices.Contains(c.query, k) {
			return false
		}
	}
	return true
}

// controlRefusal is a refusal as a control route answers it.
func controlRefusal(code, reason, now, next, retry string, details map[string]any) *tool.Refusal {
	return &tool.Refusal{Code: code, Reason: reason, Now: now, Next: next, Retry: retry, Details: details}
}

// statusOf is the HTTP status of a refusal's code: the transport's word for
// the same thing the code says.
func statusOf(code string) int {
	switch {
	case strings.HasPrefix(code, "req."):
		return http.StatusBadRequest
	case strings.HasPrefix(code, "needs."), code == contract.CodeCredentialUnavailable:
		return http.StatusPreconditionFailed
	case strings.HasPrefix(code, "unavailable."):
		return http.StatusServiceUnavailable
	case strings.HasPrefix(code, "conflict."):
		return http.StatusConflict
	case strings.HasPrefix(code, "auth."):
		return http.StatusUnprocessableEntity
	case strings.HasPrefix(code, "not_found."):
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

// ---- save ---------------------------------------------------------------------------------------

// maxSaveReason is the longest reason a save is given: it is a line of a
// commit's message.
const maxSaveReason = 200

// saveRequest is the body of POST /control/save.
type saveRequest struct {
	Reason     *string         `json:"reason"`
	Credential json.RawMessage `json:"credential"`
}

// saveLeftOut is a path a save did not carry.
type saveLeftOut struct {
	Path   string `json:"path"`
	Change string `json:"change"`
	Why    string `json:"why"`
}

// saveResult is the answer of a save, and, beside a refusal, what the save
// did before it was refused.
type saveResult struct {
	Saved       bool   `json:"saved"`
	BranchSaved bool   `json:"branch_saved"`
	Branch      string `json:"branch"`
	// SaveBranch is the ref the save went to where the workspace has one (its
	// setup's save_branch), and then BranchSaved and Pushed speak of it; absent
	// where the save went to Branch.
	SaveBranch string        `json:"save_branch,omitempty"`
	Head       string        `json:"head"`
	Checkpoint bool          `json:"checkpoint"`
	Pushed     bool          `json:"pushed"`
	LeftOut    []saveLeftOut `json:"left_out"`
	// LeftOutHidden is how many paths were left out that the owner hides from
	// reading: never named, here or anywhere
	LeftOutHidden int      `json:"left_out_hidden"`
	LeftOutTotal  int      `json:"left_out_total"`
	NotSaved      []string `json:"not_saved"`
	// ChangedDuring is how many paths changed after the checkpoint
	ChangedDuring int `json:"changed_during,omitempty"`
}

// saveRefusal is a refusal with what the save did.
type saveRefusal struct {
	tool.Refusal
	Result *saveResult `json:"result,omitempty"`
}

// saveRoute is POST /control/save: commit what the tree holds and push the
// workspace's branch (engine.Save). The credential for the push is in the
// body where the daemon takes the caller's (git.caller_credential), judged as
// a tool call's is; where the daemon holds its own, a credential in the body
// is refused.
func (d *Daemon) saveRoute(ctx context.Context, w http.ResponseWriter, r *http.Request) (int, any, string) {
	bad := func(field, kind, reason, next string) (int, any, string) {
		code := contract.CodeParams
		return http.StatusBadRequest, controlRefusal(code, reason, "nothing was done", next, tool.RetryNo, map[string]any{"field": field, "kind": kind}), code
	}
	var req saveRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	// what the decoder says holds a name from the body, so it is not said back
	if err := dec.Decode(&req); err != nil || dec.More() {
		return bad("body", "format", "the body is not a JSON object with only `reason` and `credential` in it",
			"send {\"reason\": \"<a line>\", \"credential\": {remote, token, operations, expires_at}}")
	}
	reason := "a save"
	if req.Reason != nil {
		reason = *req.Reason
		if reason == "" || len(reason) > maxSaveReason || strings.IndexFunc(reason, func(r rune) bool { return unicode.IsControl(r) }) >= 0 {
			return bad("reason", "format", fmt.Sprintf("the reason is a line of text of at most %d bytes, with no line break", maxSaveReason),
				"send the save again with a reason that is one line, or none")
		}
	}

	var token string
	if present := len(bytes.TrimSpace(req.Credential)) > 0 && string(bytes.TrimSpace(req.Credential)) != "null"; present {
		if !d.cfg.Git.CallerCredential {
			return bad("credential", "not_taken", "this workspace uses the credential its own configuration names, and takes none in a save's body",
				"send the save again with no `credential`")
		}
		var raw any
		if err := json.Unmarshal(req.Credential, &raw); err != nil {
			return bad("credential", "format", "the credential is not JSON", "send the save again with `credential` as an object {remote, token, operations, expires_at}")
		}
		call, ref := tool.NewCall("save", map[string]any{tool.MetaCredential: raw})
		if ref != nil {
			return d.credentialRefusal(ref, "the save")
		}
		if c, ok := call.CallerCredential(); ok {
			token = c.Token
		}
		ctx = tool.WithCall(ctx, call)
	}

	if v := d.setup.view(); v.State != stateReady {
		// nothing is placed, or the proof is not made: there is nothing to save
		ref := d.notReadyRefusal(v)
		return statusOf(ref.Code), ref, ref.Code
	}
	res, err := d.eng().Save(ctx, reason)
	out := d.saveResult(res)
	if err == nil {
		return http.StatusOK, d.scrubbed(out, token), ""
	}
	ref := d.saveFailure(err, res)
	return statusOf(ref.Code), d.scrubbed(&saveRefusal{Refusal: *ref, Result: out}, token), ref.Code
}

// scrubbed is v with the credential the request carried gone from it, in
// the forms git's own output may have taken: a last net, since nothing the
// route says is made from it.
func (d *Daemon) scrubbed(v any, token string) any {
	if token == "" {
		return v
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	for _, form := range []string{token, base64.StdEncoding.EncodeToString([]byte(token)), url.QueryEscape(token)} {
		raw = bytes.ReplaceAll(raw, []byte(form), []byte("[credential]"))
	}
	return json.RawMessage(raw)
}

// routeWords says a credential's refusal as it is for a route: the words
// that were for a tool call's `_meta` say the request's credential.
var routeWords = strings.NewReplacer(
	"(`_meta`, "+tool.MetaCredential+")", "",
	"the call's credential", "the request's credential",
	"the credential on the call", "the credential in the request",
	tool.CredentialField, "credential",
	"`_meta`", "the request",
)

// credentialRefusal is a credential that does not fit, as the route says it
// (a refusal of tool.NewCall, with a tool call's words taken out).
func (d *Daemon) credentialRefusal(ref *tool.Refusal, again string) (int, any, string) {
	details := map[string]any{}
	if f, ok := ref.Details["field"].(string); ok {
		details["field"] = routeWords.Replace(f)
	}
	return http.StatusBadRequest, controlRefusal(contract.CodeParams, routeWords.Replace(ref.Reason), "nothing was done",
		"send "+again+" again with `credential` as an object {remote, token, operations, expires_at} that fits, or without it", tool.RetryNo, details), contract.CodeParams
}

// saveResult is what a save did, as the route says it.
func (d *Daemon) saveResult(res engine.SaveResult) *saveResult {
	out := &saveResult{Saved: res.Saved, BranchSaved: res.BranchSaved, Branch: res.Branch, SaveBranch: res.SaveBranch, Head: res.Head, Checkpoint: res.Checkpoint, Pushed: res.Pushed,
		LeftOut: []saveLeftOut{}, LeftOutHidden: res.LeftOutHidden, LeftOutTotal: res.LeftOutTotal, NotSaved: []string{}}
	for _, c := range res.LeftOut {
		out.LeftOut = append(out.LeftOut, saveLeftOut{Path: c.Path, Change: c.Change, Why: c.Why})
		out.NotSaved = append(out.NotSaved, fmt.Sprintf("%s (%s): %s", c.Path, c.Change, c.Why))
	}
	if res.LeftOutHidden > 0 {
		out.NotSaved = append(out.NotSaved, fmt.Sprintf("%d path(s) the owner hides from reading were left out: no answer names such a path", res.LeftOutHidden))
	}
	if more := res.LeftOutTotal - res.LeftOutHidden - len(res.LeftOut); more > 0 {
		out.NotSaved = append(out.NotSaved, fmt.Sprintf("and %d more protected paths left out, which this answer does not name", more))
	}
	if res.ChangedDuring > 0 {
		out.ChangedDuring = res.ChangedDuring
		out.NotSaved = append(out.NotSaved, fmt.Sprintf("%d path(s) changed in the tree while the save was being made, and are not on the remote", res.ChangedDuring))
	}
	if res.CheckpointErr != nil {
		out.NotSaved = append(out.NotSaved, "what the tree holds that no commit has: the checkpoint could not be made ("+fault.CodeOf(res.CheckpointErr)+")")
	}
	if !res.BranchSaved && !res.Pushed && res.Head != "" {
		out.NotSaved = append(out.NotSaved, "the workspace's commits, up to "+res.Head+", are not on the remote")
	}
	out.NotSaved = append(out.NotSaved, engine.SaveNeverTravels()...)
	return out
}

// saveFailure is the refusal a save's error is, by what the save had done.
func (d *Daemon) saveFailure(err error, res engine.SaveResult) *tool.Refusal {
	e := fault.As(err)
	if e == nil {
		e = fault.Internal("the save failed", err)
	}
	kept := "nothing was committed or sent"
	if res.Head != "" {
		kept = "the workspace's commits are kept, at " + res.Head + ", and nothing more was sent"
		if res.Pushed {
			kept = "the workspace's commits up to " + res.Head + " were sent, and the rest is kept in the workspace"
		}
	}
	caller := d.cfg.Git.CallerCredential
	sendAgain := "send the save again with `credential` as an object {remote, token, operations including git_push, expires_at}, made for this workspace's remote"
	switch e.Code {
	case engine.CodeNoRemote:
		return controlRefusal(contract.CodeNoRemote, "this workspace has no remote to save to", "nothing was committed or sent",
			"ask the workspace's owner to name a remote in the configuration (git.remote)", tool.RetryNo, nil)
	case engine.CodeCredential, gitws.CodeCredentialRefused, gitws.CodeCallerCredentialMissing:
		reason, next := "this workspace has no credential for its remote, or the remote refused the one it has", "ask the workspace's owner to give the workspace a credential for its remote, or to renew it"
		if caller {
			reason, next = "the remote asked for a credential and the request carried none that it accepts", sendAgain
		}
		return controlRefusal(contract.CodeNeedsCredential, reason, kept, next, tool.RetryNo, nil)
	case gitws.CodeCallerCredentialInvalid, gitws.CodeCallerCredentialExpired:
		return callerFault(e, "the save")
	case gitws.CodePush, gitws.CodeFetch:
		return controlRefusal(contract.CodeNoRemote, "the remote could not be reached", kept, "send the save again shortly", tool.RetryYes, nil)
	case gitws.CodeUnavailable:
		return controlRefusal(contract.CodeNoGit, "git cannot be run on this machine", kept, "ask the workspace's owner to install git", tool.RetryNo, nil)
	case gitws.CodePushRejected:
		now := kept + "; nothing was merged, rebased or forced"
		details := map[string]any{"local_head": res.Head}
		if dv := res.Diverged; dv != nil {
			apart := "how far apart they stand is not known: the remote's commit is not in this workspace, and a save fetches nothing"
			details["remote_head"] = dv.RemoteHead
			if dv.Known {
				apart = fmt.Sprintf("%d ahead, %d behind", dv.Ahead, dv.Behind)
				details["ahead"], details["behind"] = dv.Ahead, dv.Behind
			}
			now = fmt.Sprintf("the remote's branch %s is at %s and this workspace's is at %s: %s; %s",
				res.Branch, dv.RemoteHead, res.Head, apart, kept+"; nothing was merged, rebased or forced")
		}
		return controlRefusal(contract.CodeGit, "the remote's branch has commits this workspace lacks, and a save never forces", now,
			"ask the workspace's owner to bring the two together; a save does not merge or rebase", tool.RetryNo, details)
	case gitws.CodeProtected:
		// the protected paths are named; a path the owner hides is counted, never named
		protected, _, _ := gitws.ProtectedIn(err)
		hidden := gitws.HiddenIn(err)
		var names []string
		var listed []any
		for _, c := range protected {
			names = append(names, c.Path+" (protected, "+c.Change+")")
			listed = append(listed, map[string]any{"path": c.Path, "change": c.Change, "kind": "protected"})
		}
		if hidden > 0 {
			names = append(names, fmt.Sprintf("%d path(s) the owner hides from reading", hidden))
		}
		return controlRefusal(contract.CodeForbiddenWrite, "the commits to be sent carry paths the engine never sends: "+strings.Join(names, ", "), kept,
			"ask the workspace's owner to push this branch, or to put these paths back as the remote has them: a save does not rewrite a commit", tool.RetryNo,
			map[string]any{"paths": listed, "hidden_total": hidden})
	case engine.CodeClosed:
		return controlRefusal(contract.CodeBusy, "the workspace is closing", "nothing was committed or sent", "start the workspace again before saving it", tool.RetryNo, nil)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return controlRefusal(contract.CodeBusy, "the save did not finish in time", kept+"; what was committed stays committed", "send the save again", tool.RetryYes, nil)
	case strings.HasPrefix(e.Code, "conflict."), strings.HasPrefix(e.Code, "unavailable."):
		retry := tool.RetryNo
		if e.Retryable {
			retry = tool.RetryYes
		}
		return controlRefusal(contract.CodeGit, e.Reason, kept, "put right what the reason says, then send the save again", retry, nil)
	}
	return controlRefusal(contract.CodeInternal, "the save failed in a way the daemon does not say", kept, "ask the workspace's owner to read the daemon's log", tool.RetryYes, nil)
}

// callerFault is a credential the daemon judged and refused, as a route says
// it: the part that is wrong named by its field, what would fit, and, for one
// that has ended, that a fresh one is sent. again says the request that is to
// be sent again ("the save", "the setup").
func callerFault(e *fault.Error, again string) *tool.Refusal {
	if e.Code == gitws.CodeCallerCredentialExpired {
		return controlRefusal(contract.CodeCredentialUnavailable, routeWords.Replace(e.Reason), "nothing was done",
			"send "+again+" again with a fresh credential, made after this one ended", tool.RetryYes, nil)
	}
	details := map[string]any{}
	next := "send " + again + " again with `credential` corrected, or without one"
	for _, dt := range e.Details[:min(1, len(e.Details))] {
		details["field"] = routeWords.Replace(dt.Field)
		switch dt.Code {
		case "remote":
			next = "send " + again + " again with a credential made for this workspace's remote"
		case "operation":
			next = "send " + again + " again with a credential whose operations include the one it is for"
		case "too_long":
			next = "send " + again + " again with a credential that ends sooner"
		}
	}
	return controlRefusal(contract.CodeParams, routeWords.Replace(e.Reason), "nothing was done", next, tool.RetryNo, details)
}
