package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/loaapp/workspace/egress"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/proxy"
	"github.com/loaapp/workspace/engine/sandbox"
	statefiles "github.com/loaapp/workspace/engine/state/files"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// The bounds of the daemon's serving. Nothing in it waits without one on
// something outside it.
const (
	// headerTimeout and bodyTimeout bound the reading of a request.
	headerTimeout = 10 * time.Second
	bodyTimeout   = 60 * time.Second
	// answerMargin is how long past the call bound a response may take to
	// be written before the connection is given up.
	answerMargin = 60 * time.Second
	// idleTimeout closes a connection nobody uses.
	idleTimeout = 2 * time.Minute
	// maxBody is the most a request may carry: the text of one call, with
	// room for its envelope.
	maxBody = 1 << 20
	// stopBound is how long a stop waits for calls in flight to answer.
	stopBound = 10 * time.Second
	// buildBound bounds putting the engine together: git, the probes of the
	// confinement, the recovery of what a crash left.
	buildBound = 60 * time.Second
	// watchEvery is the engine's tick: the ports its processes listen on,
	// the tree against its quota.
	watchEvery = engine.DefaultWatchEvery
)

// Deps is what main hands the daemon: nothing of these is made here.
type Deps struct {
	// Clock is the clock; IDs makes the ids of what the engine starts.
	Clock engine.Clock
	IDs   engine.IDGen
	// Helper is the argv that runs this binary as the confinement's helper
	// (the binary's own path and sandbox.HelperArg).
	Helper []string
	// GOOS is the machine's OS (runtime.GOOS).
	GOOS string
	// Logger takes the daemon's record and its own words. Nil discards.
	Logger *slog.Logger
	// Version is the build's, said to a client.
	Version string
	// Ticker starts a ticker; nil is the real one.
	Ticker func(every time.Duration) (ticks <-chan time.Time, stop func())

	// remote alters the engine's remote before the engine is built. Only a
	// test of this package can set it: it is how a test talks to a git
	// server of its own on loopback, which no configuration can ask for.
	remote func(*engine.Remote)
	// The hooks below are for the tests of this package alone: each is how a
	// test holds the daemon at a moment, or makes one thing fail, without a
	// wall clock.
	//
	// placeCtx makes the context a clone has; failRecord, when it answers an
	// error, fails a write of the setup's record; failToken, a swap of the token;
	// statusWaiting is called when a status is about to wait; proving is called
	// before the proof of a placed workspace.
	placeCtx      func(parent context.Context) (context.Context, context.CancelFunc)
	failRecord    func() error
	failToken     func() error
	statusWaiting func()
	afterClone    func()
	proving       func()
}

// Daemon is one workspace being served.
type Daemon struct {
	cfg  Config
	deps Deps
	log  *slog.Logger
	// built is the engine and its tools, set once, when the engine is built:
	// at the start where the workspace is there, and where it is placed by
	// the first call (setup.go), after the placement. nil until then.
	built atomic.Pointer[built]
	// mcp is the MCP route's handler, set when the workspace is ready to
	// serve: after the start's proof, or after the placement's. nil until
	// then, and the route answers 503.
	mcp    atomic.Pointer[http.Handler]
	openMu sync.Mutex
	// token is the hash of the token callers present, which a setup may
	// replace (setup.go).
	tokenMu sync.RWMutex
	token   []byte
	// stop ends the calls in flight when the daemon stops, and a placement
	// that is in flight; wg is what it waits for.
	base   context.Context
	stop   context.CancelFunc
	wg     sync.WaitGroup
	closed sync.Once
	// lifeMu guards closing, which says Close has begun: no work is counted
	// into wg after that, so that the wait does not race an Add (setup.go).
	lifeMu  sync.Mutex
	closing bool
	// setup is where the workspace stands (setup.go); addr is where the
	// daemon listens, once it serves.
	setup     setupState
	setupMode bool
	node      *sandbox.Node
	addr      atomic.Value
	// bash and home are the machine's bash and the daemon user's home, for
	// the attempts of the start (prove.go); more are attempts a test adds.
	bash, home string
	more       []attempt
	// apart are the directories of the daemon's own files (its
	// configuration, a credential) that are empty to every command, for the
	// start's proof to try.
	apart []string
	// gitConfigs are the files of the repository's git configuration, found
	// at the start's proof where the gated git tools have a remote.
	gitConfigs []string
	// proved are the files of the repository's configuration that a
	// command was shown not to write, at the start or before the first
	// gated operation that found them (prove.go).
	proving sync.Mutex
	proved  map[string]bool
	// busy is what GET /ping says (ping.go).
	busy busyState
	// credential reads the repository's credential, nil when there is none;
	// file is where it is when it is in a file, and what the errors call it.
	credential struct {
		file, what string
		read       func() (string, error)
	}
}

