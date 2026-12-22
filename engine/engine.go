// Package engine is the workspace engine: one engine is one workspace, a
// directory on this machine that usually holds a git work tree. The engine
// performs the workspace's operations (read, write, edit, patch, outline,
// list, glob, grep, shell, process, status, diff, log, commit, checkout,
// push), runs its commands under a sandbox and behind a proxy endpoint of
// its own, keeps its background processes, and answers each operation with a
// Reply (the result or the refusal, the facts to emit, what the caller's
// record of the workspace takes).
//
// It is a library: built from its Config, it opens no listener, reads no
// flag, keeps no package state and starts no ticker, and it knows nothing of
// who calls it: no session, no app, no tenant. What it must find again after
// it stops is its State (engine/state), which its embedder opens and hands
// in; everything else is handed in at every New, so the embedder's settings
// of the day always win.
//
// It does not put a repository in place and does not take one away: that is
// gitws.Place, PlaceAt and Remove, which an embedder calls before New and
// after Close. It keeps no record of workspaces: an embedder with many keeps
// its own, and an engine for each that is in use.
//
// The seam for a caller that extends it: Register adds an operation beside
// the engine's own, Do is the one place every operation passes, Config.Events
// and EventsAfter tell the caller what its processes did and Config.Output
// what they print, and Prepare runs a caller's command under the workspace's
// confinement.
//
// It imports its own error (fault) and its own leaves (files, gitws,
// sandbox, proxy, state), and nothing of an embedder's.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/proxy"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/engine/state"
)

// Call is one operation's call: its id (the key a repeat is known by, and
// the name of its output stream).
type Call struct {
	ID string
	// Approved is the ApprovalKey of a command that a person approved, as
	// the embedder says: the engine believes it and runs that command, and
	// only that one, though its rule would hold it. The embedder sets it; it
	// is never taken from the arguments a caller sent, so a caller cannot
	// approve its own command. Empty: nothing is approved.
	Approved string
	// Env is environment values for this call alone, which a shell command or
	// a started process runs with (see CallEnv, CheckCallEnv). The embedder
	// resolves them on its side and sets them; like Approved they are never
	// taken from the arguments a caller sent. The engine redacts them from the
	// command's output as it is taken in, and keeps them nowhere. Only shell
	// and Start read them.
	Env CallEnv
}

// Handler performs one operation on the workspace. A refusal is its error,
// which Do's callers turn into the Reply the asker reads; a failure of the
// engine's own (its state cannot be written) is an error too, and they are
// told apart by their code.
type Handler func(ctx context.Context, call Call, args json.RawMessage) (Reply, error)

