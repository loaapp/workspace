package gitws

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
)

// Options build a Git.
type Options struct {
	Runner Runner
	// Home is the module's home on the node (--coding-home): mirrors/,
	// clones/ and the module's own hooks and HOME live under it.
	Home string
	// Clock dates every commit.
	Clock Clock
	// PATH is the child's PATH (the node's own, read once at boot by the
	// root; empty: /usr/bin:/bin).
	PATH string
	// CheckpointPrefix begins the message of a checkpoint's commit, which
	// is the prefix and the reason in brackets: a person reads it in their
	// log, so the words are the embedder's. Empty: "checkpoint".
	CheckpointPrefix string
	// SavedRefs is where a checkout keeps the head a branch moved off, as
	// <SavedRefs><branch>/<the head's first 12 characters>. Empty:
	// "refs/workspace/saved/".
	SavedRefs string
	// Protected are the embedder's own protected names, beside the engine's
	// list (files.ProtectedPath), each with why ("": the owner protects it):
	// the names it gives the engine (engine.Config.Protected), so that no
	// commit or push of this Git carries one. The engine's list applies
	// whatever is given here.
	Protected map[string]string
	// Hidden says a path is one the workspace's owner hides from reading
	// (deny_read), which no commit carries and no push sends: it answers
	// the rule that matched. It is required: a Git given none refuses to
	// commit and to push (CodeNoHiddenRule), and a caller that means to hide
	// nothing says so with HidesNothing. The engine makes its own view for
	// each workspace (Hiding).
	Hidden func(rel string) (rule string, ok bool)
}

// Identity is who a commit is by: the session's.
type Identity struct {
	Name  string
	Email string
}

// Credential is a repository's credential as the secret resolver gave it,
// for the one call that needs it: a token ("user:token", or a bare token
// sent as x-access-token) down a pipe when git asks for it, or an SSH private key
// (a PEM block) through a key file that lives for the call alone. The zero
// value is none.
type Credential struct {
	Secret string
}

// Git is the module's git over one home. Safe for concurrent use: the
// operations on one mirror (its fetch, a worktree's creation) are made one
// at a time; a work tree's are its workspace actor's, which makes them one
// at a time itself.
type Git struct {
	o     Options
	hooks string
	home  string
	// ignore is the file of the engine's temporary files (changing.go)
	ignore string

	// hidden says a path is one the workspace's owner hides from reading
	// (deny_read): never committed, never pushed (Hiding, carry.go)
	hidden func(rel string) (rule string, ok bool)

	*shared
}

// shared is what every view of one Git (Hiding) holds in common.
type shared struct {
	mu      sync.Mutex
	mirrors map[string]*sync.Mutex
	// holds are the repositories' hold of their objects (hold.go), by key
	holds map[string]*objectsHold
	// onPruneWait is a test's seam: called when a prune has to wait (hold.go)
	onPruneWait func()
	// tried is done once git's version has been asked (Untried)
	tried sync.Once
}

// Hiding is a view of g that never commits and never pushes a path hidden
// says is one the workspace's owner hides from reading (deny_read: it gives
// the rule that matched): a commit refuses it as it does a protected path, a
// checkpoint leaves it out and names it, and a push is refused for a commit
// that adds, changes or deletes one. The view shares everything else with g.
// An embedder that has a policy makes one view for each workspace, and the
// engine does (engine.Engine.Git).
func (g *Git) Hiding(hidden func(rel string) (rule string, ok bool)) *Git {
	v := *g
	v.hidden = hidden
	return &v
}

// Hides says rel is a path the owner hides from reading. A Git given no rule
// hides none here: it is the commit and the push that fail closed (ready).
func (g *Git) Hides(rel string) bool {
	if g == nil || g.hidden == nil {
		return false
	}
	_, ok := g.hidden(rel)
	return ok
}

// Reveal is files without the ones a model may not be told of, which it
// counts: a file whose path the owner hides from reading, or a rename from or
// to one. A tool that lists files for a model lists what Reveal keeps and
// says how many it did not (a count, never a name).
func (g *Git) Reveal(files []FileStatus) (shown []FileStatus, hidden int) {
	shown = make([]FileStatus, 0, len(files))
	for _, f := range files {
		// the rule everywhere: one for each distinct hidden path involved, so a
		// rename counts the side or sides that are hidden, and the whole entry,
		// which would name the other side, is left out
		n := 0
		if g.Hides(f.Path) {
			n++
		}
		if f.From != "" && g.Hides(f.From) {
			n++
		}
		if n > 0 {
			hidden += n
			continue
		}
		shown = append(shown, f)
	}
	return shown, hidden
}

// CodeDiffListing is a diff whose files could not be told from its numbers.
const CodeDiffListing = "internal.git_diff_listing"

// HidesNothing is the Hidden of a caller that hides no path from git.
func HidesNothing(string) (string, bool) { return "", false }

// CodeNoHiddenRule is a commit or a push of a Git that was given no rule
// for the paths its owner hides: it fails closed, since what it carried
// would leave the machine unjudged.
const CodeNoHiddenRule = "internal.git_hidden_rule"

// ready says the Git has a rule for hidden paths.
func (g *Git) ready() error {
	if g.hidden == nil {
		return fault.New(CodeNoHiddenRule, "gitws: this Git was given no rule for the paths its owner hides (Options.Hidden, or Hiding; HidesNothing says there are none), so it commits and pushes nothing").
			WithRetryable(false)
	}
	return nil
}

// Codes the git side answers.
const (
	CodeUnavailable = "unavailable.git"
	CodeFetch       = "unavailable.git_fetch"
	CodePush        = "unavailable.git_push"
	CodeRefNotFound = "not_found.ref"
	CodeGit         = "internal.git"
)

// New checks o and makes the home's own directories.
func New(o Options) (*Git, error) {
	if o.Runner == nil || o.Clock == nil {
		return nil, fault.Internal("gitws: a runner and a clock are required", nil)
	}
	if !filepath.IsAbs(o.Home) {
		return nil, fault.Internal(fmt.Sprintf("gitws: the home %q is not an absolute path", o.Home), nil)
	}
	if o.PATH == "" {
		o.PATH = "/usr/bin:/bin"
	}
	if o.CheckpointPrefix == "" {
		o.CheckpointPrefix = "checkpoint"
	}
	if o.SavedRefs == "" {
		o.SavedRefs = "refs/workspace/saved/"
	}
	if !strings.HasPrefix(o.SavedRefs, "refs/") || !strings.HasSuffix(o.SavedRefs, "/") {
		return nil, fault.Internal(fmt.Sprintf("gitws: the saved refs %q are not a namespace of refs (refs/<name>/)", o.SavedRefs), nil)
	}
	sh := &shared{mirrors: map[string]*sync.Mutex{}}
	o.Runner = guarded{next: o.Runner, sh: sh}
	g := &Git{o: o, hidden: o.Hidden, hooks: filepath.Join(o.Home, "hooks"), home: filepath.Join(o.Home, "home"), shared: sh, ignore: filepath.Join(o.Home, "ignore")}
	for _, d := range []string{g.hooks, g.home, filepath.Join(o.Home, "mirrors"), filepath.Join(o.Home, "clones"), filepath.Join(o.Home, "tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fault.Internal("gitws: make "+d, err)
		}
	}
	if err := os.WriteFile(g.ignore, []byte(ignored), 0o600); err != nil {
		return nil, fault.Internal("gitws: write "+g.ignore, err)
	}
	// a home made by an earlier build holds a helper that read a token
	// from git's environment; nothing uses it now
	_ = os.RemoveAll(filepath.Join(o.Home, "bin"))
	return g, nil
}

// Home is the module's home.
func (g *Git) Home() string { return g.o.Home }

// env is the child's whole environment: built from scratch, the person's
// configuration and home never read.
func (g *Git) env(extra ...string) []string {
	return append([]string{
		"PATH=" + g.o.PATH, "HOME=" + g.home, "LANG=C", "LC_ALL=C", "TZ=UTC",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat", "PAGER=cat",
	}, extra...)
}