// built is what the engine's building makes: the engine, and the tools over
// it, which are fixed for the engine's life.
type built struct {
	engine *engine.Engine
	reg    *tool.Registry
}

// eng is the engine, nil until it is built.
func (d *Daemon) eng() *engine.Engine {
	if b := d.built.Load(); b != nil {
		return b.engine
	}
	return nil
}

// tokenHash is the hash of the token callers present now.
func (d *Daemon) tokenHash() []byte {
	d.tokenMu.RLock()
	defer d.tokenMu.RUnlock()
	return d.token
}

// New puts a daemon together from its configuration: the token's hash, the
// engine over the workspace with its state under the data directory, and
// the tools. It listens on nothing yet. A confinement that the
// configuration asks for and the machine cannot give is an error here, at
// the start, and never a shell that turns out not to be confined.
//
// With setup: first_call there is no workspace yet, and so no engine: the
// daemon waits for its spec (PUT /control/setup, setup.go), unless an
// earlier run placed the workspace, which is then adopted: the engine is
// built over the tree that is there, and served with no new call.
func New(ctx context.Context, cfg Config, deps Deps) (*Daemon, error) {
	if deps.Clock == nil || deps.IDs == nil {
		return nil, errors.New("daemon: a clock and ids are required")
	}
	log := deps.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	token, err := loadTokenHash(cfg.Data)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, buildBound)
	defer cancel()

	for _, dir := range []string{"state", "git", "run", "probe"} {
		if err := os.MkdirAll(filepath.Join(cfg.Data, dir), 0o700); err != nil {
			return nil, fmt.Errorf("the data directory: %w", err)
		}
	}
	setup := cfg.Setup == SetupFirstCall
	if setup {
		// what the spec's credential is judged by is the caller's: the daemon
		// holds none of its own
		cfg.Git = GitConfig{CallerCredential: true, CallerCredentialMaxLife: DefaultCallerCredentialMaxLife}
	}
	d := &Daemon{cfg: cfg, deps: deps, log: log, token: token, setupMode: setup}
	d.base, d.stop = context.WithCancel(context.Background())
	d.busy.since = deps.Clock.Now()
	d.setup.init(setup, len(cfg.DenyRead), len(cfg.Protect))
	if !setup {
		if err := d.build(ctx, cfg, nil); err != nil {
			d.stop()
			return nil, err
		}
		d.openMCP()
		return d, nil
	}
	// the confinement is looked at now, as it is for a workspace that is there:
	// one that is asked for and is not available stops the start
	node, err := d.sandboxNode(ctx, cfg)
	if err != nil {
		d.stop()
		return nil, err
	}
	d.node = node
	rec, err := readSetupRecord(cfg.Data)
	if err != nil {
		d.stop()
		return nil, err
	}
	if rec != nil {
		if err := d.adopt(ctx, *rec); err != nil {
			d.stop()
			return nil, err
		}
	}
	return d, nil
}

// sandboxNode probes the machine's confinements and chooses the one the
// configuration asks for: an error where it is not there.
func (d *Daemon) sandboxNode(ctx context.Context, cfg Config) (*sandbox.Node, error) {
	probes := sandbox.Detect(ctx, sandbox.DetectOptions{GOOS: d.deps.GOOS, Temp: filepath.Join(cfg.Data, "probe"), Helper: d.deps.Helper})
	node := sandbox.NewNode(probes, []string{cfg.Sandbox}, d.deps.Helper)
	if _, err := node.Choose(cfg.Sandbox); err != nil {
		return nil, fmt.Errorf("sandbox: %s was asked for and is not available on this machine: %w", cfg.Sandbox, err)
	}
	return node, nil
}

