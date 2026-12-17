package engine

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/proxy"
	"github.com/loaapp/workspace/engine/sandbox"
)

// A workspace's processes (docs/coding-tools-design.md §2.7, §3): each runs
// under the sandbox the node chooses for the workspace, in a process group
// of its own, with an environment built from scratch (fixedEnv, the proxy's
// variables, coding.env), reaching the network only through the
// workspace's endpoint of the node's proxy.

// envName is a variable's name coding.env may set.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// reservedEnv are the variables the module sets and coding.env may not:
// where the child's home and temp are, what it runs, how it reaches the
// network.
func reservedEnv() []string {
	return []string{"PATH", "HOME", "TMPDIR", MarkVar, "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"}
}

func reserved(name string) bool {
	for _, r := range reservedEnv() {
		if r == name {
			return true
		}
	}
	return false
}

// fixedEnv are the module's non-interactive variables (a pager is cat,
// progress bars and colour off, CI set), which coding.env may change.
func fixedEnv() map[string]string {
	lang := "C.UTF-8"
	if goruntime.GOOS == "darwin" {
		lang = "en_US.UTF-8"
	}
	return map[string]string{"LANG": lang, "TERM": "dumb", "PAGER": "cat", "GIT_PAGER": "cat", "LESS": "-R", "PIP_PROGRESS_BAR": "off",
		"TQDM_DISABLE": "1", "NO_COLOR": "1", "CI": "1", "GIT_TERMINAL_PROMPT": "0"}
}

// CodeEnvUnresolved is a reference of the policy's env that does not resolve: the
// command is refused, naming the variable.
const CodeEnvUnresolved = "unavailable.coding_env"

// live is what the engine holds of the workspace beside its state: its
// proxy endpoint, its running processes, its events.
type live struct {
	mu sync.Mutex
	// afterGroupKills, when a test has set it, is called by drop once the
	// groups are signalled and the lock is let go (export_test.go).
	afterGroupKills func()
	endpoint        *proxy.Endpoint
	procs           map[string]*process
	// ports are the loopback ports its processes bound, as the watcher
	// last read them.
	ports []int
	// refusedNew are the hosts the proxy refused since they were last read,
	// refusedAll since the engine was built (refused.go).
	refusedNew, refusedAll map[string]*Refused
	commands               int
	// redacting counts the commands whose output is being redacted, each
	// holding the values of its references until its output has ended.
	redacting int
	// fg are the foreground commands running now, and dropped says the
	// engine's Close has begun: nothing starts after it, and what runs is
	// killed by it.
	fg      map[*started]struct{}
	dropped bool
	// alive are the processes the engine started that have not been
	// reaped yet, settled is closed when one is reaped or a foreground call
	// answers (for Close, which waits for both), and finished says a Close
	// found everything ended and removed the short directories.
	alive    map[*started]struct{}
	settled  chan struct{}
	finished bool
	// mark is the workspace's part of the marker its commands carry, and
	// marks the commands marked so far (detach.go); detached is what each
	// command's end ended of what it had detached.
	mark  string
	marks uint64
	// probes is the directory of the files the sandbox's look asks about
	// (detach.go): set by the first command that runs under Seatbelt.
	probes   string
	detached map[*started][]Detached
	// The workspace's events (events.go): the newest MaxEventsKept, the
	// number of the newest, the epoch of this numbering, the highest number
	// a reader has been handed, whether a wake was taken and no read has
	// followed it, and whether a wake is owed at the next Watch.
	events []Event
	seq    uint64
	// preparations counts the commands prepared, to name each one's own
	// directory.
	preparations uint64
	epoch        string
	read         uint64
	woken        bool
	due          bool
}