// Config is what an engine is built over: one workspace.
type Config struct {
	// Root is the workspace's directory, absolute, and there.
	Root string
	// State is what the engine must find again after it stops: its
	// processes, their output, what an operation kept (engine/state). The
	// embedder opens it (state/files in a directory outside the root, under a
	// path Hidden covers) and the engine closes it at Close, which gives its
	// lock back.
	State state.State
	// Policy is the workspace's settings, already valid (Policy.Validate):
	// New refuses one that is not.
	Policy Policy
	// Branch is the branch the workspace works on: push pushes it and no
	// other. Empty: the branch git says the tree is on, and push is refused.
	// Local says the tree works beside a clone a person has, so the branch
	// is in their clone already and a push is theirs to make.
	Branch string
	// SaveBranch is the ref Save pushes to, "" for the workspace's own branch.
	// Set, a save never writes Branch: the branch is written only by a push the
	// policy allows (git_push), so work nobody has approved is never on a branch
	// somebody consumes. It is another name than Branch.
	SaveBranch string
	Local      bool
	// Author is who the engine's commits are by.
	Author gitws.Identity
	Clock  Clock
	IDs    IDGen
	// Git is the machine's git; nil refuses the git operations and the file
	// listings that ask git, with GitMissing as the reason.
	Git        *gitws.Git
	GitMissing string
	// Quota is the bytes the tree may hold (0: DefaultQuota).
	Quota int64
	// Limiter is a ceiling this engine shares with others on the machine: it
	// is asked before a background process starts. Nil: no ceiling but the
	// workspace's own.
	Limiter *Limiter
	// hosted sandbox is the machine's sandboxes (sandbox.Detect, what the embedder
	// allows), made once and shared: every command runs under the strategy it
	// chooses for the policy. Nil refuses every command
	// (unavailable.sandbox).
	Sandbox *sandbox.Node
	// Proxy is the egress proxy, shared: the workspace gets an endpoint of
	// it, its processes' only route out. Nil: no network at all.
	Proxy *proxy.Proxy
	// Runtime is a short directory of this workspace's own, for its Unix
	// sockets (the proxy's, bubblewrap's published ports) and its commands'
	// HOME and TMPDIR: a socket's path is at most 104 bytes. The engine makes
	// what it needs under it and removes that at Close.
	Runtime string
	// Hidden are the directories no command of the workspace reads: where
	// other workspaces and the engine's own files live. UserHome, the
	// running user's home, is hidden too. The repository's own git directory
	// stays readable wherever it is.
	Hidden []string
	// Snapshots, when set, has the engine take a snapshot of the tree
	// before and after every command started with Start, and lets Restore
	// put the files back (snapshots.go). Nil: none are taken.
	Snapshots *Snapshots
	// Connections, when set, is told of each connection a command asked
	// for to a host outside the machine, once it is decided: the host, the
	// port, whether it was allowed. Never a path, a header or a body: the
	// proxy tells none (proxy.Connection). It is how an embedder keeps a
	// record of what a workspace reached and what it was refused. Nil:
	// nothing is told.
	Connections func(proxy.Connection)
	// Remote, when set, is the one remote the gated git operations talk to
	// (Fetch, PushBranch; remote.go). Nil: there are none.
	Remote *Remote
	// Restored, when set, says the tree opened at the head of the remote's
	// branch of the workspace's own name, which the remote already had (the
	// work a save may have pushed): the engine's `workspace` says so, and what
	// a save never carries. It claims no more than that the branch was there.
	// Nil: the branch began at a ref.
	Restored *Restored
	// Unheld says no command is held for a person's approval: neither the
	// built-in destructive set nor the policy's patterns is judged, and no
	// command is refused CodeNeedsApproval. It is for an embedder that has
	// nobody to ask. A command's text only ever decided when to ask; what a
	// command may do is the confinement's to decide, and still is.
	Unheld bool
	// Protected are names of files and directories that no operation and
	// no command writes, at any depth, beside the engine's own protected
	// list: an embedder's own configuration files, each with why as a
	// refusal says it ("": the owner protects it).
	Protected map[string]string
	UserHome  string
	// PATH is the children's PATH; Bash the machine's bash (never a login
	// shell; "": /bin/bash).
	PATH string
	Bash string
	// MaxTimeout and MaxOutputChars are the embedder's ceilings over the
	// policy's shell limits (0: none past the defaults); MaxOutputBytes is
	// what a command may print before it is killed (0:
	// DefaultMaxOutputBytes).
	MaxTimeout     time.Duration
	MaxOutputChars int
	MaxOutputBytes int64
	// LostReason is why a process New finds running in the state is lost
	// ("": the engine stopped while it ran).
	LostReason string
	// Check runs a policy's check command on an edited file; nil: the
	// engine's own, through the shell.
	Check files.CheckRunner
	// Disk is what the engine's changes to the workspace's files do to the
	// filesystem. Nil: the machine's (files.OSDisk). A test hands in one that
	// fails where it says.
	Disk files.Disk
	// Verified, when set, is told when a change to the files has been
	// verified and is about to be held and applied, with its paths: for a
	// test that writes one in between, as a command may (files.Options).
	Verified func(paths []string)
	// Output takes a running command's output as it comes, by the asking
	// call (nil: none).
	Output func(call string, chunk []byte)
	// Events is the wake: the workspace has events up to the number upTo, to
	// be read with EventsAfter (events.go). upTo is a hint: it is the newest
	// number when the wake was made, and the read says where the reader
	// stands. Wakes are made one at a time, in order, outside the engine's
	// locks; the embedder returns soon. After a wake was taken, the workspace
	// is not woken again until EventsAfter has been called. An error is
	// logged and the wake is made again at the next Watch. Nil: nobody is
	// woken, and the events are there to be read all the same.
	Events func(ctx context.Context, upTo uint64) error
	// Secrets resolves a reference (the push credential, a variable of the
	// policy's env) at the call that needs it. The scope it resolves in is
	// the resolver's own: the embedder makes one for each workspace.
	Secrets func(ctx context.Context, ref string) (string, error)
	// IsSecretRef says whether a value of the policy's env is a reference
	// to resolve through Secrets at each command, or a literal handed to the
	// child as it is. The form of a reference is the embedder's, so the
	// embedder says. Nil: every value is a literal.
	IsSecretRef func(v string) bool
	// SecretLabel is the text that stands in a command's output for the
	// value of the secret in the variable name. Nil: the variable's name in
	// brackets, `[NPM_TOKEN]`. An embedder whose own configuration names
	// the variable otherwise says so here.
	SecretLabel func(name string) string
	// After is the timer the engine waits on (nil: time.After).
	After func(time.Duration) <-chan time.Time
	// Logger is the engine's log; nil discards.
	Logger *slog.Logger
}