// overrides are the -c flags every call carries: hooks off, no signing,
// no pager or colour, no credential helper of anyone's, no ext transport.
func (g *Git) overrides() []string {
	return []string{
		"-c", "core.hooksPath=" + g.hooks, "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false",
		"-c", "core.fsmonitor=false", "-c", "core.pager=cat", "-c", "color.ui=false", "-c", "advice.detachedHead=false",
		"-c", "init.defaultBranch=main", "-c", "core.quotePath=false", "-c", "protocol.ext.allow=never",
		"-c", "credential.helper=", "-c", "core.autocrlf=false", "-c", "gc.auto=0", "-c", "core.excludesFile=" + g.ignore,
	}
}

// raw runs git in dir; a git that ran answers its exit code.
func (g *Git) raw(ctx context.Context, dir string, env []string, stdin []byte, args ...string) (Result, error) {
	res, err := g.o.Runner.Run(ctx, Cmd{Dir: dir, Args: append(g.overrides(), args...), Env: env, Stdin: stdin})
	if err != nil {
		if ctx.Err() != nil {
			return res, fault.Unavailable("git: "+args[0], ctx.Err())
		}
		return res, fault.New(CodeUnavailable, "git could not run on this node: "+err.Error()).WithRetryable(false)
	}
	return res, nil
}

// run runs git in dir and answers its output; a non-zero exit is
// internal.git with what git said.
func (g *Git) run(ctx context.Context, dir string, args ...string) (string, error) {
	return g.runEnv(ctx, dir, g.env(), args...)
}

func (g *Git) runEnv(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	res, err := g.raw(ctx, dir, env, nil, args...)
	if err != nil {
		return "", err
	}
	if res.Exit != 0 {
		op := args[0]
		for _, arg := range args {
			if !strings.HasPrefix(arg, "-") {
				op = arg // the command, past any option before it
				break
			}
		}
		return "", failed(op, res)
	}
	return string(res.Stdout), nil
}

func failed(op string, res Result) error {
	msg := strings.TrimSpace(string(res.Stderr))
	if msg == "" {
		msg = strings.TrimSpace(string(res.Stdout))
	}
	return fault.New(CodeGit, fmt.Sprintf("git %s failed (exit %d): %s", op, res.Exit, msg))
}