// build makes the engine over the workspace cfg names (the configuration,
// and the spec's part of it where it was placed by the first call) and the
// tools over it, and keeps them. restored, when set, says the tree was built
// again from a branch an earlier host saved.
func (d *Daemon) build(ctx context.Context, cfg Config, restored *engine.Restored) error {
	deps, log := d.deps, d.log
	st, err := statefiles.Open(filepath.Join(cfg.Data, "state"))
	if err != nil {
		return fmt.Errorf("the workspace's state: %w", err)
	}
	ec := engine.Config{
		Root: cfg.Root, State: st, Policy: cfg.policy(), Author: gitws.Identity{Name: cfg.Author.Name, Email: cfg.Author.Email},
		Clock: deps.Clock, IDs: deps.IDs, Runtime: filepath.Join(cfg.Data, "run"), Hidden: []string{cfg.Data}, PATH: cfg.Path, Logger: log,
		LostReason: "the daemon stopped while it ran",
		Unheld:     cfg.HeldCommands == HeldRun,
		Quota:      cfg.quota,
		Restored:   restored,
		SaveBranch: cfg.saveBranch,
	}
	// the record of what a command reached outside the machine, and what
	// it was refused: the host and the port, and never anything a request
	// carried
	ec.Connections = func(c proxy.Connection) {
		attrs := []any{slog.String("host", c.Host), slog.Int("port", c.Port), slog.Bool("allowed", c.Allowed)}
		switch {
		case !c.Allowed:
			attrs = append(attrs, slog.String("why", c.Why))
		case c.Failed:
			attrs = append(attrs, slog.Bool("reached", false))
		}
		log.Info("connection", attrs...)
	}
	if !cfg.Snapshots.Off {
		ec.Snapshots = &engine.Snapshots{Guard: cfg.Snapshots.Guard, Ignored: cfg.Snapshots.Ignored, Refuse: cfg.Snapshots.WhenNone == HeldRefuse}
	}
	// no command reads the configuration, or what the owner hides
	if cfg.source != "" {
		d.keepApart(&ec, cfg.source, "configuration")
	}
	ec.Hidden = append(ec.Hidden, cfg.Hide...)
	if len(cfg.Protect) > 0 {
		ec.Protected = map[string]string{}
		for _, name := range cfg.Protect {
			ec.Protected[name] = "" // the owner protects it
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		ec.UserHome = home
	}
	if bash, err := lookPath("bash", cfg.Path); err == nil {
		ec.Bash = bash
	}
	if git, err := lookPath("git", cfg.Path); err != nil {
		ec.GitMissing = "git is not on the daemon's path (" + cfg.Path + ")"
	} else if ec.Git, err = gitws.New(gitws.Options{Runner: gitws.Exec{Path: git}, Home: filepath.Join(cfg.Data, "git"), Clock: deps.Clock, PATH: cfg.Path, Protected: ec.Protected}); err != nil {
		_ = st.Close()
		return fmt.Errorf("git: %w", err)
	}
	// the workspace's branch is the one its tree is on as the daemon starts: a
	// save pushes that one, and refuses a tree that has since moved off it
	if ec.Git != nil {
		if st, err := ec.Git.Status(ctx, cfg.Root); err == nil && st.Branch != "" && !strings.HasPrefix(st.Branch, "HEAD (") {
			ec.Branch = st.Branch
		}
	}
	// the confinement, probed now: what is asked for is there, or the
	// daemon does not start
	if d.node != nil {
		ec.Sandbox = d.node
	} else {
		node, err := d.sandboxNode(ctx, cfg)
		if err != nil {
			_ = st.Close()
			return err
		}
		ec.Sandbox = node
	}
	// a confined command reaches the network through the proxy alone, and
	// the proxy reaches neither this machine's own addresses nor the
	// daemon's
	var self []string
	if sock := cfg.Socket(); sock != "" {
		// a socket is a file: a command that could see it could call the
		// daemon, whatever network it has. Its directory is empty to every
		// command.
		ec.Hidden = append(ec.Hidden, filepath.Dir(sock))
	} else {
		self = []string{cfg.Listen}
	}
	guard, err := egress.New(nil, self)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("the proxy's guard: %w", err)
	}
	ec.Proxy = proxy.New(proxy.Options{Guard: guard})

	// the repository's credential: its file is looked at now, so that a
	// file that is wrong stops the start where its owner will see it, and
	// no command reads it
	file, what := cfg.Git.CredentialFile, "git.credential_file"
	me, mine := uint32(os.Getuid()), uint32(os.Getgid())
	var read func() (string, error)
	if file != "" {
		read = func() (string, error) { return readOneLine(what, file, me, mine) }
	}
	if name := cfg.Git.Credential; name != "" {
		what = "git.credential"
		src, err := OpenSecrets(cfg)
		if err != nil {
			_ = st.Close()
			return err
		}
		set, err := secretIsSet(src, name)
		if err != nil {
			_ = st.Close()
			return fmt.Errorf("%s: %w", what, err)
		}
		if !set {
			// not set: the daemon starts and fetches what the remote gives
			// anyone; git_push is not listed. Its owner is told the command.
			cmd := "workspace secret set " + name + " --from-file <file>"
			if cfg.source != "" {
				cmd += " --config " + cfg.source
			}
			log.Warn("git.credential names the secret " + name + ", which is not set: git_push is not listed and only what the remote gives anyone is fetched. Set it with: " + cmd)
		} else {
			file = ""
			if fsrc, ok := src.(*FileSecrets); ok {
				file = fsrc.Path(name)
				read = func() (string, error) { return readOneLine(what, file, me, mine) }
			} else {
				read = func() (string, error) {
					text, err := src.Get(name)
					if err != nil {
						return "", fmt.Errorf("%s: %w", what, err)
					}
					return text, nil
				}
			}
		}
	}
	if !d.setupMode {
		// a workspace placed by the first call holds no credential of its own, and
		// its routes read these while it is being built: nothing is written
		d.credential.file, d.credential.what, d.credential.read = file, what, read
	}
	if read != nil {
		text, err := read()
		if err != nil {
			_ = st.Close()
			return err
		}
		_, token, _ := strings.Cut(text, ":")
		if strings.HasPrefix(text, classicToken) || strings.HasPrefix(token, classicToken) {
			log.Warn("the repository's credential is a classic personal access token: it reaches every repository its account can, and does not expire by itself. " +
				"A GitHub App's installation token or a fine-grained token for the one repository reaches less")
		}
		if file != "" {
			d.keepApart(&ec, file, "repository's credential")
		}
	}
	ec.Remote = d.remote(cfg, log)

	e, err := engine.New(ctx, ec)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("the engine: %w", err)
	}
	// nobody is on the line to approve a command: a held one is refused
	// for good, and the refusal says so
	reg, err := toolset.New(toolset.Config{Engine: e, CallBound: cfg.CallBound, NoApprover: true, CallEnv: cfg.Shell.CallerEnv})
	if err != nil {
		_ = e.Close(ctx, "the daemon did not start")
		return err
	}
	d.bash, d.home = ec.Bash, ec.UserHome
	reg.Observe(d.record)
	d.sayIfListChanged(reg.Defs())
	d.built.Store(&built{engine: e, reg: reg})
	return nil
}

