package gitws

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/loaapp/workspace/engine/fault"
)

// The gated operations (docs/decisions/git-credential.md): a fetch and a
// push that talk to one remote, named by whoever configured the workspace
// and never read from the repository, with a credential that reaches git
// only when git asks for it and only for that remote.

// The codes of the gated operations.
const (
	// CodeCredentialRefused: the remote asked for a credential and there
	// was none, or it refused the one it was given.
	CodeCredentialRefused = "needs.git_credential"
	// The codes of a credential the caller supplied with the call, which
	// an embedder's credential source answers with
	// (docs/decisions/caller-credential.md): one that is not for this
	// remote or this operation, or lasts too long, or is not taken here;
	// one that has ended; and none, when the remote asked for one.
	CodeCallerCredentialInvalid = "req.invalid.caller_credential"
	CodeCallerCredentialExpired = "unavailable.caller_credential"
	CodeCallerCredentialMissing = "needs.caller_credential"
	// CodePushRejected: the remote refused the push for a reason the caller
	// can act on (its branch has moved).
	CodePushRejected = "conflict.git_push_rejected"
	// CodeSteered: the repository's own configuration sets a key that would
	// steer where a gated operation goes or what it carries.
	CodeSteered = "conflict.git_config"
	// CodeNoBranch: the tree is on no branch, so there is nothing to push.
	CodeNoBranch = "conflict.git_detached"
)

// The operations a gated path says to its credential source, by the names
// of the tools that make them (docs/workspace-1.md §6.5).
const (
	OperationFetch = "git_fetch"
	OperationPush  = "git_push"
)

type operationKey struct{}

// WithOperation is ctx saying that the operation op is what asks. The
// gated operations set it themselves, so that a Remote's Credential can
// answer by the operation it is asked for; an embedder that runs a check
// before an operation (engine.Remote.Before) sets it the same way.
func WithOperation(ctx context.Context, op string) context.Context {
	return context.WithValue(ctx, operationKey{}, op)
}

// OperationOf is the operation a gated path is asking a credential for,
// "" in a context that none has been through.
func OperationOf(ctx context.Context) string {
	op, _ := ctx.Value(operationKey{}).(string)
	return op
}

// Remote is the one remote a gated operation talks to.
type Remote struct {
	// URL is the remote: https, with no user in it. PlainHTTP lets it be
	// http on a loopback address, which is for a test's own server and is
	// never an owner's setting.
	URL       string
	PlainHTTP bool
	// Credential answers the credential for this operation, when git asks
	// for one: a token, or user:token. Nil, or an empty answer: none. The
	// context says the operation (OperationOf). An error that carries a
	// code of its own (fault.As) is what a remote that then refuses the
	// operation for want of a credential is answered with, in place of
	// git's words; any other error is no credential.
	//
	// This is the func seam of docs/decisions/secrets.md §3: where that
	// page's Source.Secret(ctx, Need) is built, this is its adapter, a
	// Need for this remote and OperationOf(ctx), and its answer's token.
	Credential func(ctx context.Context) (string, error)
}

// Valid says whether the remote is one a gated operation may talk to.
func (r Remote) Valid() error {
	u, err := url.Parse(r.URL)
	switch {
	case err != nil || u.Host == "":
		return fault.Invalid(fmt.Sprintf("the remote %q is not a URL", r.URL), fault.FieldDetail("remote", "format", "https://host/path"))
	case u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(r.URL, "=\x00\n\r \t"):
		// the URL is part of a configuration key on git's command line
		return fault.Invalid(fmt.Sprintf("the remote %q has a query, a fragment, a space or an equals sign", r.URL), fault.FieldDetail("remote", "format", "https://host/path"))
	case u.User != nil:
		return fault.Invalid("the remote's URL carries a user or a password; a credential is never in a URL", fault.FieldDetail("remote", "format", "a URL with no user"))
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && r.PlainHTTP && isLoopbackHost(u.Hostname()):
		return nil
	}
	return fault.Invalid(fmt.Sprintf("the remote %q is not https", r.URL), fault.FieldDetail("remote", "format", "an https URL"))
}

func isLoopbackHost(h string) bool { return h == "127.0.0.1" || h == "::1" || h == "localhost" }