// drop ends what the engine holds of the workspace: every process it
// started killed (a background process with reason), its endpoint closed;
// then it waits, for CloseBound at most on the engine's timer, for each of
// them to be reaped, each background process's end to be recorded, each
// foreground call to have answered and any change to the files to have
// finished (awaitEnds), and only then removes what it made under Runtime.
// At the bound it removes nothing and answers what was left. A drop after
// one that finished does nothing.
func (e *Engine) drop(reason string) *Unfinished {
	l := e.l
	l.mu.Lock()
	if l.finished {
		l.mu.Unlock()
		return nil
	}
	l.dropped = true
	procs := make([]*process, 0, len(l.procs))
	for _, p := range l.procs {
		procs = append(procs, p)
	}
	// every process says why it is killed before any group is signalled: a
	// monitor that sees a group's end reads the reason once, and a reason
	// set after the signal can come too late. p.mu is taken last and holds
	// nothing else, so it nests inside l.mu.
	for _, p := range procs {
		p.markKilling(reason)
	}
	for s := range l.alive {
		// a foreground command's own call answers that it was killed; a
		// background process's reason is set above
		killGroup(s.pgid())
	}
	if l.endpoint != nil {
		_ = l.endpoint.Close()
		l.endpoint = nil
	}
	l.mu.Unlock()
	if l.afterGroupKills != nil {
		l.afterGroupKills()
	}
	for _, p := range procs {
		p.kill(reason)
	}
	// what the workspace's commands detached from their groups, as far as
	// the look can see, ends with it too: once now, so that nothing it
	// holds (a pipe) keeps a monitor waiting, and once when the rest has
	// ended, for what was detached meanwhile
	looking, _ := e.Looks()
	looking = looking && e.anyMarked()
	var ended []Detached
	if looking {
		ended, _ = e.endDetached(e.ofWorkspace())
	}
	u := e.awaitEnds(procs, e.d.After(CloseBound))
	if looking {
		more, left := e.endDetached(e.ofWorkspace())
		ended = append(ended, more...)
		if len(left) > 0 {
			if u == nil {
				u = &Unfinished{Bound: CloseBound}
			}
			for _, d := range left {
				u.Left = append(u.Left, Unended{What: "detached", PID: d.PID, Command: d.Name})
			}
		}
	}
	if len(ended) > 0 {
		e.d.Logger.Info("engine: the workspace's close ended processes its commands had detached from their groups", slog.Int("count", len(ended)), slog.Any("processes", ended[:min(len(ended), MaxDetachedNames)]))
	}
	if u != nil {
		return u
	}
	l.mu.Lock()
	l.finished = true
	l.mu.Unlock()
	// the workspace's short directories (its temp, its sockets, its
	// commands' output files) end with it, whatever is in them; the
	// directory itself is the embedder's, and goes only when it is empty
	_ = os.RemoveAll(filepath.Join(e.d.Runtime, "t"))
	_ = os.RemoveAll(filepath.Join(e.d.Runtime, "ports"))
	removeProbe(e.d.Logger, filepath.Join(e.d.Runtime, "probes"), true)
	_ = os.RemoveAll(filepath.Join(e.d.Runtime, "out"))
	_ = os.Remove(e.d.Runtime)
	return nil
}

// foreground notes a foreground command that has started, so that Close
// kills it; what it answers notes its end. ok false: Close has begun, and
// the command is not to run on.
func (e *Engine) foreground(s *started) (done func(), ok bool) {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped {
		return nil, false
	}
	if l.fg == nil {
		l.fg = map[*started]struct{}{}
	}
	l.fg[s] = struct{}{}
	return func() {
		l.mu.Lock()
		delete(l.fg, s)
		l.settle()
		l.mu.Unlock()
	}, true
}

// enter counts a command running in the workspace, refused past
// MaxCommands; the func it answers counts it out.
func (e *Engine) enter() (func(), error) {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.commands >= MaxCommands {
		return nil, fault.Conflict(CodeTooMany, fmt.Sprintf("this workspace runs %d commands at once already, its limit", MaxCommands)).WithRetryable(true)
	}
	l.commands++
	return func() {
		l.mu.Lock()
		l.commands--
		l.mu.Unlock()
	}, nil
}

// dirs are a workspace's directories outside its clone: temp (HOME, TMPDIR
// and its processes' output under it; writable in the sandbox) and run
// (short, for Unix sockets: the proxy's, the ports bubblewrap's helper
// publishes).
type dirs struct {
	temp, home, tmp, out string
	run, ports           string
	// probes is the directory of the files a Seatbelt profile allows an
	// operation on, so that the engine can ask a process's sandbox whose
	// it is (detach.go); outside the temp, which every command may write.
	probes string
}