// socketUnder is the longest name the engine gives a socket under its
// runtime directory: a command's published port,
// /ports/c<the command's number>/<port>.sock.
const socketUnder = len("/ports/c9999999/65535.sock")

// SocketPathMax is the most characters a Unix socket's path holds on this
// system.
func SocketPathMax() int {
	if runtime.GOOS == "linux" {
		return 107
	}
	return 103 // macOS and the BSDs
}

// SocketRoom is how many characters too long dir is to be an engine's
// runtime directory (Config.Runtime), 0 when it fits: the engine's sockets
// live under it, and a socket's path is short. The directory is measured as
// it resolves, since that is the path a socket is bound at.
func SocketRoom(dir string) int {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return max(0, len(dir)+socketUnder-SocketPathMax())
}

// DefaultQuota is a tree's size limit when the embedder sets none: 2 GiB.
const DefaultQuota int64 = 2 << 30

// CodeClosed is an operation on an engine after its Close. An embedder maps
// it to its own answer for a workspace that has ended.
const CodeClosed = "conflict.workspace_closed"

// Engine is one workspace's engine. Safe for concurrent use.
type Engine struct {
	d Config
	// git is Config.Git as this workspace's policy sees it (Hiding)
	git    *gitws.Git
	root   string
	policy Policy

	mu     sync.Mutex
	ops    map[string]Handler
	closed bool
	// svc is the context the engine's own work runs under (a process's
	// monitor, a wake): it lasts until Close has ended every process.
	svc    context.Context
	cancel context.CancelFunc
	// l is what the engine holds of the workspace beside its state: its
	// endpoint, its running processes, its events (env.go).
	l *live
	// wakeMu makes the wakes one at a time and in order (events.go).
	wakeMu sync.Mutex
	// starts makes one at a time the starts of commands whose calls carry
	// an id (command.go).
	starts sync.Mutex
	// ids makes one at a time the taking of a process's id (process.go).
	ids sync.Mutex
	// snap is the state of the engine's snapshots (snapshots.go).
	snap snapshots
	// change is the change lock, taken without waiting by every change to
	// the workspace's files; receipts is the number of the last receipt
	// begun (change.go).
	change   sync.Mutex
	receipts atomic.Int64
	// save holds the one save that is running; a second waits for it
	// (save.go).
	save chan struct{}
	// checkHeld is the check that holds the change lock, while one runs
	// (check.go).
	checkHeld checkHold
	// repoDirs are the repository's directories outside the root, asked of
	// git once (env.go).
	repoOnce sync.Once
	repoDirs []string
}