// steers says whether a key of a repository's own configuration would
// steer a gated operation: where it goes, through what, with what added, who
// is asked for a credential, or what program git runs while it holds the
// run's pipes. A repository that sets one is not fetched from or pushed to;
// the key is named, and its owner removes it. It is a second hold: the
// first is that no command can write the repository's configuration.
func steers(key string) bool {
	for _, section := range []string{"url.", "http.", "credential.", "include.", "includeif.", "protocol.", "ssh.", "gpg."} {
		if strings.HasPrefix(key, section) {
			return true
		}
	}
	switch key {
	case "core.sshcommand", "core.gitproxy", "core.askpass", "core.alternaterefscommand", "push.gpgsign":
		return true
	case "extensions.partialclone":
		// a partial clone fetches the objects it lacks from a remote of
		// its own, by itself, in the middle of a push or a fetch
		return true
	}
	if strings.HasPrefix(key, "remote.") {
		for _, name := range []string{".pushurl", ".proxy", ".proxyauthmethod", ".uploadpack", ".receivepack", ".vcs", ".promisor", ".partialclonefilter"} {
			if strings.HasSuffix(key, name) {
				return true
			}
		}
	}
	return false
}

// steered is the first steering key the repository's own configuration
// sets, "" when it sets none. The system's and the user's configuration are
// never read by a git this package runs, so only the repository's own
// scopes are looked at, with what they include.
func (g *Git) steered(ctx context.Context, clone string) (string, error) {
	out, err := g.run(ctx, clone, "config", "--list", "--show-scope", "--includes", "-z")
	if err != nil {
		return "", err
	}
	var found []string
	// "<scope> NUL <key> LF <value> NUL", one after another
	parts := strings.Split(out, "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		key, _, _ := strings.Cut(parts[i+1], "\n")
		key = lowerKey(key)
		if (parts[i] == "local" || parts[i] == "worktree") && steers(key) {
			found = append(found, key)
		}
	}
	if len(found) == 0 {
		return "", nil
	}
	sort.Strings(found)
	return found[0], nil
}

// lowerKey is a configuration key as git compares it: its section and its
// variable in lower case, its subsection as written.
func lowerKey(key string) string {
	first, last := strings.Index(key, "."), strings.LastIndex(key, ".")
	if first < 0 {
		return strings.ToLower(key)
	}
	return strings.ToLower(key[:first]) + key[first:last] + strings.ToLower(key[last:])
}

// gated are the arguments every gated git carries before its command, and
// what answers its credential helper. Hooks, the file-system monitor and the
// pager are off for every git this package runs; here redirects are not
// followed either, and the only credential helper is one scoped to the
// remote, which asks for the credential over the run's own pipe.
func (g *Git) gated(ctx context.Context, r Remote) (args []string, ask func() []byte, shown func(string) string, said func() error) {
	scoped := "credential." + r.URL + ".helper"
	args = []string{
		"-c", "http.followRedirects=false",
		"-c", "credential.useHttpPath=true",
		"-c", "credential.helper=", // none of anyone's
		"-c", scoped + "=", // none for this URL but the one that follows
		"-c", scoped + "=" + askHelper,
	}
	var (
		secret string
		mu     sync.Mutex
		failed error
	)
	ask = func() []byte {
		if r.Credential == nil {
			return nil
		}
		s, err := r.Credential(ctx)
		if err != nil && fault.As(err) != nil {
			mu.Lock()
			failed = err
			mu.Unlock()
		}
		s = strings.TrimSpace(s)
		if err != nil || s == "" {
			return nil
		}
		secret = s
		user, pass := "x-access-token", s
		if u, p, ok := strings.Cut(s, ":"); ok && u != "" && p != "" {
			user, pass = u, p
		}
		return []byte("username=" + user + "\npassword=" + pass + "\n")
	}
	// what git printed, with nothing of the credential in it: its text,
	// its token part, and the form it takes in a header
	shown = func(msg string) string {
		return hideCredential(msg, secret)
	}
	// said is the error with a code of its own that the credential's source
	// answered with when git asked, nil when it gave none
	said = func() error {
		mu.Lock()
		defer mu.Unlock()
		return failed
	}
	return args, ask, shown, said
}