func (e *Engine) dirsOf() (dirs, error) {
	run := e.d.Runtime
	// the temp is short too: a tool that makes a socket under TMPDIR
	// (Playwright's) needs the path to fit
	base := filepath.Join(run, "t")
	d := dirs{temp: base, home: filepath.Join(base, "home"), tmp: filepath.Join(base, "tmp"), out: filepath.Join(base, "out"), run: run}
	d.ports = filepath.Join(d.run, "ports")
	d.probes = filepath.Join(d.run, "probes")
	for _, p := range []string{d.home, d.tmp, d.out, d.ports, d.probes} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return dirs{}, fault.Unavailable("coding: the workspace's directories", err)
		}
	}
	// the real paths (macOS's /tmp is /private/tmp): what a sandbox's
	// rules compare and a tool that resolves its paths sees
	if real, err := filepath.EvalSymlinks(run); err == nil && real != run {
		rel := func(p string) string { return filepath.Join(real, strings.TrimPrefix(p, run)) }
		d.temp, d.home, d.tmp, d.out, d.run, d.ports, d.probes = rel(d.temp), rel(d.home), rel(d.tmp), rel(d.out), real, rel(d.ports), rel(d.probes)
	}
	return d, nil
}

// endpoint is the workspace's endpoint of the node's proxy, opened on its
// first command; nil on a node without a proxy (no network at all).
func (e *Engine) endpoint(p Policy, d dirs) (*proxy.Endpoint, error) {
	if e.d.Proxy == nil {
		return nil, nil
	}
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.endpoint != nil {
		return l.endpoint, nil
	}
	ep, err := e.d.Proxy.Open(proxy.Rules{Allow: p.Allow, Record: e.connection, Loopback: func() []int { return e.boundPorts() },
		PortSocket: func(port int) string {
			// each command publishes into a directory of its own
			socks, _ := filepath.Glob(filepath.Join(d.ports, "*", fmt.Sprintf("%d.sock", port)))
			if len(socks) > 0 {
				return socks[0]
			}
			return ""
		}}, d.run)
	if err != nil {
		return nil, fault.Unavailable("coding: the workspace's proxy endpoint", err)
	}
	l.endpoint = ep
	return ep, nil
}

// NetworkRefusals are the connections the workspace's proxy refused since
// the last read.
func (e *Engine) NetworkRefusals() []string {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.endpoint == nil {
		return nil
	}
	return l.endpoint.Refusals()
}

// secretLabel is the text that stands in output for the value of the secret
// in the variable name.
func (e *Engine) secretLabel(name string) string {
	if e.d.SecretLabel != nil {
		return e.d.SecretLabel(name)
	}
	return PlainSecretLabel(name)
}

// PlainSecretLabel is a secret's variable name in brackets: what stands for
// its value in output unless the embedder says otherwise.
func PlainSecretLabel(name string) string { return "[" + name + "]" }

// childEnv is the child's whole environment, the same environment bare
// (without the variables whose values are references: the exposed secrets),
// and the values of its references, each by the text that stands for it in
// output (what a command's output is redacted of). The two environments are
// one environment, less those variables, so that they cannot differ in
// anything else.
func (e *Engine) childEnv(ctx context.Context, p Policy, d dirs, ep *proxy.Endpoint, mark string, call CallEnv) (env, bare []string, secrets map[string]string, err error) {
	vars := fixedEnv()
	refs := map[string]bool{}
	secrets = map[string]string{}
	names := make([]string, 0, len(p.Env))
	for n := range p.Env {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		v := p.Env[n]
		if !envName.MatchString(n) || reserved(n) {
			continue // refused at the put; an old row's is dropped, never set
		}
		if e.d.IsSecretRef != nil && e.d.IsSecretRef(v) {
			if e.d.Secrets == nil {
				return nil, nil, nil, fault.New(CodeEnvUnresolved, fmt.Sprintf("the variable %s is a reference to a secret and this engine resolves none: the command was not run", n)).WithRetryable(false)
			}
			got, err := e.d.Secrets(ctx, v)
			if err != nil {
				return nil, nil, nil, fault.New(CodeEnvUnresolved, fmt.Sprintf("the secret for the variable %s does not resolve (%s): the command was not run", n, v)).WithRetryable(false)
			}
			if got != "" {
				secrets[e.secretLabel(n)] = got
			}
			v = got
			refs[n] = true
		}
		vars[n] = v
	}
	// the values the call brought, which are references' values in all but
	// where they came from: redacted from output by the label of their name,
	// and not in the bare environment
	for _, n := range call.names() {
		v := call[n]
		if v != "" {
			secrets[e.secretLabel(n)] = v
		}
		vars[n] = v
		refs[n] = true
	}
	vars["PATH"], vars["HOME"], vars["TMPDIR"] = e.d.PATH, d.home, d.tmp
	// the command's marker: what it detaches is found by it (detach.go)
	vars[MarkVar] = mark
	if vars["PATH"] == "" {
		vars["PATH"] = "/usr/bin:/bin:/usr/sbin:/sbin"
	}
	if ep != nil {
		httpProxy, socks := "http://"+ep.Addr, "socks5h://"+ep.Addr
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
			vars[k] = httpProxy
		}
		vars["ALL_PROXY"], vars["all_proxy"] = socks, socks
		// loopback goes through the proxy too: it admits the workspace's own ports
		vars["NO_PROXY"], vars["no_proxy"] = "", ""
	}
	return environ(vars, nil), environ(vars, refs), secrets, nil
}