// New checks c, applies its defaults, and brings the workspace up from its
// state: every process the state says was running is ended if it still runs,
// marked lost with LostReason, and an event raised for it. The wake for
// those events is owed and is made at the first Watch, when the embedder
// holds the engine. Then every change to the files a stop cut short is put
// back, or let go where something else wrote its files since
// (recoverChanges). ctx bounds the construction only.
//
// New starts nothing of its own: no process, no ticker. The embedder calls
// Watch on its own tick while the engine lives, and Close when the workspace
// is no longer in use.
func New(ctx context.Context, c Config) (*Engine, error) {
	if c.State == nil || c.Clock == nil || c.IDs == nil {
		return nil, fault.Internal("engine: a state, a clock and ids are required", nil)
	}
	if !filepath.IsAbs(c.Root) {
		return nil, fault.Invalid("the workspace's root is an absolute path", fault.FieldDetail("root", "format", "an absolute path"))
	}
	if fi, err := os.Stat(c.Root); err != nil || !fi.IsDir() {
		return nil, fault.Invalid("the workspace's root is not a directory that is there", fault.FieldDetail("root", "not_found", c.Root))
	}
	if c.Runtime == "" || !filepath.IsAbs(c.Runtime) {
		return nil, fault.Invalid("the workspace needs a short directory of its own for its sockets and its commands' temporary files",
			fault.FieldDetail("runtime", "required", "an absolute path"))
	}
	if over := SocketRoom(c.Runtime); over > 0 {
		// said now: a socket whose path does not fit fails later, in the
		// middle of a command, as a failure nobody can read
		return nil, fault.Invalid(fmt.Sprintf(
			"the workspace's runtime directory, %s, is %d characters too long: the engine makes Unix sockets under it, and a socket's path holds at most %d characters on this system (the directory may be at most %d)",
			c.Runtime, over, SocketPathMax(), SocketPathMax()-socketUnder),
			fault.FieldDetail("runtime", "too_long", fmt.Sprintf("at most %d characters", SocketPathMax()-socketUnder)))
	}
	if err := c.Policy.Validate(); err != nil {
		return nil, err
	}
	if err := c.checkBounds(); err != nil {
		return nil, err
	}
	if c.SaveBranch != "" && (c.SaveBranch == c.Branch || strings.TrimPrefix(c.Branch, "refs/heads/") == c.SaveBranch || strings.HasPrefix(c.SaveBranch, "-") || strings.ContainsAny(c.SaveBranch, " \t\r\n\x00")) {
		return nil, fault.Invalid("the save branch is a ref of its own: a name git can be given, and not the workspace's branch", fault.FieldDetail("save_branch", "format", "another branch name"))
	}
	if c.Remote != nil {
		if err := c.Remote.check(); err != nil {
			return nil, err
		}
	}
	for name := range c.Protected {
		if !files.ProtectedName(name) {
			return nil, fault.Invalid(fmt.Sprintf("%q is not a name the protected list can hold: the name of a file or a directory, not a path or a pattern", name),
				fault.FieldDetail("protected", "format", "a file's or a directory's name"))
		}
	}
	if c.Quota <= 0 {
		c.Quota = DefaultQuota
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.After == nil {
		c.After = time.After
	}
	if c.Git != nil {
		noticeGit(ctx, c.Git, c.Logger)
	}
	e := &Engine{d: c, root: c.Root, policy: c.Policy, save: make(chan struct{}, 1)}
	if c.Git != nil {
		// the engine's git never commits or pushes what the owner hides from
		// reading (docs/decisions/2026-12-15-decision-deny-read-git.md)
		hidden, err := files.HiddenMatcher(c.Policy.DenyRead)
		if err != nil {
			return nil, err
		}
		e.git = c.Git.Hiding(hidden)
	}
	e.svc, e.cancel = context.WithCancel(context.Background())
	// a numbering of its own for the events of this engine (Cursor)
	e.l = &live{procs: map[string]*process{}, epoch: c.IDs.NewID(), refusedNew: map[string]*Refused{}, refusedAll: map[string]*Refused{}}
	e.ops = map[string]Handler{
		OpRead: e.read, OpWrite: e.write, OpEdit: e.edit, OpPatch: e.patch, OpList: e.list, OpOutline: e.outline, OpGlob: e.glob, OpGrep: e.grep,
		OpStatus: e.status, OpDiff: e.diff, OpLog: e.log, OpCommit: e.commit, OpCheckout: e.checkout, OpPush: e.push, OpShell: e.shell, OpProcess: e.processOp,
	}
	if err := e.recover(ctx); err != nil {
		e.cancel()
		return nil, err
	}
	if err := e.recoverChanges(ctx); err != nil {
		e.cancel()
		return nil, err
	}
	return e, nil
}

// Register adds an operation beside the engine's own, or replaces one: h
// is what Do calls for op. It is called while the engine is being put
// together, before any operation runs.
func (e *Engine) Register(op string, h Handler) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ops[op] = h
}