// lookPath finds a program on the configured path, not the daemon's own.
func lookPath(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// Tools are the names of the tools the daemon lists, sorted.
func (d *Daemon) Tools() []string {
	var names []string
	b := d.built.Load()
	if b == nil {
		return names
	}
	for _, def := range b.reg.Defs() {
		names = append(names, def.Name)
	}
	return names
}

// record is the daemon's record of a call: the tool, the caller's id for
// the call when it gave one, how long it took, and the refusal's code when
// it was refused. Never an argument, never a result, never a header.
func (d *Daemon) record(ctx context.Context, name string) func(*tool.Refusal) {
	began := d.deps.Clock.Now()
	id := tool.CallOf(ctx).ID
	return func(ref *tool.Refusal) {
		attrs := []any{slog.String("tool", name), slog.Int64("ms", d.deps.Clock.Now().Sub(began).Milliseconds())}
		if id != "" {
			attrs = append(attrs, slog.String("call", id))
		}
		if ref != nil {
			attrs = append(attrs, slog.String("refused", ref.Code))
		}
		d.log.Info("call", attrs...)
	}
}

// platformAttr is the start log's platform: nothing where there is none.
func platformAttr(c Config) slog.Attr {
	if c.Platform == "" {
		return slog.Attr{}
	}
	return slog.String("platform", c.Platform)
}

// openMCP makes the MCP route's handler, once: from then on the route serves
// the tools. A daemon whose workspace is there opens it as it is made; one
// that is placed by the first call, when its proof has passed.
func (d *Daemon) openMCP() {
	d.openMu.Lock()
	defer d.openMu.Unlock()
	b := d.built.Load()
	if b == nil || d.mcp.Load() != nil {
		return
	}
	var h http.Handler = mcp.Handler(b.reg, mcp.Options{Name: "workspace", Version: d.deps.Version, KeepAlive: mcp.DefaultKeepAlive,
		// behind AgentCore's front door the Host is its own; the token admits a caller
		// and in a container the Host is checked below, by name, after the token
		AnyHost: d.cfg.AgentCore() || d.cfg.Container()})
	d.mcp.Store(&h)
}

// Handler is the daemon's HTTP handler: the MCP server, and the control routes
// under /control/ (control.go), behind the check of the caller's token and a bound on what a request may carry. A request
// without the token is answered 401 and reaches nothing, but, on platform
// agentcore, GET /ping, which says only whether the daemon is busy (ping.go).
// Until the workspace is ready the MCP route answers 503 and lists no tool
// (setup.go).
func (d *Daemon) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.cfg.AgentCore() && r.URL.Path == pingPath && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			d.ping(w, r)
			return
		}
		// both are tried whatever the first says, so that the time taken does
		// not say which header was read
		want := d.tokenHash()
		viaAuthorization := presented(r.Header.Get("Authorization"), want)
		viaHeader := presentedRaw(r.Header.Get(d.cfg.TokenHeader), want) && d.cfg.TokenHeader != ""
		if !viaAuthorization && !viaHeader {
			// where it came from, and nothing it sent
			d.log.Warn("a request without the workspace's token was refused", slog.String("from", r.RemoteAddr), slog.String("method", r.Method))
			w.Header().Set("WWW-Authenticate", `Bearer realm="workspace"`)
			how := "Authorization: Bearer <token>"
			if d.cfg.TokenHeader != "" {
				how += ", or " + d.cfg.TokenHeader + ": <token>"
			}
			http.Error(w, "unauthorized: this workspace takes calls that carry its token ("+how+")", http.StatusUnauthorized)
			return
		}
		if d.cfg.Container() && !d.cfg.HostAllowed(r.Host) {
			// after the token, so that a caller without it learns nothing of the list;
			// the Host is never echoed
			http.Error(w, "forbidden: this request's Host is not one of the workspace's allowed_hosts", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			// a call, a save or a setup is work, whatever its method; the
			// GET that holds a stream or a status open is not
			d.busy.calls.Add(1)
			defer d.busy.calls.Add(-1)
			if !isControl(r) && d.startsGrace(r) {
				// a tool call: an agent that thinks before the next one is not idle
				defer d.callEnded()
			}
		}
		if isControl(r) {
			// a route for the embedder, never a tool (control.go)
			d.serveControl(w, r)
			return
		}
		served := d.mcp.Load()
		if served == nil {
			// no list of tools and no workspace yet: nothing a client could hold
			d.notReady(w)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		(*served).ServeHTTP(w, r)
	})
}