// environ is vars as a process's environment, sorted, without the variables
// in leave.
func environ(vars map[string]string, leave map[string]bool) []string {
	out := make([]string, 0, len(vars))
	for k, v := range vars {
		if !leave[k] {
			out = append(out, k+"="+v)
		}
	}
	sort.Strings(out)
	return out
}

// readable are the paths a sandboxed process reads even inside the hidden
// directories: the repository's own git directory when it is outside the
// root (a work tree of a mirror, or of a clone a person has, whose .git file
// points there) and, for each directory on the PATH under a hidden one, its
// parent (a toolchain's bin links into its lib).
func (e *Engine) readable(ctx context.Context) []string {
	out := []string{}
	if g, err := e.GitOrRefusal(); err == nil {
		if d, err := g.CommonDir(ctx, e.root); err == nil && d != "" && !within(e.root, d) {
			out = append(out, d)
		}
	}
	for _, p := range filepath.SplitList(e.d.PATH) {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		for _, h := range e.hidden() {
			if within(h, p) {
				out = append(out, filepath.Dir(p))
			}
		}
	}
	return out
}

// hidden are the directories no sandboxed process reads: the running user's
// home, what the embedder names (where other workspaces and the engine's own
// files live), and the workspace's short directory, of which a command sees
// only its own temporary part.
func (e *Engine) hidden() []string {
	var out []string
	if e.d.UserHome != "" {
		out = append(out, e.d.UserHome)
	}
	out = append(out, e.d.Hidden...)
	return append(out, e.d.Runtime)
}