// Handles says the engine has an operation named op.
func (e *Engine) Handles(op string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.ops[op]
	return ok
}

// Do performs op on the workspace: the one place every operation passes. An
// operation the engine does not have is req.invalid; any operation after
// Close is CodeClosed.
func (e *Engine) Do(ctx context.Context, call Call, op string, args json.RawMessage) (Reply, error) {
	e.mu.Lock()
	h, ok := e.ops[op]
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return Reply{}, errClosed()
	}
	if !ok {
		return Reply{}, fault.Invalid("a workspace has no operation "+op, fault.FieldDetail("op", "unknown", op))
	}
	return h(ctx, call, args)
}

func errClosed() error {
	return fault.Conflict(CodeClosed, "the workspace is closed: its engine was stopped").WithRetryable(false)
}

// isClosed says Close has begun.
func (e *Engine) isClosed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed
}

// Method is Do with its answer encoded, a refusal a reply.
func (e *Engine) Method(ctx context.Context, call Call, op string, args json.RawMessage) (json.RawMessage, error) {
	r, err := e.Do(ctx, call, op, args)
	if err != nil {
		return Encode(Refusal(err))
	}
	return Encode(r, nil)
}

// Close ends the engine: every process it started is killed (a
// background process with reason, its end recorded), the proxy endpoint
// closed, the state closed, which gives its lock back, and, once every
// process it ended has been reaped, every call that ran one has answered
// and any change to the files has finished, what it made under Runtime is
// removed. When Close returns nil every process the workspace started that
// the engine can reach has ended and no call is reading the workspace's
// files; the embedder may remove its directories. What the engine can
// reach is what it tracks (the processes it started, and their groups)
// and what its look for the workspace's marker finds (detach.go): a
// process a command started that left the command's group is found by the
// look on Linux unless it cleared the marker, and on macOS only when its
// program is not one of the system's own; only under bubblewrap, whose PID
// namespace ends with the command, is every such process sure to have
// ended. So on macOS and with no confinement a removal of the tree can
// still race a detached process the look did not find (docs/embedders.md,
// "Closing an engine").
//
// Close waits for CloseBound at most, on the engine's timer, whatever ctx
// says: a context that is done does not shorten the wait or skip the
// removals. At the bound it stops waiting, removes nothing, and answers an
// *Unfinished naming what had not ended; a later Close waits again. It
// makes no commit and does nothing to a tree that is dirty: an embedder
// that wants a last checkpoint asks for one first (Checkpoint). Every
// operation after it is refused with CodeClosed. A Close after one that
// answered nil does nothing.
func (e *Engine) Close(ctx context.Context, reason string) error {
	e.mu.Lock()
	again := e.closed
	e.closed = true
	e.mu.Unlock()
	if reason == "" {
		reason = "the workspace was closed"
	}
	u := e.drop(reason)
	if again {
		if u != nil {
			return u
		}
		return nil
	}
	e.cancel()
	err := e.d.State.Close()
	if u != nil {
		return errors.Join(u, err)
	}
	return err
}