// gatedFailure says a gated git's failure as a caller can act on it.
func gatedFailure(op string, res Result, shown func(string) string, said func() error, fallback string) error {
	msg := shown(strings.TrimSpace(string(res.Stderr) + "\n" + string(res.Stdout)))
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "authentication failed"), strings.Contains(low, "could not read username"), strings.Contains(low, "could not read password"),
		strings.Contains(low, "terminal prompts disabled"), strings.Contains(low, "returned error: 401"), strings.Contains(low, "returned error: 403"):
		if err := said(); err != nil {
			// the remote asked and its source could not answer, saying why
			return err
		}
		return fault.New(CodeCredentialRefused, fmt.Sprintf("the remote asked for a credential and the %s did not have one it accepts: %s", op, msg)).WithRetryable(false)
	case strings.Contains(low, "[rejected]"), strings.Contains(low, "non-fast-forward"), strings.Contains(low, "fetch first"), strings.Contains(low, "[remote rejected]"):
		return fault.New(CodePushRejected, "the remote refused the push: "+msg).WithRetryable(false)
	}
	return fault.New(fallback, fmt.Sprintf("the %s did not reach the remote: %s", op, msg))
}

// RefMove is one ref a fetch moved: Old is "" for a ref that is new.
type RefMove struct {
	Ref, Old, New string
}

// Fetched is what a fetch did.
type Fetched struct {
	Remote string
	Moved  []RefMove
}

// FetchFrom fetches the remote's branches into clone's refs/remotes/origin.
// It moves no branch and touches no file.
func (g *Git) FetchFrom(ctx context.Context, clone string, r Remote) (Fetched, error) {
	return g.fetchFrom(WithOperation(ctx, OperationFetch), clone, r)
}