// Serve serves the daemon on ln until ctx is done, then stops cleanly: no
// new call is taken, the calls in flight are told to answer and given
// stopBound to do it, and the engine is closed, which ends the workspace's
// processes. It ticks the engine while it serves.
func (d *Daemon) Serve(ctx context.Context, ln net.Listener) error {
	if tcp, ok := ln.Addr().(*net.TCPAddr); ok && !tcp.IP.IsLoopback() && !d.cfg.AgentCore() && !d.cfg.Container() {
		_ = ln.Close()
		return fmt.Errorf("the daemon listens on loopback only, and %s is not", ln.Addr())
	}
	d.addr.Store(listening{ln.Addr()})
	// before any call is taken: what the confinement is said to keep from a
	// command is tried from inside one, and a start where an attempt
	// succeeds is no start. A workspace that is placed by the first call is
	// proved when it is placed, before its MCP route opens (setup.go), and
	// the control routes are served meanwhile.
	if !d.setupMode {
		if err := d.prove(ctx, ln.Addr()); err != nil {
			_ = ln.Close()
			d.Close(ctx)
			return err
		}
	}
	srv := &http.Server{
		Handler:           d.Handler(),
		ReadHeaderTimeout: headerTimeout,
		ReadTimeout:       bodyTimeout,
		WriteTimeout:      d.cfg.CallBound + answerMargin,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return d.base },
		ErrorLog:          slog.NewLogLogger(d.log.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	if d.setupMode {
		// a workspace an earlier run placed is proved now that there is a
		// listener to try; one that is not placed waits for its spec
		d.proveAdopted()
	} else {
		d.firstSnapshot()
	}

	ticker := d.deps.Ticker
	if ticker == nil {
		ticker = func(every time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(every)
			return t.C, t.Stop
		}
	}
	ticks, stopTicks := ticker(watchEvery)
	defer stopTicks()
	if d.cfg.Container() {
		d.log.Warn("the daemon serves plain HTTP on " + ln.Addr().String() + ": publish its port to the host's loopback only (docker run -p 127.0.0.1:PORT:PORT); the daemon cannot see the host's port mapping, and the token is all that stands between a caller on the network and the workspace if it is published wider")
		if d.cfg.Sandbox == "none" {
			d.log.Warn("sandbox: none in a container: a command shares the container's network and can reach this listener, and is refused only for want of the token, which the daemon never holds, only its hash")
		}
	}
	d.log.Info("serving", slog.String("on", ln.Addr().String()), slog.String("root", d.cfg.Root), slog.String("sandbox", d.cfg.Sandbox),
		slog.String("tools", strings.Join(d.Tools(), " ")), platformAttr(d.cfg))
	var err error
serving:
	for {
		select {
		case <-ctx.Done():
			break serving
		case err = <-served:
			break serving
		case <-ticks:
			wctx, cancel := context.WithTimeout(ctx, stopBound)
			if e := d.eng(); e != nil {
				if werr := e.Watch(wctx); werr != nil && ctx.Err() == nil {
					d.log.Warn("the engine's tick failed", slog.Any("error", werr))
				}
			}
			cancel()
		}
	}
	d.log.Info("stopping")
	d.stop() // the calls being held answer now, with what is true
	sctx, cancel := context.WithTimeout(context.Background(), stopBound)
	if serr := srv.Shutdown(sctx); serr != nil {
		// said, so that a stop that took its whole bound explains itself
		d.log.Warn("calls in flight did not answer within the stop's bound; their connections are closed", slog.Duration("bound", stopBound), slog.Any("error", serr))
		_ = srv.Close()
	}
	cancel()
	// the engine's close has a bound of its own: what the wait for calls
	// used up is not taken from the time the processes have to end and be
	// recorded as ended
	d.Close(context.Background())
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// firstSnapshot takes the first snapshot, off the path of any call: the
// first command then waits on one that has little to do.
func (d *Daemon) firstSnapshot() {
	e := d.eng()
	if e == nil || !e.SnapshotsOn() {
		return
	}
	go func() {
		t, err := e.SnapshotAtStart(d.base)
		switch {
		case err != nil:
			d.log.Warn("the first snapshot was not taken", slog.Any("error", err))
		case t.Snapshot.ID == "":
			d.log.Warn("the first snapshot was not taken", slog.String("why", t.None), slog.Float64("seconds", t.Seconds))
		default:
			d.log.Info("the first snapshot", slog.String("snapshot", t.Snapshot.ID), slog.Float64("seconds", t.Seconds))
		}
	}()
}

// listening is where the daemon listens, as atomic.Value takes it.
type listening struct{ net.Addr }

// listenAddr is where the daemon listens, nil before it serves.
func (d *Daemon) listenAddr() net.Addr {
	if l, ok := d.addr.Load().(listening); ok {
		return l.Addr
	}
	return nil
}

// Close closes the engine, which ends the workspace's processes, records
// each as ended, and closes its state. A daemon that Serve stopped is closed
// already. It takes stopBound at most, whatever is left of ctx: a context
// that is already done would end the processes and leave them recorded as
// running.
func (d *Daemon) Close(ctx context.Context) {
	d.stop()
	d.lifeMu.Lock()
	d.closing = true
	d.lifeMu.Unlock()
	d.closed.Do(func() {
		// a placement that is in flight ends with the daemon's context
		d.wg.Wait()
		e := d.eng()
		if e == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopBound)
		defer cancel()
		// what the workspace's commands asked for and were refused, once,
		// where an owner reads it: what a project wanted of the network
		if refused := e.RefusedHosts(50); len(refused) > 0 {
			hosts := make([]string, len(refused))
			for i, r := range refused {
				hosts[i] = fmt.Sprintf("%s:%d (%d)", r.Host, r.Port, r.Count)
			}
			d.log.Info("hosts commands asked for and were refused, since the start", slog.String("hosts", strings.Join(hosts, ", ")))
		}
		if err := e.Close(ctx, "the daemon stopped"); err != nil {
			d.log.Warn("the engine did not close cleanly", slog.Any("error", err))
		}
	})
}