// Git is the engine's git, nil on a machine without one.
func (e *Engine) Git() *gitws.Git { return e.git }

// Root is the workspace's directory.
func (e *Engine) Root() string { return e.root }

// CommandPath is the PATH a command of the workspace is given.
func (e *Engine) CommandPath() string {
	if e.d.PATH != "" {
		return e.d.PATH
	}
	return "/usr/bin:/bin:/usr/sbin:/sbin"
}

// Policy is the policy the engine was built with.
func (e *Engine) Policy() Policy { return e.policy }

// Restored says the workspace's tree opened at the head of a branch the remote
// already had, and which; nil when it did not (Config.Restored).
func (e *Engine) Restored() *Restored { return e.d.Restored }

// Restored is what an embedder says of a tree that opened at the head of a
// branch the remote already had.
type Restored struct {
	// From is the branch, and At the commit it opened at: the head of the
	// remote's branch of that name.
	From, At string
	// SavedAt is when that commit was made, UTC.
	SavedAt time.Time
}

// hosted sandboxes is the machine's sandboxes, nil on an engine built without
// them.
func (e *Engine) Sandboxes() *sandbox.Node { return e.d.Sandbox }

// Clock is the engine's clock.
func (e *Engine) Clock() Clock { return e.d.Clock }

// After is the engine's timer.
func (e *Engine) After(d time.Duration) <-chan time.Time { return e.d.After(d) }

// Logger is the engine's log.
func (e *Engine) Logger() *slog.Logger { return e.d.Logger }

// Limiter is a ceiling several engines share: the background processes
// running on one machine. Safe for concurrent use.
type Limiter struct {
	mu  sync.Mutex
	max int
	n   int
}

// NewLimiter is a ceiling of max.
func NewLimiter(max int) *Limiter { return &Limiter{max: max} }

// Max is the ceiling; Running how many places are taken.
func (l *Limiter) Max() int { return l.max }

// Running is how many places are taken now.
func (l *Limiter) Running() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n
}

// take takes one place, false when there is none.
func (l *Limiter) take() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n >= l.max {
		return false
	}
	l.n++
	return true
}

func (l *Limiter) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n > 0 {
		l.n--
	}
}

// noticeGit says, once for a git, where its version is outside those the
// snapshot's retry was tried on (gitws.ChangedUnderTried): a git that words
// a file changing under it otherwise falls back to a snapshot that is not
// tried again, and this is where that is noticed, not in a failure. It
// fails nothing and refuses nothing; it names versions only.
func noticeGit(ctx context.Context, g *gitws.Git, log *slog.Logger) {
	found, outside := g.Untried(ctx)
	if !outside {
		return
	}
	tried := gitws.ChangedUnderTried[0] + " to " + gitws.ChangedUnderTried[len(gitws.ChangedUnderTried)-1]
	means := "it may word a file that changed while it read the tree otherwise, and a snapshot taken while files change may then fail where it would have been tried again; nothing else changes"
	if found == "" {
		log.WarnContext(ctx, "engine: git's version could not be read, so it may be outside the versions the snapshot's retry was tried on ("+tried+"): "+means,
			slog.String("tried", tried))
		return
	}
	log.WarnContext(ctx, "engine: git "+found+" is outside the versions the snapshot's retry was tried on ("+tried+"): "+means,
		slog.String("found", found), slog.String("tried", tried))
}