// fetchFrom is FetchFrom; more are arguments a test of this package adds
// after the gated ones, to show what one of them is there for.
func (g *Git) fetchFrom(ctx context.Context, clone string, r Remote, more ...string) (Fetched, error) {
	if err := r.Valid(); err != nil {
		return Fetched{}, err
	}
	if key, err := g.steered(ctx, clone); err != nil {
		return Fetched{}, err
	} else if key != "" {
		return Fetched{}, steeredBy(key)
	}
	// what the remote's branches are here before and after says what
	// moved, whatever this git prints
	before, err := g.remoteRefs(ctx, clone)
	if err != nil {
		return Fetched{}, err
	}
	args, ask, shown, said := g.gated(ctx, r)
	args = append(args, more...)
	args = append(args, "fetch", "-q", "--no-recurse-submodules", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--end-of-options", r.URL, "+refs/heads/*:refs/remotes/origin/*")
	res, err := g.o.Runner.Run(ctx, Cmd{Dir: clone, Args: append(g.overrides(), args...), Env: g.env(), Ask: ask})
	if err != nil {
		if ctx.Err() != nil {
			return Fetched{}, fault.Unavailable("git: fetch", ctx.Err())
		}
		return Fetched{}, fault.New(CodeUnavailable, "git could not run on this node: "+err.Error()).WithRetryable(false)
	}
	if res.Exit != 0 {
		return Fetched{}, gatedFailure("fetch", res, shown, said, CodeFetch)
	}
	after, err := g.remoteRefs(ctx, clone)
	if err != nil {
		return Fetched{}, err
	}
	out := Fetched{Remote: r.URL, Moved: []RefMove{}}
	for ref, now := range after {
		if was := before[ref]; was != now {
			out.Moved = append(out.Moved, RefMove{Ref: ref, Old: was, New: now})
		}
	}
	sort.Slice(out.Moved, func(i, j int) bool { return out.Moved[i].Ref < out.Moved[j].Ref })
	return out, nil
}

// remoteRefs are the refs under refs/remotes/origin with the commit each is
// at.
func (g *Git) remoteRefs(ctx context.Context, clone string) (map[string]string, error) {
	out, err := g.run(ctx, clone, "for-each-ref", "--format=%(objectname) %(refname) %(symref)", "refs/remotes/origin")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		// a ref that only names another (origin/HEAD) moves with it and
		// is not a branch of the remote's
		if f := strings.Fields(line); len(f) == 2 {
			refs[f[1]] = f[0]
		}
	}
	return refs, nil
}

func steeredBy(key string) error {
	return fault.New(CodeSteered, fmt.Sprintf(
		"the repository's own git configuration sets %s, which could send a fetch or a push somewhere else or add to what it carries, so nothing was sent; its owner removes it (git config --unset-all %s) or says why it is there", key, key)).
		WithRetryable(false).WithDetails(fault.Detail{Code: "key", Message: "the key that is set", Value: key})
}

// Pushed is what a push did.
type Pushed struct {
	Remote, Branch, Head string
	// UpToDate says the remote's branch was already at Head.
	UpToDate bool
}

// PushTo pushes the branch clone's tree is on to the branch of the same
// name on the remote, and nothing else. It never forces. It first plans
// the push (PlanPushTo: what the remote has, read from it now by the same
// gated path), and refuses one the plan says the guard refuses (carry.go),
// or one whose remote cannot be read.
func (g *Git) PushTo(ctx context.Context, clone string, r Remote) (Pushed, error) {
	return g.PushToBranch(ctx, clone, r, "")
}

// PushToBranch is PushTo to the branch dest of the remote, not the branch of
// the same name: the commit the tree's branch is at goes to refs/heads/<dest>
// and nowhere else, judged as a push of that branch is (what the remote has
// there is what the plan compares with), never forced. An embedder saves work
// to a ref of its own so that the branch somebody consumes is written only by
// an approved push. dest "" is PushTo.
func (g *Git) PushToBranch(ctx context.Context, clone string, r Remote, dest string) (Pushed, error) {
	ctx = WithOperation(ctx, OperationPush)
	r = askedOnce(r)
	p, err := g.PlanPushToBranch(ctx, clone, r, dest)
	if err != nil {
		return Pushed{}, err
	}
	if p.Refused != nil {
		return Pushed{}, withRemoteHead(p.Refused, p.RemoteHead)
	}
	args, ask, shown, said := g.gated(ctx, r)
	args = append(args, "push", "--porcelain", "--no-recurse-submodules", "--no-signed", "--no-verify", "--end-of-options", r.URL, p.Head+":refs/heads/"+p.Branch) // the commit the plan judged, not the branch as it may since have moved
	res, err := g.o.Runner.Run(ctx, Cmd{Dir: clone, Args: append(g.overrides(), args...), Env: g.env(), Ask: ask})
	if err != nil {
		if ctx.Err() != nil {
			return Pushed{}, fault.Unavailable("git: push", ctx.Err())
		}
		return Pushed{}, fault.New(CodeUnavailable, "git could not run on this node: "+err.Error()).WithRetryable(false)
	}
	if res.Exit != 0 {
		return Pushed{}, withRemoteHead(gatedFailure("push", res, shown, said, CodePush), p.RemoteHead)
	}
	return Pushed{Remote: r.URL, Branch: p.Branch, Head: p.Head, UpToDate: strings.Contains(string(res.Stdout), "[up to date]")}, nil
}

// askedOnce is r with its credential asked for once, however many gits of
// one operation ask: a push reads the remote and then pushes to it.
func askedOnce(r Remote) Remote {
	cred := r.Credential
	if cred == nil {
		return r
	}
	var (
		mu   sync.Mutex
		done bool
		s    string
		err  error
	)
	r.Credential = func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			done = true
			s, err = cred(ctx)
		}
		return s, err
	}
	return r
}

// PlanPushTo is the plan of PushTo (PushPlan): what it would send, judged
// as it judges, without pushing. What the remote has is read by the gated
// path, as the push reads it.
func (g *Git) PlanPushTo(ctx context.Context, clone string, r Remote) (PushPlan, error) {
	return g.PlanPushToBranch(ctx, clone, r, "")
}

// PlanPushToBranch is the plan of PushToBranch: the commit the tree's branch
// is at, judged against what the remote has at refs/heads/<dest> ("": the
// branch of the same name).
func (g *Git) PlanPushToBranch(ctx context.Context, clone string, r Remote, dest string) (PushPlan, error) {
	ctx = WithOperation(ctx, OperationPush)
	if err := r.Valid(); err != nil {
		return PushPlan{}, err
	}
	if key, err := g.steered(ctx, clone); err != nil {
		return PushPlan{}, err
	} else if key != "" {
		return PushPlan{}, steeredBy(key)
	}
	bres, err := g.raw(ctx, clone, g.env(), nil, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return PushPlan{}, err
	}
	branch := strings.TrimSpace(string(bres.Stdout))
	if bres.Exit != 0 || branch == "" {
		return PushPlan{}, fault.New(CodeNoBranch, "the tree is on no branch (its head is detached), so there is no branch to push").WithRetryable(false)
	}
	if err := refArg("branch", branch); err != nil {
		return PushPlan{}, err
	}
	head, err := g.commitOf(ctx, clone, "refs/heads/"+branch)
	if err != nil {
		return PushPlan{}, err
	}
	args, ask, shown, said := g.gated(ctx, r)
	args = append(args, "ls-remote", "--end-of-options", r.URL)
	ls, err := g.o.Runner.Run(ctx, Cmd{Dir: clone, Args: append(g.overrides(), args...), Env: g.env(), Ask: ask})
	if err != nil {
		if ctx.Err() != nil {
			return PushPlan{}, fault.Unavailable("git: ls-remote", ctx.Err())
		}
		return PushPlan{}, fault.New(CodeUnavailable, "git could not run on this node: "+err.Error()).WithRetryable(false)
	}
	if ls.Exit != 0 {
		ferr := gatedFailure("push", ls, shown, said, CodePush)
		if fault.HasCode(ferr, CodePush) {
			return PushPlan{}, fault.New(CodePush, "the push sent nothing: what the remote holds could not be read: "+shown(strings.TrimSpace(string(ls.Stderr)+"\n"+string(ls.Stdout))))
		}
		return PushPlan{}, ferr
	}
	if dest != "" {
		if err := refArg("branch", dest); err != nil {
			return PushPlan{}, err
		}
		branch = dest
	}
	return g.plan(ctx, clone, r.URL, branch, head, remoteTips(string(ls.Stdout)))
}

// ConfigFiles are the files that hold the configuration of the repository
// clone is a tree of, as git says where they are: the repository's own, in
// its common directory, and the tree's own (config.worktree) when it has
// one. None when clone is no repository.
func (g *Git) ConfigFiles(ctx context.Context, clone string) ([]string, error) {
	res, err := g.raw(ctx, clone, g.env(), nil, "rev-parse", "--path-format=absolute", "--git-common-dir", "--git-dir")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	if res.Exit != 0 || len(lines) != 2 {
		return nil, nil
	}
	var out []string
	for _, file := range []string{filepath.Join(strings.TrimSpace(lines[0]), "config"), filepath.Join(strings.TrimSpace(lines[1]), "config.worktree")} {
		if fi, err := os.Stat(file); err == nil && fi.Mode().IsRegular() {
			out = append(out, file)
		}
	}
	return out, nil
}

// DetailRemoteHead is a detail of a CodePushRejected refusal that PushTo
// makes: Value is the commit the remote's branch was at when the push was
// planned, so that a caller can say where the two stand without asking the
// remote again.
const DetailRemoteHead = "remote_head"

// withRemoteHead is err with the remote's head said, when err is a refused
// push and the head is known.
func withRemoteHead(err error, head string) error {
	if e := fault.As(err); e != nil && e.Code == CodePushRejected && head != "" {
		return e.WithDetails(fault.Detail{Code: DetailRemoteHead, Message: "the remote's branch is at", Value: head})
	}
	return err
}

// RemoteHeadOf is the commit a refused push says the remote's branch is at,
// "" where it does not say.
func RemoteHeadOf(err error) string {
	if e := fault.As(err); e != nil {
		for _, d := range e.Details {
			if d.Code == DetailRemoteHead {
				return d.Value
			}
		}
	}
	return ""
}

// Divergence is how a head and another commit stand to one another: Ahead
// commits the head has that other lacks, Behind the other has that the head
// lacks. Known is false where other is not in this repository, which is what
// a remote's commit is until something fetched it: counting needs its
// history, and nothing here fetches.
type Divergence struct {
	RemoteHead    string
	Ahead, Behind int
	Known         bool
}

// DivergenceFrom says how clone's head stands to the commit other, reading
// only what this repository holds: it asks the remote nothing, fetches
// nothing and writes no ref.
func (g *Git) DivergenceFrom(ctx context.Context, clone, other string) (Divergence, error) {
	d := Divergence{RemoteHead: other}
	have, err := g.held(ctx, clone, []string{other})
	if err != nil || len(have) == 0 {
		return d, err
	}
	out, err := g.run(ctx, clone, "rev-list", "--left-right", "--count", "HEAD..."+other)
	if err != nil {
		return d, err
	}
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d\t%d", &d.Ahead, &d.Behind); err != nil {
		return d, fault.Internal("gitws: git's count of how far two commits stand apart could not be read", err)
	}
	d.Known = true
	return d, nil
}