// lock is the mutex of one mirror.
func (g *Git) lock(path string) func() {
	g.mu.Lock()
	m, ok := g.mirrors[path]
	if !ok {
		m = &sync.Mutex{}
		g.mirrors[path] = m
	}
	g.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// MirrorPath is where the mirror of remote lives.
func (g *Git) MirrorPath(remote string) string {
	sum := sha256.Sum256([]byte(remote))
	return filepath.Join(g.o.Home, "mirrors", hex.EncodeToString(sum[:8])+".git")
}

// carried is how a credential reaches one git call that talks to remote.
type carried struct {
	// args go before git's command; env is added to its environment; ask
	// answers git's credential helper (Cmd.Ask); done is called after.
	args []string
	env  []string
	ask  func() []byte
	done func()
}

// carry is how c reaches one git call that talks to remote. A token goes
// down the pipe of Cmd.Ask, written only when git asks, to a credential
// helper that answers for the remote's host and no other: never in git's
// environment, which another process of the same user can read while git
// runs. It is carried to an http or https remote alone, since no other
// transport asks git for one. An SSH key goes through a key file that
// lives for the call.
func (g *Git) carry(remote string, c Credential) (carried, error) {
	out := carried{done: func() {}}
	s := strings.TrimSpace(c.Secret)
	if s == "" {
		return out, nil
	}
	if strings.Contains(s, "-----BEGIN") {
		sum := sha256.Sum256([]byte(s))
		key := filepath.Join(g.o.Home, "tmp", "key-"+hex.EncodeToString(sum[:8]))
		if err := os.WriteFile(key, []byte(s+"\n"), 0o600); err != nil {
			return out, fault.Internal("gitws: write the key file", err)
		}
		out.env = []string{"GIT_SSH_COMMAND=ssh -i " + key + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -F /dev/null"}
		out.done = func() { _ = os.Remove(key) }
		return out, nil
	}
	u, err := url.Parse(remote)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return out, nil
	}
	host := u.Scheme + "://" + u.Host
	if strings.ContainsAny(host, "= \t\n\r\x00") {
		return out, fault.Invalid(fmt.Sprintf("a credential cannot be carried to %q", host))
	}
	scoped := "credential." + host + ".helper"
	out.args = []string{"-c", "credential.helper=", "-c", scoped + "=", "-c", scoped + "=" + askHelper}
	user, pass := userAndToken(s)
	out.ask = func() []byte { return []byte("username=" + user + "\npassword=" + pass + "\n") }
	return out, nil
}

// askHelper is the credential helper of a call with Cmd.Ask: asked for a
// credential, it asks on descriptor 4 and copies the answer from
// descriptor 3; asked to store or erase one, it does nothing.
const askHelper = `!f() { test "$1" = get || exit 0; echo get >&4; cat <&3; }; f`

// userAndToken is a credential's user and token: a bare token is sent as
// x-access-token.
func userAndToken(s string) (user, token string) {
	if u, p, ok := strings.Cut(s, ":"); ok && u != "" && p != "" {
		return u, p
	}
	return "x-access-token", s
}

// rawWith is raw for a call that carries a credential.
func (g *Git) rawWith(ctx context.Context, dir string, with carried, args ...string) (Result, error) {
	all := append(append(g.overrides(), with.args...), args...)
	res, err := g.o.Runner.Run(ctx, Cmd{Dir: dir, Args: all, Env: g.env(with.env...), Ask: with.ask})
	if err != nil {
		if ctx.Err() != nil {
			return res, fault.Unavailable("git: "+args[0], ctx.Err())
		}
		return res, fault.New(CodeUnavailable, "git could not run on this node: "+err.Error()).WithRetryable(false)
	}
	return res, nil
}

// scrub removes the credential from what git said: its text, its token,
// the token as a URL would hold it, and the base64 of user:token that an
// Authorization header carries.
func scrub(msg string, c Credential) string {
	return hideCredential(msg, strings.TrimSpace(c.Secret))
}

// credentialForms are the forms a credential could be found in: its text,
// its token and user:token, each as it is, in the four base64 alphabets, in
// hexadecimal (either case) and URL-encoded. The longest first, so that a
// form inside another is not half replaced.
func credentialForms(secret string) []string {
	if secret == "" {
		return nil
	}
	user, token := userAndToken(secret)
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, v := range []string{secret, token, user + ":" + token} {
		b := []byte(v)
		add(v)
		add(base64.StdEncoding.EncodeToString(b))
		add(base64.RawStdEncoding.EncodeToString(b))
		add(base64.URLEncoding.EncodeToString(b))
		add(base64.RawURLEncoding.EncodeToString(b))
		add(hex.EncodeToString(b))
		add(strings.ToUpper(hex.EncodeToString(b)))
		add(url.QueryEscape(v))
		add(url.PathEscape(v))
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// hideCredential is msg with the credential, in each form, replaced.
func hideCredential(msg, secret string) string {
	for _, hide := range credentialForms(secret) {
		msg = strings.ReplaceAll(msg, hide, "[credential]")
	}
	return msg
}

// Mirror is the bare mirror of remote under the home, made when absent and
// fetched every time (so a second workspace of the repository is cheap and
// sees what the remote has now): the remote's branches land under
// refs/remotes/origin/, so a fetch never touches the sessions' branches.
func (g *Git) Mirror(ctx context.Context, remote string, c Credential) (string, error) {
	if remote == "" || strings.HasPrefix(remote, "-") {
		return "", fault.Invalid(fmt.Sprintf("%q is not a repository URL", remote))
	}
	path := g.MirrorPath(remote)
	defer g.lock(path)()
	if _, err := os.Stat(filepath.Join(path, "HEAD")); os.IsNotExist(err) {
		if _, err := g.run(ctx, g.o.Home, "init", "--bare", "-q", path); err != nil {
			return "", err
		}
		if _, err := g.run(ctx, path, "remote", "add", "origin", remote); err != nil {
			return "", err
		}
	}
	// A mirror is shared, and a command of one workspace can write its
	// configuration: what steers a fetch, or a URL that is no longer the
	// remote's, is refused before the credential is carried to it.
	if err := g.mirrorHeld(ctx, path, remote); err != nil {
		return "", err
	}
	with, err := g.carry(remote, c)
	if err != nil {
		return "", err
	}
	defer with.done()
	res, err := g.rawWith(ctx, path, with, "fetch", "--prune", "--tags", "-q", "origin")
	if err != nil {
		return "", err
	}
	if res.Exit != 0 {
		return "", fault.New(CodeFetch, "the repository could not be fetched: "+scrub(strings.TrimSpace(string(res.Stderr)), c))
	}
	// the remote's default branch, recorded locally (DefaultBranch); a
	// remote with no HEAD leaves it unset
	_, _ = g.rawWith(ctx, path, with, "remote", "set-head", "origin", "--auto")
	return path, nil
}

// mirrorHeld refuses a mirror whose own configuration steers a fetch or
// whose origin is not remote (CodeSteered). A mirror not made yet has none.
func (g *Git) mirrorHeld(ctx context.Context, mirror, remote string) error {
	if key, err := g.steered(ctx, mirror); err != nil {
		return err
	} else if key != "" {
		return steeredBy(key)
	}
	if url, _ := g.RemoteURL(ctx, mirror); url != remote {
		return steeredBy("remote.origin.url")
	}
	return nil
}

// anchored refuses a work tree of one of the mirrors this package makes
// (Mirror) when its origin is not the remote that mirror was made for: the
// mirror's name is the hash of that remote, so a rewritten
// remote.origin.url shows as a mirror that is not the URL's own. A tree
// beside any other repository is not judged here.
func (g *Git) anchored(ctx context.Context, clone, remote string) error {
	res, err := g.raw(ctx, clone, g.env(), nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || res.Exit != 0 {
		return nil
	}
	common, err := filepath.EvalSymlinks(strings.TrimSpace(string(res.Stdout)))
	if err != nil {
		return nil
	}
	mirrors, err := filepath.EvalSymlinks(filepath.Join(g.o.Home, "mirrors"))
	if err != nil || filepath.Dir(common) != mirrors {
		return nil
	}
	if common != filepath.Join(mirrors, filepath.Base(g.MirrorPath(remote))) {
		return steeredBy("remote.origin.url")
	}
	return nil
}

// DefaultBranch is the remote's default branch as the mirror's last fetch
// saw it ("main"); not_found.ref when the remote names none.
func (g *Git) DefaultBranch(ctx context.Context, mirror string) (string, error) {
	res, err := g.raw(ctx, mirror, g.env(), nil, "symbolic-ref", "-q", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", err
	}
	ref := strings.TrimSpace(string(res.Stdout))
	if res.Exit != 0 || ref == "" {
		return "", fault.New(CodeRefNotFound, "the remote names no default branch: set coding.repo.<alias>.ref")
	}
	return strings.TrimPrefix(ref, "refs/remotes/origin/"), nil
}

// refArg refuses what git would read as an option.
func refArg(what, ref string) error {
	if ref == "" || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\x00\n") {
		return fault.Invalid(fmt.Sprintf("%q is not a %s", ref, what), fault.FieldDetail(what, "format", "a commit, a branch or a tag"))
	}
	return nil
}

// commitOf resolves ref to a commit in repo; not_found.ref when it names
// none.
func (g *Git) commitOf(ctx context.Context, repo, ref string) (string, error) {
	if err := refArg("ref", ref); err != nil {
		return "", err
	}
	res, err := g.raw(ctx, repo, g.env(), nil, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	h := strings.TrimSpace(string(res.Stdout))
	if res.Exit != 0 || h == "" {
		return "", fault.New(CodeRefNotFound, fmt.Sprintf("%q names no commit of the repository", ref))
	}
	return h, nil
}

// Resolve is the commit ref names in repo; not_found.ref when none.
func (g *Git) Resolve(ctx context.Context, repo, ref string) (string, error) {
	return g.commitOf(ctx, repo, ref)
}

// AddWorktree makes path a work tree of repo (a mirror, or a local clone)
// on branch: a new branch at at (a ref of repo), or the branch itself when
// repo has it already. A path that is a work tree already is answered as
// it stands (a repeated open). It answers the work tree's head.
func (g *Git) AddWorktree(ctx context.Context, repo, path, branch, at string) (string, error) {
	if err := refArg("branch", branch); err != nil {
		return "", err
	}
	if err := reservedBranch(branch); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
		return g.head(ctx, path)
	}
	commit, err := g.commitOf(ctx, repo, at)
	if err != nil {
		return "", err
	}
	if _, err := g.run(ctx, repo, "check-ref-format", "--branch", branch); err != nil {
		return "", fault.Invalid(fmt.Sprintf("%q is not a branch name", branch), fault.FieldDetail("branch", "format", "a git branch name"))
	}
	defer g.lock(repo)()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fault.Internal("gitws: make "+filepath.Dir(path), err)
	}
	exists, err := g.raw(ctx, repo, g.env(), nil, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	if exists.Exit == 0 {
		_, err = g.run(ctx, repo, "worktree", "add", "-q", path, branch)
	} else {
		_, err = g.run(ctx, repo, "worktree", "add", "-q", "-b", branch, path, commit)
	}
	if err != nil {
		return "", err
	}
	return g.head(ctx, path)
}

func (g *Git) head(ctx context.Context, clone string) (string, error) {
	out, err := g.run(ctx, clone, "rev-parse", "HEAD")
	return strings.TrimSpace(out), err
}

// RemoveWorktree removes the work tree at path from repo; one already gone
// is pruned from repo's list. The branch stays.
func (g *Git) RemoveWorktree(ctx context.Context, repo, path string) error {
	defer g.lock(repo)()
	if _, err := os.Stat(path); err == nil {
		res, err := g.raw(ctx, repo, g.env(), nil, "worktree", "remove", "--force", path)
		if err != nil {
			return err
		}
		if res.Exit != 0 {
			if err := os.RemoveAll(path); err != nil {
				return fault.Internal("gitws: remove "+path, err)
			}
		}
	}
	if _, err := os.Stat(repo); err != nil {
		return nil // the repository is gone: nothing lists the tree
	}
	_, err := g.run(ctx, repo, "worktree", "prune")
	return err
}

// CommonDir is the directory of the repository tree is the top of,
// absolute: a plain clone's .git, or, for a work tree, the repository it is a
// work tree of (a mirror, a clone a person has). It is where a command in
// the tree must be able to reach for git to work there. "" when tree is not
// the top of a work tree: a repository that merely encloses it is not its.
func (g *Git) CommonDir(ctx context.Context, tree string) (string, error) {
	res, err := g.raw(ctx, tree, g.env(), nil, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir")
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	if res.Exit != 0 || len(lines) != 2 {
		return "", nil
	}
	top, err := filepath.EvalSymlinks(strings.TrimSpace(lines[0]))
	if err != nil {
		return "", nil
	}
	if real, err := filepath.EvalSymlinks(tree); err != nil || real != top {
		return "", nil
	}
	return strings.TrimSpace(lines[1]), nil
}

// IsClone says dir is the top of a git work tree.
func (g *Git) IsClone(ctx context.Context, dir string) (bool, error) {
	res, err := g.raw(ctx, dir, g.env(), nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return false, err
	}
	if res.Exit != 0 {
		return false, nil
	}
	top, err1 := filepath.EvalSymlinks(strings.TrimSpace(string(res.Stdout)))
	want, err2 := filepath.EvalSymlinks(dir)
	return err1 == nil && err2 == nil && top == want, nil
}

// RemoteURL is repo's origin, "" when it has none.
func (g *Git) RemoteURL(ctx context.Context, repo string) (string, error) {
	res, err := g.raw(ctx, repo, g.env(), nil, "remote", "get-url", "origin")
	if err != nil || res.Exit != 0 {
		return "", err
	}
	return strings.TrimSpace(string(res.Stdout)), nil
}

// FileStatus is one changed path of a work tree.
type FileStatus struct {
	Path string `json:"path"`
	// State is modified, added, deleted, renamed, untracked or changed.
	State string `json:"state"`
	From  string `json:"from,omitempty"`
}

// Status is a work tree's branch, head and changed paths, and where the
// branch stands against the branch it tracks: Upstream is that branch ("":
// it tracks none), Ahead and Behind the commits each has that the other
// has not.
type Status struct {
	Branch   string       `json:"branch"`
	Head     string       `json:"head"`
	Upstream string       `json:"upstream,omitempty"`
	Ahead    int          `json:"ahead,omitempty"`
	Behind   int          `json:"behind,omitempty"`
	Files    []FileStatus `json:"files"`
}

// Dirty says the tree has changes the head does not.
func (s Status) Dirty() bool { return len(s.Files) > 0 }

// Status reads clone's status. It changes nothing, the index included: git
// is told not to refresh the index while it looks.
func (g *Git) Status(ctx context.Context, clone string) (Status, error) {
	out, err := g.run(ctx, clone, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--branch", "--untracked-files=all")
	if err != nil {
		return Status{}, err
	}
	st := Status{Files: []FileStatus{}}
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		if p == "" {
			continue
		}
		if b, ok := strings.CutPrefix(p, "## "); ok {
			b, tracking, _ := strings.Cut(b, "...")
			st.Branch = strings.TrimPrefix(b, "No commits yet on ")
			st.Upstream, st.Ahead, st.Behind = tracked(tracking)
			continue
		}
		if len(p) < 4 {
			continue
		}
		x, y, path := p[0], p[1], p[3:]
		fs := FileStatus{Path: path, State: "changed"}
		switch {
		case x == '?' && y == '?':
			fs.State = "untracked"
		case x == 'R' || y == 'R':
			fs.State = "renamed"
			if i+1 < len(parts) {
				i++
				fs.From = parts[i]
			}
		case x == 'D' || y == 'D':
			fs.State = "deleted"
		case x == 'A' || y == 'A':
			fs.State = "added"
		case x == 'M' || y == 'M':
			fs.State = "modified"
		}
		st.Files = append(st.Files, fs)
	}
	h, err := g.head(ctx, clone)
	if err != nil {
		return Status{}, err
	}
	st.Head = h
	return st, nil
}

// tracked reads what follows the branch in a status's first line:
// `origin/main [ahead 1, behind 2]`.
func tracked(s string) (upstream string, ahead, behind int) {
	upstream, counts, _ := strings.Cut(s, " [")
	for _, part := range strings.Split(strings.TrimSuffix(counts, "]"), ", ") {
		if n, ok := strings.CutPrefix(part, "ahead "); ok {
			ahead, _ = strconv.Atoi(n)
		}
		if n, ok := strings.CutPrefix(part, "behind "); ok {
			behind, _ = strconv.Atoi(n)
		}
	}
	return upstream, ahead, behind
}

// Ignored is what the work tree's ignore rules leave out of Files,
// root-relative: an ignored file, or a directory that is ignored whole,
// named once with a `/` after it. It does not walk into such a directory, so
// its cost does not grow with what a build left there.
func (g *Git) Ignored(ctx context.Context, clone string) ([]string, error) {
	out, err := g.run(ctx, clone, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, err
	}
	ignored := []string{}
	for _, f := range strings.Split(out, "\x00") {
		if f != "" {
			ignored = append(ignored, f)
		}
	}
	return ignored, nil
}

// Files is the work tree's files, the gitignore-aware set (tracked and
// untracked, ignored left out), root-relative.
func (g *Git) Files(ctx context.Context, clone string) ([]string, error) {
	out, err := g.run(ctx, clone, "ls-files", "-co", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	files := []string{}
	for _, f := range strings.Split(out, "\x00") {
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		if _, err := os.Lstat(filepath.Join(clone, filepath.FromSlash(f))); err != nil {
			continue // tracked, deleted in the tree
		}
		files = append(files, f)
	}
	return files, nil
}

// pathArgs checks paths are the work tree's: relative, inside it, never an
// option.
func pathArgs(paths []string) error {
	for _, p := range paths {
		c := filepath.Clean(filepath.FromSlash(p))
		if p == "" || filepath.IsAbs(c) || c == ".." || strings.HasPrefix(c, ".."+string(filepath.Separator)) || strings.HasPrefix(p, "-") {
			return fault.Invalid(fmt.Sprintf("%q is not a path of the workspace", p), fault.FieldDetail("paths", "format", "paths relative to the workspace's root"))
		}
	}
	return nil
}

// literal is a path as a pathspec that git takes literally: no glob, no magic.
// A path a caller names is a path, and never a pattern that could be tried
// against hidden names and answered with a count.
func literal(p string) string { return ":(literal)" + p }

// literals is literal over paths.
func literals(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = literal(p)
	}
	return out
}

// checkPaths is pathArgs, and a refusal, as a file tool's, for a path the
// owner hides from reading: it says the path the caller typed, and does not
// say whether a file is there.
func (g *Git) checkPaths(paths []string) error {
	if err := pathArgs(paths); err != nil {
		return err
	}
	for _, p := range paths {
		if g.Hides(strings.TrimSuffix(filepath.ToSlash(filepath.Clean(filepath.FromSlash(p))), "/")) {
			return files.DenyError(p)
		}
	}
	return nil
}

// identityEnv is the commit's author and committer, dated by the clock.
func (g *Git) identityEnv(id Identity) []string {
	date := "@" + strconv.FormatInt(g.o.Clock.Now().Unix(), 10) + " +0000"
	return g.env("GIT_AUTHOR_NAME="+id.Name, "GIT_AUTHOR_EMAIL="+id.Email, "GIT_COMMITTER_NAME="+id.Name,
		"GIT_COMMITTER_EMAIL="+id.Email, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
}

// Commit stages paths (none: everything) and commits them as id with
// message. changed is false, and the hash the head, when nothing was
// staged. A commit that would add, change or delete a protected path is
// refused, CodeProtected, naming each (carry.go): nothing is committed, and
// the index and the files are left as they were before the call.
func (g *Git) Commit(ctx context.Context, clone string, id Identity, message string, paths []string) (string, bool, error) {
	h, changed, _, err := g.commit(ctx, clone, id, message, paths, "commit")
	return h, changed, err
}

// commit is Commit, for op: a "commit" or a "checkout"'s checkpoint is
// refused when it would carry a protected path; a "checkpoint" leaves such
// paths out of the commit, in the tree as they are, and answers them.
func (g *Git) commit(ctx context.Context, clone string, id Identity, message string, paths []string, op string) (string, bool, []ProtectedChange, error) {
	if err := g.ready(); err != nil {
		return "", false, nil, err
	}
	if strings.TrimSpace(message) == "" {
		return "", false, nil, fault.Invalid("a commit needs a message", fault.FieldDetail("message", "required", "say what the commit does and why"))
	}
	if err := g.checkPaths(paths); err != nil {
		return "", false, nil, err
	}
	base, err := g.base(ctx, clone, "")
	if err != nil {
		return "", false, nil, err
	}
	kept, err := g.keepIndex(ctx, clone)
	if err != nil {
		return "", false, nil, err
	}
	// judged by name first (carry.go), before anything is staged, so that
	// what git cannot add, a repository inside the tree with no commit, is
	// refused by name, or left out of a checkpoint, and never fails the add
	named, err := g.protectedAt(ctx, clone, base, paths)
	if err != nil {
		return "", false, nil, err
	}
	// what a checkout's checkpoint leaves out rather than refuses: a hidden
	// file the tree does not track, which the reset to come does not touch
	refuse, leave := named, named
	if op == "checkout" {
		refuse, leave = nil, nil
		for _, c := range named {
			if c.Hidden && c.stray {
				leave = append(leave, c)
			} else {
				refuse = append(refuse, c)
			}
		}
	}
	if len(refuse) > 0 && op != "checkpoint" {
		return "", false, nil, refusedCommit(op, refuse)
	}
	// the paths go to git on its input, not in its arguments: a hidden
	// directory of thousands of files would be longer than the machine allows
	var spec strings.Builder
	for _, p := range pathsOrTree(literals(paths)) {
		spec.WriteString(p + "\x00")
	}
	if op == "checkpoint" || op == "checkout" {
		for _, c := range leave {
			spec.WriteString(":(exclude,literal)" + c.Path + "\x00")
		}
	}
	add := []string{"add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul"}
	// the engine's temporary files are never the caller's (changing.go); a
	// file the caller named that vanished is the caller's to hear about, in
	// git's words, and is not tried again
	res, err := g.raw(ctx, clone, g.env(), []byte(spec.String()), add...)
	if err != nil {
		return "", false, nil, err
	}
	if res.Exit != 0 {
		if cannot := unreadable(string(res.Stderr)); len(cannot) > 0 {
			if err := kept.restore(); err != nil {
				return "", false, nil, err
			}
			return "", false, nil, refusedUnreadable(op, cannot)
		}
		if strings.Contains(string(res.Stderr), "index.lock': File exists") {
			return "", false, nil, fault.New(CodeIndexLocked, "nothing was committed, and the index and the files are as they were: git's index is locked "+
				"(index.lock exists in the repository's git directory): another git is running in the repository, or one that stopped left the lock behind").WithRetryable(false).
				WithDetails(fault.Detail{Code: DetailRefused, Message: "what was refused", Value: op})
		}
		return "", false, nil, failed("add", res)
	}
	// what was staged is judged too, not only the tree: what git ignores is
	// not carried, and a path not named is not staged
	found, es, err := g.staged(ctx, clone, nil, base)
	if err != nil {
		return "", false, nil, err
	}
	left := []ProtectedChange{}
	if op == "checkpoint" {
		left = append(left, named...)
	}
	if len(found) > 0 {
		if op != "checkpoint" {
			if err := kept.restore(); err != nil {
				return "", false, nil, err
			}
			return "", false, nil, refusedCommit(op, found)
		}
		if err := g.unstage(ctx, clone, only(es, found)); err != nil {
			return "", false, nil, err
		}
		for _, c := range found {
			if !slices.ContainsFunc(left, func(l ProtectedChange) bool { return l.Path == c.Path }) {
				left = append(left, c)
			}
		}
		sort.Slice(left, func(i, j int) bool { return left[i].Path < left[j].Path })
	}
	if len(paths) > 0 {
		missed, err := g.unstagedUnder(ctx, clone, paths, left)
		if err != nil {
			return "", false, nil, err
		}
		if len(missed) > 0 {
			if err := kept.restore(); err != nil {
				return "", false, nil, err
			}
			return "", false, nil, refusedUnstaged(op, missed)
		}
	}
	res, err = g.raw(ctx, clone, g.env(), nil, "diff", "--cached", "--quiet")
	if err != nil {
		return "", false, nil, err
	}
	if res.Exit == 0 {
		h, err := g.head(ctx, clone)
		return h, false, left, err
	}
	// the message on stdin, never an argument git could read as an option
	cres, err := g.raw(ctx, clone, g.identityEnv(id), []byte(message), "commit", "-q", "--no-verify", "-F", "-")
	if err != nil {
		return "", false, nil, err
	}
	if cres.Exit != 0 {
		return "", false, nil, failed("commit", cres)
	}
	h, err := g.head(ctx, clone)
	return h, true, left, err
}

// unstagedUnder are the files under paths that an add over them should have
// staged and left unstaged: untracked and not ignored, or tracked and
// changed or deleted in the tree, less what a checkpoint left out on
// purpose. An add that exits 0 and stages nothing it was told to (git
// 2.43.0 does, over a long directory name) is found here, not believed.
func (g *Git) unstagedUnder(ctx context.Context, clone string, paths []string, left []ProtectedChange) ([]string, error) {
	var out []string
	for _, args := range [][]string{
		append([]string{"ls-files", "-z", "--others", "--exclude-standard", "--"}, literals(paths)...),
		append([]string{"diff", "-z", "--name-only", "--"}, literals(paths)...),
	} {
		res, err := g.run(ctx, clone, args...)
		if err != nil {
			return nil, err
		}
		for _, p := range strings.Split(res, "\x00") {
			if p == "" || slices.Contains(out, p) {
				continue
			}
			if slices.ContainsFunc(left, func(l ProtectedChange) bool { return l.Path == p || l.Path == strings.TrimSuffix(p, "/") }) {
				continue
			}
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// DetailNotStaged is a detail of a CodeNotStaged refusal: Value is a file
// git did not stage.
const DetailNotStaged = "not_staged_path"

// refusedUnstaged is the refusal of a commit of named paths that git
// answered without staging every file under them.
func refusedUnstaged(op string, paths []string) error {
	shown := paths[:min(len(paths), MaxNamed)]
	details := []fault.Detail{{Code: DetailRefused, Message: "what was refused", Value: op}}
	for _, p := range shown {
		details = append(details, fault.Detail{Code: DetailNotStaged, Message: "git did not stage it", Value: p})
	}
	more := ""
	if len(paths) > len(shown) {
		more = fmt.Sprintf(" and %d more", len(paths)-len(shown))
	}
	return fault.New(CodeNotStaged, fmt.Sprintf(
		"nothing was committed, and the index is as it was: git did not stage these files under the named paths, though they are changed and not ignored: %s%s. "+
			"This is a fault of the git on this machine, not a clean tree. Commit again naming each file itself (paths), or without paths to commit everything",
		strings.Join(shown, ", "), more)).WithRetryable(false).WithDetails(details...)
}

// refusedCommit is the refusal of a commit, or of a checkout's checkpoint,
// that would carry found.
func refusedCommit(op string, found []ProtectedChange) error {
	if op == "checkout" {
		return protectedError(op, fmt.Sprintf(
			"the checkout was not made, and the tree is as it was: protected paths are added, changed or deleted in it, which its checkpoint may not carry and the move would overwrite or lose: %s. "+
				"These files are the workspace's owner's to change: he commits them or puts them back himself, and then the checkout can be made",
			named(found)), found)
	}
	return protectedError(op, fmt.Sprintf(
		"nothing was committed, and the index and the files are as they were: the commit would carry protected or hidden paths: %s. "+
			"These files are the workspace's owner's to change, and the engine never commits a protected or hidden path that was added, changed or deleted. "+
			"Commit the other paths by naming them (paths), leaving these out; the owner commits these himself",
		named(found)), found)
}

// unreadable are the files git said it could not read in what it printed
// of an add that failed, none for none: a file of mode 000 a command left.
func unreadable(stderr string) []string {
	var out []string
	for _, line := range strings.Split(stderr, "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "error: open(\""); ok {
			if p, ok = strings.CutSuffix(p, "\"): Permission denied"); ok && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// DetailUnreadable is a detail of a CodeUnreadable refusal: Value is a file
// git could not read.
const DetailUnreadable = "unreadable_path"

// refusedUnreadable is the refusal of a commit, a checkpoint or a
// checkout's checkpoint that would carry files git cannot read.
func refusedUnreadable(op string, paths []string) error {
	shown := paths[:min(len(paths), MaxNamed)]
	details := []fault.Detail{{Code: DetailRefused, Message: "what was refused", Value: op}}
	for _, p := range shown {
		details = append(details, fault.Detail{Code: DetailUnreadable, Message: "git cannot read it", Value: p})
	}
	more := ""
	if len(paths) > len(shown) {
		more = fmt.Sprintf(" and %d more", len(paths)-len(shown))
	}
	return fault.New(CodeUnreadable, fmt.Sprintf(
		"nothing was committed, and the index and the files are as they were: git cannot read files the %s would carry: %s%s. "+
			"Make each readable or remove it, or commit the other paths by naming them (paths)", op, strings.Join(shown, ", "), more)).
		WithRetryable(false).WithDetails(details...)
}

// Checkpointed is what a checkpoint did: the commit it made ("" when it
// made none), and the protected paths it left out of it, which stay in the
// tree, uncommitted, as they are: the protected ones named (at most
// MaxNamed; an empty list, never a missing one, when none were), the ones the
// owner hides from reading only counted, in LeftOutHidden, for a hidden path
// is never named. LeftOutTotal is how many of both. OnlyLeftOut says the
// tree is still dirty and only by what was left out, so that an embedder
// that checkpoints a dirty tree knows there is nothing more to save.
type Checkpointed struct {
	Hash          string            `json:"hash,omitempty"`
	LeftOut       []ProtectedChange `json:"left_out"`
	LeftOutHidden int               `json:"left_out_hidden"`
	LeftOutTotal  int               `json:"left_out_total"`
	OnlyLeftOut   bool              `json:"only_left_out"`
	leftOutAll    []ProtectedChange
}

// Left says path is one the checkpoint left out, or is under one: what an
// embedder asks to tell what a tree holds that the checkpoint did not carry,
// where it may not be told which those are.
func (c Checkpointed) Left(path string) bool {
	for _, l := range c.leftOutAll {
		if path == l.Path || strings.HasPrefix(path, strings.TrimSuffix(l.Path, "/")+"/") {
			return true
		}
	}
	return false
}

// Checkpoint commits a dirty tree as a checkpoint ("<the prefix>
// (<reason>)", Options.CheckpointPrefix), with every protected path that is
// added, changed or deleted left out of it: a checkpoint is the embedder
// saving the tree, often by itself, and a file put in the tree must not
// make it fail, nor be carried by it. A clean tree makes none.
func (g *Git) Checkpoint(ctx context.Context, clone string, id Identity, reason string) (Checkpointed, error) {
	out := Checkpointed{LeftOut: []ProtectedChange{}}
	st, err := g.Status(ctx, clone)
	if err != nil || !st.Dirty() {
		return out, err
	}
	h, changed, left, err := g.commit(ctx, clone, id, g.o.CheckpointPrefix+" ("+reason+")", nil, "checkpoint")
	if err != nil {
		return Checkpointed{}, err
	}
	if changed {
		out.Hash = h
	}
	out.LeftOutTotal, out.leftOutAll = len(left), left
	for _, l := range left {
		if l.Hidden {
			out.LeftOutHidden++
		} else if len(out.LeftOut) < MaxNamed {
			out.LeftOut = append(out.LeftOut, l)
		}
	}
	if len(left) > 0 {
		if st, err = g.Status(ctx, clone); err != nil {
			return Checkpointed{}, err
		}
		out.OnlyLeftOut = st.Dirty() && onlyUnder(st.Files, left)
	}
	return out, nil
}

// onlyUnder says every file of a status is one of left, or under one.
func onlyUnder(fs []FileStatus, left []ProtectedChange) bool {
	set := make(map[string]bool, len(left))
	var dirs []string
	for _, l := range left {
		set[l.Path] = true
		dirs = append(dirs, l.Path)
	}
	for _, f := range fs {
		in := set[f.Path]
		for p := path.Dir(f.Path); !in && p != "." && p != "/"; p = path.Dir(p) {
			in = set[p]
		}
		if !in && strings.HasSuffix(f.Path, "/") {
			// a directory git lists whole: it is covered where a path of left is under it
			d := strings.TrimSuffix(f.Path, "/") + "/"
			in = slices.ContainsFunc(dirs, func(l string) bool { return strings.HasPrefix(l, d) })
		}
		if !in {
			return false
		}
	}
	return true
}

// notASnapshot refuses a checkout of a snapshot, by any route to it: it holds
// the whole tree, hidden files included, and a branch that took it up could
// not be pushed. A snapshot is put back with restore_files. The rule: a
// commit is a snapshot's when a ref under SnapshotRefs reaches it (a ref
// named, a tip, an expression for an older link of the chain, the hash of a
// link whose own ref was pruned) or when the snapshots' own identity made it
// (the hash of a link with every ref pruned), and no branch, tag,
// remote-tracking or saved ref reaches it: what the workspace's own history
// holds is never a snapshot's, whatever a snapshot's chain began from.
func (g *Git) notASnapshot(ctx context.Context, clone, ref, target string) error {
	full, err := g.raw(ctx, clone, g.env(), nil, "rev-parse", "--symbolic-full-name", ref)
	if err != nil {
		return err
	}
	snapshot := strings.HasPrefix(strings.TrimSpace(string(full.Stdout)), SnapshotRefs)
	if !snapshot {
		reached, err := g.run(ctx, clone, "for-each-ref", "--contains", target, "--format=%(refname)", SnapshotRefs)
		if err != nil {
			return err
		}
		snapshot = strings.TrimSpace(reached) != ""
		if !snapshot {
			by, err := g.run(ctx, clone, "log", "-1", "--format=%an%x00%ae", target)
			if err != nil {
				return err
			}
			snapshot = strings.TrimSpace(by) == snapshotIdentity.Name+"\x00"+snapshotIdentity.Email
		}
		if snapshot {
			own, err := g.run(ctx, clone, "for-each-ref", "--contains", target, "--format=%(refname)", "refs/heads/", "refs/tags/", "refs/remotes/", g.o.SavedRefs)
			if err != nil {
				return err
			}
			snapshot = strings.TrimSpace(own) == ""
		}
	}
	if snapshot {
		return fault.Invalid("a snapshot is the whole tree, hidden files included, and stays on this machine: it is not checked out into a branch. Put a snapshot back with restore_files",
			fault.FieldDetail("ref", "snapshot", "a commit, branch or tag that is not a snapshot"))
	}
	return nil
}

// strayHiddenInTarget refuses a checkout that would overwrite a path the
// owner hides that the tree holds and no commit tracks (the owner's own copy:
// a checkpoint leaves it where it is) where the commit to move to tracks the
// path: the reset would put that commit's file in its place. It counts such
// paths and names none.
func (g *Git) strayHiddenInTarget(ctx context.Context, clone string, st Status, target string) error {
	var stray []string
	for _, f := range st.Files {
		if f.State == "untracked" && g.Hides(f.Path) && !strings.ContainsAny(f.Path, "\n") {
			stray = append(stray, f.Path)
		}
	}
	if len(stray) == 0 {
		return nil
	}
	var in strings.Builder
	for _, p := range stray {
		in.WriteString(target + ":" + p + "\n")
	}
	res, err := g.raw(ctx, clone, g.env(), []byte(in.String()), "cat-file", "--batch-check=%(objecttype)")
	if err != nil {
		return err
	}
	if res.Exit != 0 {
		return failed("cat-file", res)
	}
	var found []ProtectedChange
	for i, line := range strings.Split(strings.TrimSpace(string(res.Stdout)), "\n") {
		if i < len(stray) && strings.TrimSpace(line) == "blob" {
			found = append(found, ProtectedChange{Path: stray[i], Change: "changed", Why: "the checkout would overwrite it", Hidden: true, stray: true})
		}
	}
	if len(found) == 0 {
		return nil
	}
	return protectedError("checkout", fmt.Sprintf(
		"the checkout was not made, and the tree is as it was: the tree holds a copy of its own of %s, which the commit to move to tracks, so the move would overwrite it. "+
			"The workspace's owner moves or removes the file himself, and then the checkout can be made", named(found)), found)
}

// CheckoutResult is where a checkout left the tree: the head, the
// checkpoint made first ("" when the tree was clean), and the ref that
// keeps the commits the branch moved off ("" when none were).
type CheckoutResult struct {
	Head string `json:"head"`
	// Previous is where the branch was when the call began, the checkpoint
	// apart.
	Previous   string `json:"previous,omitempty"`
	Checkpoint string `json:"checkpoint,omitempty"`
	Saved      string `json:"saved,omitempty"`
}

// Checkout restores the tree to ref (a commit, a checkpoint, a tag) on the
// session's branch: a dirty tree is committed as a checkpoint first (and a
// tree with a protected change in it is refused, CodeProtected), the
// head the branch moves off is kept under Options.SavedRefs, and the branch
// is reset to ref. Nothing is lost.
func (g *Git) Checkout(ctx context.Context, clone string, id Identity, ref, reason string) (CheckoutResult, error) {
	target, err := g.commitOf(ctx, clone, ref)
	if err != nil {
		return CheckoutResult{}, err
	}
	if err := g.notASnapshot(ctx, clone, ref, target); err != nil {
		return CheckoutResult{}, err
	}
	var out CheckoutResult
	// a dirty tree is committed first, unless it holds a protected change:
	// then the checkout is refused, since the checkpoint may not carry the
	// change and leaving it out would let the move overwrite or lose it
	st, err := g.Status(ctx, clone)
	if err != nil {
		return CheckoutResult{}, err
	}
	out.Previous = st.Head
	if err := g.strayHiddenInTarget(ctx, clone, st, target); err != nil {
		return CheckoutResult{}, err
	}
	if st.Dirty() {
		h, changed, _, err := g.commit(ctx, clone, id, g.o.CheckpointPrefix+" ("+reason+")", nil, "checkout")
		if err != nil {
			return CheckoutResult{}, err
		}
		if changed {
			out.Checkpoint = h
		}
	}
	st, err = g.Status(ctx, clone)
	if err != nil {
		return CheckoutResult{}, err
	}
	if st.Head != target {
		anc, err := g.raw(ctx, clone, g.env(), nil, "merge-base", "--is-ancestor", st.Head, target)
		if err != nil {
			return CheckoutResult{}, err
		}
		if anc.Exit != 0 {
			out.Saved = g.o.SavedRefs + st.Branch + "/" + st.Head[:12]
			if _, err := g.run(ctx, clone, "update-ref", out.Saved, st.Head); err != nil {
				return CheckoutResult{}, err
			}
		}
		if _, err := g.run(ctx, clone, "reset", "-q", "--hard", target); err != nil {
			return CheckoutResult{}, err
		}
	}
	out.Head = target
	return out, nil
}

// PushResult is what a push sent: the remote branch and its head.
type PushResult struct {
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Remote string `json:"remote,omitempty"`
}

// Push sends branch to the work tree's origin as the same branch, c in
// that call's environment alone. It first plans the push (PlanPush: what
// the remote has, read from it now with the same credential), and refuses
// one the plan says the guard refuses (carry.go), or one whose remote
// cannot be read.
func (g *Git) Push(ctx context.Context, clone, branch string, c Credential) (PushResult, error) {
	p, with, err := g.planOrigin(ctx, clone, branch, c)
	if err != nil {
		return PushResult{}, err
	}
	defer with.done()
	if p.Refused != nil {
		return PushResult{}, p.Refused
	}
	res, err := g.rawWith(ctx, clone, with, "push", "-q", "--porcelain", "origin", p.Head+":refs/heads/"+branch) // the commit the plan judged, not the branch as it may since have moved
	if err != nil {
		return PushResult{}, err
	}
	if res.Exit != 0 {
		msg := strings.TrimSpace(string(res.Stderr) + "\n" + string(res.Stdout))
		return PushResult{}, fault.New(CodePush, "the push was refused: "+scrub(msg, c))
	}
	return PushResult{Branch: branch, Head: p.Head, Remote: p.Remote}, nil
}

// PlanPush is the plan of Push (PushPlan): what it would send, judged as
// it judges, without pushing.
func (g *Git) PlanPush(ctx context.Context, clone, branch string, c Credential) (PushPlan, error) {
	p, with, err := g.planOrigin(ctx, clone, branch, c)
	if err != nil {
		return PushPlan{}, err
	}
	with.done()
	return p, nil
}

// planOrigin plans the push of branch to the work tree's origin, and
// answers the way c reaches git, for the push that follows (its done is the
// caller's to call).
func (g *Git) planOrigin(ctx context.Context, clone, branch string, c Credential) (PushPlan, carried, error) {
	if err := refArg("branch", branch); err != nil {
		return PushPlan{}, carried{}, err
	}
	head, err := g.commitOf(ctx, clone, "refs/heads/"+branch)
	if err != nil {
		return PushPlan{}, carried{}, err
	}
	// The repository's own configuration is a command's to write, and the
	// credential is carried to what it names: a key that steers where git
	// goes is refused before anything is read from a remote, as the gated
	// operations refuse it.
	if key, err := g.steered(ctx, clone); err != nil {
		return PushPlan{}, carried{}, err
	} else if key != "" {
		return PushPlan{}, carried{}, steeredBy(key)
	}
	remote, _ := g.RemoteURL(ctx, clone)
	if err := g.anchored(ctx, clone, remote); err != nil {
		return PushPlan{}, carried{}, err
	}
	with, err := g.carry(remote, c)
	if err != nil {
		return PushPlan{}, carried{}, err
	}
	ls, err := g.rawWith(ctx, clone, with, "ls-remote", "origin")
	if err != nil {
		with.done()
		return PushPlan{}, carried{}, err
	}
	if ls.Exit != 0 {
		with.done()
		msg := strings.TrimSpace(string(ls.Stderr) + "\n" + string(ls.Stdout))
		return PushPlan{}, carried{}, fault.New(CodePush, "the push sent nothing: what the remote holds could not be read: "+scrub(msg, c))
	}
	p, err := g.plan(ctx, clone, remote, branch, head, remoteTips(string(ls.Stdout)))
	if err != nil {
		with.done()
		return PushPlan{}, carried{}, err
	}
	return p, with, nil
}

// Commit is one commit of a log.
type Commit struct {
	Hash    string    `json:"hash"`
	Author  string    `json:"author"`
	Email   string    `json:"email"`
	At      time.Time `json:"at"`
	Subject string    `json:"subject"`
}

// Log is the newest limit commits of the work tree's head (0: 20).
func (g *Git) Log(ctx context.Context, clone string, limit int) ([]Commit, error) {
	return g.LogFrom(ctx, clone, 0, limit)
}

// LogFrom is Log after the newest skip commits: a page of the log. A
// repository with no commit yet has an empty log.
func (g *Git) LogFrom(ctx context.Context, clone string, skip, limit int) ([]Commit, error) {
	if limit <= 0 {
		limit = 20
	}
	if _, err := g.commitOf(ctx, clone, "HEAD"); fault.HasCode(err, CodeRefNotFound) {
		return []Commit{}, nil
	}
	out, err := g.run(ctx, clone, "log", "--skip", strconv.Itoa(max(skip, 0)), "-n", strconv.Itoa(limit), "--format=%H%x00%an%x00%ae%x00%at%x00%s%x1e")
	if err != nil {
		return nil, err
	}
	log := []Commit{}
	for _, rec := range strings.Split(out, "\x1e") {
		f := strings.Split(strings.TrimLeft(rec, "\n"), "\x00")
		if len(f) < 5 {
			continue
		}
		secs, _ := strconv.ParseInt(f[3], 10, 64)
		log = append(log, Commit{Hash: f[0], Author: f[1], Email: f[2], At: time.Unix(secs, 0).UTC(), Subject: f[4]})
	}
	return log, nil
}

// Subjects are the first lines of the messages of the commits ids name, in
// the order given, "" for one that is no commit of the repository. An id is
// a full commit hash, as a push plan names them.
func (g *Git) Subjects(ctx context.Context, clone string, ids []string) ([]string, error) {
	out := make([]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	for _, id := range ids {
		if len(id) < 40 || strings.Trim(id, "0123456789abcdef") != "" {
			return nil, fault.Invalid("a commit is named by its full hash", fault.FieldDetail("ids", "format", "a full commit hash"))
		}
	}
	res, err := g.raw(ctx, clone, g.env(), []byte(strings.Join(ids, "\n")+"\n"), "log", "--no-walk=unsorted", "--stdin", "--format=%H%x00%s%x1e")
	if err != nil {
		return nil, err
	}
	if res.Exit != 0 {
		return nil, failed("log", res)
	}
	by := map[string]string{}
	for _, rec := range strings.Split(string(res.Stdout), "\x1e") {
		if h, subject, ok := strings.Cut(strings.TrimLeft(rec, "\n"), "\x00"); ok {
			by[h] = subject
		}
	}
	for i, id := range ids {
		out[i] = by[id]
	}
	return out, nil
}

// Diff is the work tree against its head (ref ""), against a ref, or
// between two ("a..b"), for path or the whole tree. Untracked files are in
// a diff of the work tree.
func (g *Git) Diff(ctx context.Context, clone, ref, path string) (string, error) {
	c, err := g.DiffOf(ctx, clone, ref, path)
	return c.Text, err
}

// DiffOf is Diff with its size, and how many files it leaves out because the
// owner hides their paths from reading.
func (g *Git) DiffOf(ctx context.Context, clone, ref, path string) (Comparison, error) {
	from, to := ref, ""
	if a, b, two := strings.Cut(ref, ".."); two {
		from, to = a, b
	}
	return g.Compare(ctx, clone, from, to, path)
}

// emptyTree is the tree with nothing in it: what a work tree is compared
// with in a repository that has no commit yet.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Comparison is a diff and its size: the files it touches and the lines it
// adds and removes (a binary file counts as a file and no lines).
type Comparison struct {
	Text                         string
	Files, Insertions, Deletions int
	// Hidden is how many files the diff leaves out because the owner hides
	// their paths from reading: it holds nothing of them, no name and no
	// line, and its counts do not include them.
	Hidden int
}

// Compare is the diff from one commit to another, or to the work tree:
// from "" is the head, to "" the work tree with its untracked files. It
// changes nothing, the index included: untracked files are made known to a
// copy of the index, which is thrown away.
func (g *Git) Compare(ctx context.Context, clone, from, to, path string) (Comparison, error) {
	args := []string{"--no-optional-locks", "diff", "--no-color", "--no-ext-diff", "--no-textconv"}
	env := g.env()
	base := emptyTree
	if from == "" {
		if h, err := g.commitOf(ctx, clone, "HEAD"); err == nil {
			base = h
		} else if !fault.HasCode(err, CodeRefNotFound) {
			return Comparison{}, err
		}
	} else {
		h, err := g.commitOf(ctx, clone, from)
		if err != nil {
			return Comparison{}, err
		}
		base = h
	}
	args = append(args, base)
	if to != "" {
		h, err := g.commitOf(ctx, clone, to)
		if err != nil {
			return Comparison{}, err
		}
		args = append(args, h)
	} else {
		index, done, err := g.scratchIndex(ctx, clone)
		if err != nil {
			return Comparison{}, err
		}
		defer done()
		env = append(env, "GIT_INDEX_FILE="+index)
		// every untracked file that is not ignored, as a path to be added
		// later: enough for the diff to show it whole. The engine's
		// temporary files are left out, and a file that vanishes under it
		// is tried again, as for a snapshot (changing.go)
		if err := g.addOver(ctx, clone, env, append([]string{"add", "-N"}, overTree()...)...); err != nil {
			return Comparison{}, err
		}
	}
	if path != "" {
		if err := g.checkPaths([]string{path}); err != nil {
			return Comparison{}, err
		}
		args = append(args, "--", literal(path))
	}
	text, err := g.runEnv(ctx, clone, env, args...)
	if err != nil {
		return Comparison{}, err
	}
	c := Comparison{}
	if text == "" {
		return c, nil
	}
	stat := append([]string{}, args[:2]...)
	stat = append(stat, "--numstat", "-z")
	stat = append(stat, args[5:]...)
	out, err := g.runEnv(ctx, clone, env, stat...)
	if err != nil {
		return Comparison{}, err
	}
	recs := numstat(out)
	// the files of the patch come in the order of the numstat's, one section
	// each: a section of a path the owner hides is dropped, and counted
	sections := splitSections(text)
	if len(sections) != len(recs) {
		return Comparison{}, fault.New(CodeDiffListing, "gitws: the diff and its numbers do not list the same files, so what it shows of the paths the owner hides cannot be judged").WithRetryable(false)
	}
	var kept strings.Builder
	for i, r := range recs {
		if n := countFunc(r.paths, g.Hides); n > 0 {
			c.Hidden += n
			continue
		}
		kept.WriteString(sections[i])
		c.Files++
		c.Insertions, c.Deletions = c.Insertions+r.ins, c.Deletions+r.del
	}
	c.Text = kept.String()
	return c, nil
}

// countFunc is how many of xs f says yes to.
func countFunc(xs []string, f func(string) bool) int {
	n := 0
	for _, x := range xs {
		if f(x) {
			n++
		}
	}
	return n
}

// numRec is one file of git's numstat: its numbers (none for a binary file)
// and its path, or the two of a rename.
type numRec struct {
	ins, del int
	paths    []string
}

// numstat reads git's --numstat -z.
func numstat(out string) []numRec {
	var recs []numRec
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		f := strings.SplitN(parts[i], "\t", 3)
		if len(f) < 3 {
			continue
		}
		r := numRec{}
		r.ins, _ = strconv.Atoi(f[0])
		r.del, _ = strconv.Atoi(f[1])
		if f[2] != "" {
			r.paths = []string{f[2]}
		} else if i+2 < len(parts) { // a rename: its two paths follow
			r.paths = []string{parts[i+1], parts[i+2]}
			i += 2
		}
		recs = append(recs, r)
	}
	return recs
}

// splitSections cuts a patch into one text for each file: a line of a
// patch that starts with "diff --git " is always a file's header, for the
// lines of a file's content start with a space, a plus or a minus.
func splitSections(text string) []string {
	var out []string
	start := -1
	for at := 0; at < len(text); {
		end := strings.IndexByte(text[at:], '\n')
		next := len(text)
		if end >= 0 {
			next = at + end + 1
		}
		if strings.HasPrefix(text[at:next], "diff --git ") {
			if start >= 0 {
				out = append(out, text[start:at])
			}
			start = at
		}
		at = next
	}
	if start >= 0 {
		out = append(out, text[start:])
	}
	return out
}

// scratchIndex is a copy of the work tree's index for a call that must tell
// git something without writing it down: the copy's path, and the func
// that removes it.
func (g *Git) scratchIndex(ctx context.Context, clone string) (string, func(), error) {
	out, err := g.run(ctx, clone, "rev-parse", "--git-path", "index")
	if err != nil {
		return "", nil, err
	}
	real := strings.TrimSpace(out)
	if !filepath.IsAbs(real) {
		real = filepath.Join(clone, real)
	}
	f, err := os.CreateTemp(g.o.Home, "index-*")
	if err != nil {
		return "", nil, fault.Unavailable("gitws: a scratch index", err)
	}
	done := func() { _ = os.Remove(f.Name()); _ = os.Remove(f.Name() + ".lock") }
	src, err := os.Open(real)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// no index yet: git takes an empty file's place as none. Remove it,
		// so that git makes one.
		f.Close()
		_ = os.Remove(f.Name())
		return f.Name(), done, nil
	case err != nil:
		f.Close()
		done()
		return "", nil, fault.Unavailable("gitws: the index", err)
	}
	fi, serr := src.Stat()
	_, err = io.Copy(f, src)
	src.Close()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = serr
	}
	if err == nil {
		// The copy keeps the index's own time. Git trusts an entry whose
		// file is older than the index and compares the content of one
		// that is not; a copy dated now would make every entry look older
		// than it, and a file changed in the same second as it was last
		// recorded, to the same size, would be taken as unchanged.
		err = os.Chtimes(f.Name(), fi.ModTime(), fi.ModTime())
	}
	if err != nil {
		done()
		return "", nil, fault.Unavailable("gitws: a scratch index", err)
	}
	return f.Name(), done, nil
}

// Committed are the files a commit changed against its first parent (a
// first commit: every file it holds).
func (g *Git) Committed(ctx context.Context, clone, commit string) ([]FileStatus, error) {
	h, err := g.commitOf(ctx, clone, commit)
	if err != nil {
		return nil, err
	}
	out, err := g.run(ctx, clone, "diff-tree", "--no-commit-id", "--name-status", "-r", "-z", "--root", "-M", h)
	if err != nil {
		return nil, err
	}
	return nameStatus(out), nil
}