func within(root, p string) bool {
	root, p = filepath.Clean(root), filepath.Clean(p)
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// prepared is one command ready to run: the strategy's Run, the
// environment and the values to redact, the environment without the exposed
// secrets (bare, which holds no value), the workspace's directories.
type prepared struct {
	run      *sandbox.Run
	env      []string
	bare     []string
	secrets  map[string]string
	dirs     dirs
	endpoint *proxy.Endpoint
	root     string
	// ports is the directory the command's own bound ports are published
	// into, where its network is its own ("": it has none of its own).
	// It is the command's alone: what is in it is what that command
	// listens on, and it is removed when the command is done.
	ports string
	// mark is the value of MarkVar its commands carry.
	mark string
	// probe is the command's own probe file under Seatbelt ("" elsewhere),
	// removed when the command is done.
	probe string
	// log is where what a removal could not do is said
	log *slog.Logger
	// dropped says DropSecrets (or Close) has let go of the values: a
	// command built after it has the bare environment, and a redactor
	// asked for after it would have none to redact with.
	dropped bool
}

// prepare readies a command of w: the sandbox the node chooses (or
// unavailable.sandbox: nothing runs), the endpoint, the environment.
func (e *Engine) prepare(ctx context.Context, env CallEnv) (*prepared, error) {
	return e.prepareWith(ctx, env, nil)
}

// prepareWith is prepare with the policy changed by edit before the
// strategy prepares it.
func (e *Engine) prepareWith(ctx context.Context, call CallEnv, edit func(*sandbox.Policy)) (*prepared, error) {
	if e.isClosed() {
		return nil, errClosed()
	}
	if err := e.CheckCallEnv(call); err != nil {
		return nil, err
	}
	p := e.policy
	strategy, err := e.Strategy()
	if err != nil {
		return nil, err
	}
	d, err := e.dirsOf()
	if err != nil {
		return nil, err
	}
	ep, err := e.endpoint(p, d)
	if err != nil {
		return nil, err
	}
	mark := e.nextMark()
	env, bare, secrets, err := e.childEnv(ctx, p, d, ep, mark, call)
	if err != nil {
		return nil, err
	}
	t, err := e.tree()
	if err != nil {
		return nil, err
	}
	pol := sandbox.Policy{Root: e.root, Temp: d.temp, Readable: e.readable(ctx), Hidden: e.hidden(), DenyRead: p.DenyRead, Fold: t.Folds(),
		Protected: sortedKeys(e.d.Protected)}
	ports := ""
	if ep != nil {
		// a directory of this command's own for the ports it binds: one
		// shared by the workspace would give every process every port
		l := e.l
		l.mu.Lock()
		l.preparations++
		n := l.preparations
		l.mu.Unlock()
		ports = filepath.Join(d.ports, fmt.Sprintf("c%d", n))
		if err := os.MkdirAll(ports, 0o700); err != nil {
			return nil, fault.Unavailable("engine: the command's ports directory", err)
		}
		pol.Network = sandbox.Network{Proxy: ep.Addr, Socket: ep.Socket, Loopback: e.boundPorts(), Ports: ports, Mirror: d.ports}
	}
	probe := ""
	if strategy.Name() == sandbox.Seatbelt {
		// the files the sandbox's look asks about: the workspace's, and
		// this command's, which no other command's profile allows
		w := probeOf(d.probes, e.workspaceMark())
		c := probeOf(d.probes, mark)
		for _, f := range []string{w.path, c.path} {
			if err := os.WriteFile(f, nil, 0o600); err != nil {
				_ = os.RemoveAll(ports)
				return nil, fault.Unavailable("engine: the command's probe file", err)
			}
		}
		pol.Probes = []string{w.path, c.path}
		probe = c.path
		l := e.l
		l.mu.Lock()
		l.probes = d.probes
		l.mu.Unlock()
	}
	if edit != nil {
		edit(&pol)
	}
	run, err := strategy.Prepare(pol)
	if err != nil {
		if ports != "" {
			_ = os.RemoveAll(ports)
		}
		if probe != "" {
			removeProbe(e.d.Logger, probe, false)
		}
		return nil, err
	}
	return &prepared{run: run, env: env, bare: bare, secrets: secrets, dirs: d, endpoint: ep, root: e.root, ports: ports, mark: mark, probe: probe, log: e.d.Logger}, nil
}

// takeValues hands over the values of the command's references, the text
// that stands for each to the value, and lets go of every copy pr holds:
// that map, and the environment, which holds them too. A command of the
// engine's own calls it once the command has started, and its output's
// redactor holds the values from then on.
func (pr *prepared) takeValues() map[string]string {
	values := pr.secrets
	pr.secrets = nil
	clear(pr.env)
	pr.env = nil
	return values
}

// redacting counts a command whose output is being redacted, and answers
// what counts it out.
func (e *Engine) redacting() func() {
	l := e.l
	l.mu.Lock()
	l.redacting++
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		l.redacting--
		l.mu.Unlock()
	}
}

// command is argv under pr in dir, in a process group of its own.
func (pr *prepared) command(argv []string, dir string) *exec.Cmd {
	if pr.dropped {
		return pr.commandIn(argv, dir, pr.bare)
	}
	return pr.commandIn(argv, dir, pr.env)
}

// commandIn is command with the environment env: pr's whole one, or its
// bare one.
func (pr *prepared) commandIn(argv []string, dir string, env []string) *exec.Cmd {
	if dir == "" {
		dir = pr.root
	}
	full := pr.run.Wrap(argv, dir)
	cmd := exec.Command(full[0], full[1:]...)
	cmd.Dir, cmd.Env = dir, append([]string{}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// Command is argv as the workspace runs it (in dir, "" its root), and what
// to call when it is done: for a test, or a caller that runs the process
// itself.
func (e *Engine) Command(ctx context.Context, argv []string, dir string) (*exec.Cmd, func(), error) {
	pr, err := e.prepare(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	return pr.command(argv, dir), func() { _ = pr.Close() }, nil
}
