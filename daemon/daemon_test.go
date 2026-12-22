package daemon_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
)

// place is a workspace on disk as its owner makes one: a repository cloned
// into a directory, a data directory apart from it, and a configuration.
type place struct {
	root, data string
	cfg        daemon.Config
	log        *safeBuffer
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newPlace(t *testing.T) *place {
	t.Helper()
	base := enginetest.ShortDir(t)
	p := &place{root: filepath.Join(base, "repo"), data: filepath.Join(base, "data"), log: &safeBuffer{}}
	enginetest.Git(t, base, "clone", "-q", enginetest.BareRemote(t), p.root)
	// a snapshot's guard that no load on the machine trips: no test here
	// is about the guard
	raw := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: none\nsnapshots: {guard: 40s}\nauthor:\n  name: Workspace test\n  email: test@workspace.invalid\n", p.root, p.data)
	cfg, err := daemon.ParseConfig([]byte(raw))
	require.NoError(t, err)
	p.cfg = cfg
	return p
}

func (p *place) deps() daemon.Deps {
	return daemon.Deps{Clock: enginetest.NewClock(enginetest.T0), IDs: enginetest.NewIDs("d"), GOOS: runtime.GOOS,
		Logger: slog.New(slog.NewTextHandler(p.log, nil)), Version: "test"}
}

// counted fills a token's bytes with a count: the test's randomness.
func counted(b []byte) error {
	for i := range b {
		b[i] = byte(i)
	}
	return nil
}

func (p *place) start(t *testing.T) (*daemon.Daemon, string) {
	t.Helper()
	token, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	d, err := daemon.New(context.Background(), p.cfg, p.deps())
	require.NoError(t, err)
	t.Cleanup(func() { d.Close(context.Background()) })
	return d, token
}

// bearer sends a token with every request.
type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// The configuration is read strictly: a key it does not know is an error,
// and what is wrong is said setting by setting.
func TestTheConfigurationIsStrict(t *testing.T) {
	p := newPlace(t)
	assert.Equal(t, 90*time.Second, p.cfg.CallBound, "the call bound's default")
	assert.Equal(t, daemon.DefaultPath, p.cfg.Path)

	ok := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:7443\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, p.data)
	full := ok + "allow: [registry.npmjs.org]\nenv: {NODE_ENV: test}\ndeny_read: ['*.pem']\nprotect: [deploy.yaml, .release]\ncall_bound: 25s\nshell: {kill_after: 120s, max_timeout: 300s}\npath: /usr/bin:/bin\n"
	cfg, err := daemon.ParseConfig([]byte(full))
	require.NoError(t, err)
	assert.Equal(t, 25*time.Second, cfg.CallBound)
	assert.Equal(t, []string{"registry.npmjs.org"}, cfg.Allow)

	_, err = daemon.ParseConfig([]byte(ok + "sandboxx: none\n"))
	assert.ErrorContains(t, err, "sandboxx", "a misspelt key is an error, not a default")
	_, err = daemon.ParseConfig([]byte(ok + "---\nroot: /elsewhere\n"))
	assert.ErrorContains(t, err, "one document")

	_, err = daemon.ParseConfig([]byte("root: relative\ndata: " + filepath.Join(p.root, "inside") + "\nlisten: 0.0.0.0:7443\nsandbox: jail\n"))
	require.Error(t, err)
	for _, said := range []string{"root:", "listen: 0.0.0.0 is not a loopback address", "author:", "sandbox:"} {
		assert.Contains(t, err.Error(), said)
	}
	_, err = daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:1\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, filepath.Join(p.root, "inside"))))
	assert.ErrorContains(t, err, "must be apart", "the daemon's own files are never inside the tree a command works in")
	_, err = daemon.ParseConfig([]byte(ok + "listen: example.test:7443\n"))
	assert.Error(t, err)
	assert.False(t, cfg.Snapshots.Off, "snapshots are on unless turned off")
	assert.Equal(t, daemon.HeldRun, cfg.Snapshots.WhenNone)
	_, err = daemon.ParseConfig([]byte(ok + "snapshots: {when_none: maybe}\n"))
	assert.ErrorContains(t, err, "snapshots.when_none")
	_, err = daemon.ParseConfig([]byte(ok + "snapshots: {guard: 10m}\n"))
	assert.ErrorContains(t, err, "snapshots.guard")
	off, err := daemon.ParseConfig([]byte(ok + "snapshots: {off: true}\n"))
	require.NoError(t, err)
	assert.True(t, off.Snapshots.Off)
	assert.Equal(t, daemon.HeldRun, cfg.HeldCommands, "nobody is on the line to approve, so the default runs what the engine would hold")
	_, err = daemon.ParseConfig([]byte(ok + "held_commands: ask\n"))
	assert.ErrorContains(t, err, "held_commands: run or refuse")
	_, err = daemon.ParseConfig([]byte(ok + "protect: ['ci/*.yaml']\n"))
	assert.ErrorContains(t, err, "protect:", "a name, not a path or a pattern")
}

// The daemon keeps a token's hash and never the token: what `token new`
// prints is nowhere on the disk, and a daemon with no token made does not
// start.
func TestTheDaemonKeepsOnlyTheTokensHash(t *testing.T) {
	p := newPlace(t)
	_, err := daemon.New(context.Background(), p.cfg, p.deps())
	assert.ErrorIs(t, err, daemon.ErrNoToken)

	token, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(token, "wst_"))
	assert.Greater(t, len(token), 40)
	file := filepath.Join(p.data, "token.sha256")
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(token))
	assert.Equal(t, hex.EncodeToString(sum[:])+"\n", string(raw))
	fi, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "only the daemon's user reads it")
	require.NoError(t, filepath.WalkDir(p.data, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(path)
			assert.NotContains(t, string(b), token, path)
		}
		return err
	}))

	// a new token takes the place of the one before
	other, err := daemon.NewToken(p.data, func(b []byte) error {
		for i := range b {
			b[i] = 0xff
		}
		return nil
	})
	require.NoError(t, err)
	assert.NotEqual(t, token, other)
	_, err = daemon.NewToken(p.data, func([]byte) error { return errors.New("no entropy") })
	assert.ErrorContains(t, err, "no randomness")
}

// A request without the token reaches nothing. With it, the daemon is a
// server of workspace/1 that passes the checker with nothing skipped, and
// its record names each call and holds nothing a call carried.
func TestTheDaemonServesOnlyCallersWithItsToken(t *testing.T) {
	p := newPlace(t)
	d, token := p.start(t)
	assert.Len(t, d.Tools(), 23, "the nineteen, patch, change, and the two of snapshots, which are on unless turned off")
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	for name, header := range map[string]string{"no token": "", "another token": "Bearer wst_AAAA", "the hash itself": "Bearer " + hashOf(token), "no scheme": token} {
		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err, name)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, res.StatusCode, name)
		assert.Contains(t, res.Header.Get("WWW-Authenticate"), "Bearer", name)
		assert.NotContains(t, string(body), "tools", name)
	}

	// this daemon was handed its handler and never serves, so nothing ticks
	// its engine: the test does, as Serve would, for the checks that wait
	// on what the engine learns at its tick
	stopTicks, ticked := make(chan struct{}), make(chan struct{})
	ticker := time.NewTicker(100 * time.Millisecond) // a tick reads ports, with lsof on macOS: kept light
	go func() {
		defer close(ticked)
		for {
			select {
			case <-stopTicks:
				return
			case <-ticker.C:
				d.Tick()
			}
		}
	}()
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: ".conformance-daemon", ID: "test", Version: "test", Commit: true,
		HTTPClient: &http.Client{Transport: bearer{token}}})
	ticker.Stop()
	close(stopTicks)
	<-ticked
	require.NoError(t, err)
	for _, c := range report.Checks {
		if c.Name == "SecretsAreRedacted" {
			// the daemon's configuration exposes no secret to commands (`env`
			// is literals), and this daemon has no remote; the check is
			// skipped, saying so, and a daemon with a credential is held to
			// it in credential_test.go
			assert.Equal(t, conformance.Skipped, c.Status, "%v", c.Failures)
			assert.Equal(t, "workspace reports no secret exposed to commands, and the run was given no test secret to look for", c.Reason)
			continue
		}
		if c.Name == "CallEnvIsRedactedFromOutput" || c.Name == "CallEnvIsRefusedWhereItCannotBeTaken" {
			// this daemon runs commands unconfined, where environment values
			// for a call are refused (shell.caller_env): each case is skipped,
			// saying the server takes none; a confined daemon that takes them
			// is held to them in callenv_test.go
			assert.Equal(t, conformance.Skipped, c.Status, "%s: %v", c.Name, c.Failures)
			assert.Contains(t, c.Reason, "takes no environment values", c.Name)
			continue
		}
		if c.Name == "CallerCredentialIsNotEchoed" || c.Name == "CallerCredentialIsRefusedOnOtherTools" || c.Name == "MissingCallerCredentialNeedsOne" || c.Name == "ExpiredCallerCredentialIsUnavailable" {
			// the four cases of a credential on a call need git_fetch and
			// git_push, which a daemon with no remote does not list; a daemon
			// with one is held to them in caller_credential_test.go
			assert.Equal(t, conformance.Skipped, c.Status, "%s: %v", c.Name, c.Failures)
			assert.Equal(t, "the server does not list git_fetch, git_push", c.Reason, c.Name)
			continue
		}
		assert.Equal(t, conformance.Passed, c.Status, "%s: %s %v", c.Name, c.Reason, c.Failures)
	}
	assert.Len(t, report.Tools, 23)
	for name := range contract.Unbuilt() {
		assert.NotContains(t, report.Tools, name, "a tool the contract says is not built is not listed (rule 1.2)")
	}

	log := p.log.String()
	assert.Contains(t, log, "msg=call tool=write")
	assert.Contains(t, log, "refused=conflict.version")
	assert.Contains(t, log, "a request without the workspace's token was refused")
	assert.NotContains(t, log, "commands are not confined", "that is said when it serves, and this daemon was only handed its handler")
	for _, never := range []string{token, hashOf(token), "wst_AAAA", "Authorization", "Bearer", "echo conformance", "one\\ntwo"} {
		assert.NotContains(t, log, never, "the record holds no token, no header and nothing a call carried")
	}
}

func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// A stop is clean: a call being held answers, no new call is taken, and the
// workspace's processes are ended.
func TestAStopAnswersHeldCallsAndEndsTheProcesses(t *testing.T) {
	p := newPlace(t)
	d, token := p.start(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx, ln) }()

	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: "http://" + ln.Addr().String(),
		HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
	require.NoError(t, err)
	defer session.Close()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{"command": "sleep 300", "background": true}})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res.Content)

	held := make(chan error, 1)
	go func() {
		_, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "process_wait", Arguments: map[string]any{"process": "p1", "until": "exit"}})
		held <- err
	}()
	// the wait is being held once the daemon has recorded the shell's call and taken the wait's
	guard := time.After(20 * time.Second)
	for !strings.Contains(p.log.String(), "tool=shell") {
		select {
		case <-guard:
			t.Fatal("the shell call was never recorded")
		default:
			runtime.Gosched()
		}
	}
	stop()
	select {
	case err := <-served:
		assert.NoError(t, err, "a stop that was asked for is no failure")
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon did not stop")
	}
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		t.Fatal("the held call never ended")
	}
	peek := engine.PeekRunning(filepath.Join(p.data, "state"))
	assert.False(t, peek.Running, "the workspace's processes ended with the daemon: %+v", peek)
	assert.Contains(t, p.log.String(), "msg=stopping")
	assert.Contains(t, p.log.String(), "commands are not confined (sandbox: none)", "with no confinement there is nothing to prove, and the daemon says so at its start")

	_, err = net.Dial("tcp", ln.Addr().String())
	assert.Error(t, err, "nothing listens there now")
}

// The daemon listens on loopback only, and a confinement that is asked for
// and is not there stops it at its start.
func TestTheDaemonRefusesWhatWouldMakeItUnsafe(t *testing.T) {
	p := newPlace(t)
	d, _ := p.start(t)
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	err = d.Serve(context.Background(), ln)
	assert.ErrorContains(t, err, "loopback only")

	q := newPlace(t)
	_, err = daemon.NewToken(q.data, counted)
	require.NoError(t, err)
	q.cfg.Sandbox = sandbox.Bubblewrap
	if runtime.GOOS == "linux" {
		q.cfg.Sandbox = sandbox.Seatbelt // the other machine's: never here
	}
	_, err = daemon.New(context.Background(), q.cfg, q.deps())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "was asked for and is not available on this machine")
}

// A name the owner protects is refused to a tool, with the owner as the
// reason; the engine's own list holds no embedder's file.
func TestTheOwnersOwnNamesAreProtected(t *testing.T) {
	p := newPlace(t)
	p.cfg.Protect = []string{"deploy.yaml"}
	d, token := p.start(t)
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
	require.NoError(t, err)
	defer session.Close()
	write := func(path string) *sdk.CallToolResult {
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "write", Arguments: map[string]any{"path": path, "content": "x\n"}})
		require.NoError(t, err)
		return res
	}
	res := write("ops/deploy.yaml")
	require.True(t, res.IsError)
	text := res.Content[0].(*sdk.TextContent).Text
	assert.Contains(t, text, "refused: auth.forbidden.write")
	assert.Contains(t, text, "the workspace's owner protects it")
	assert.False(t, write("arbor.yaml").IsError, "another embedder's file is nothing to this one")

	// put in the tree from outside the tools, it is not committed either:
	// the daemon's git has the owner's names too
	require.NoError(t, os.MkdirAll(filepath.Join(p.root, "ops"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(p.root, "ops", "deploy.yaml"), []byte("x\n"), 0o644))
	commit, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "git_commit", Arguments: map[string]any{"message": "deploy"}})
	require.NoError(t, err)
	require.True(t, commit.IsError)
	text = commit.Content[0].(*sdk.TextContent).Text
	assert.Contains(t, text, "refused: auth.forbidden.write")
	assert.Contains(t, text, "ops/deploy.yaml")
}

// With nobody to ask, the daemon runs what the engine would hold for a
// person, unless its owner says to refuse it; then the refusal says that
// nobody can approve here.
func TestHeldCommandsAreRunUnlessTheOwnerSaysRefuse(t *testing.T) {
	shell := func(p *place) string {
		d, token := p.start(t)
		srv := httptest.NewServer(d.Handler())
		t.Cleanup(srv.Close)
		session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
			&sdk.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
		require.NoError(t, err)
		t.Cleanup(func() { session.Close() })
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "shell",
			Arguments: map[string]any{"command": "mkdir -p made/by/me && rm -rf made && echo gone"}})
		require.NoError(t, err)
		return res.Content[0].(*sdk.TextContent).Text
	}
	assert.Contains(t, shell(newPlace(t)), "\n---\ngone\n", "the default: it runs")

	refusing := newPlace(t)
	refusing.cfg.HeldCommands = daemon.HeldRefuse
	text := shell(refusing)
	assert.Contains(t, text, "refused: needs.approval")
	assert.Contains(t, text, "nobody can approve a command in this workspace")
}

// A close with a context that is already done still ends the workspace's
// processes and records them as ended: the time a stop spent waiting for
// calls is not taken from the engine's close. (It once was, and a process
// was killed and left recorded as running.)
func TestACloseWithASpentContextStillRecordsTheProcessesEnded(t *testing.T) {
	p := newPlace(t)
	d, token := p.start(t)
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
	require.NoError(t, err)
	defer session.Close()
	for range 3 {
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{"command": "sleep 300", "background": true}})
		require.NoError(t, err)
		require.False(t, res.IsError)
	}
	spent, cancel := context.WithCancel(context.Background())
	cancel()
	d.Close(spent)
	peek := engine.PeekRunning(filepath.Join(p.data, "state"))
	assert.False(t, peek.Running, "the processes are recorded as ended: %+v", peek)
	assert.False(t, peek.Unknown, "%+v", peek)
}

// The example configuration that is installed with the unit reads, key for
// key: an example a strict reader refuses would be the first thing an owner
// met.
func TestTheExampleConfigurationReads(t *testing.T) {
	p := newPlace(t)
	raw, err := os.ReadFile(filepath.Join("..", "deploy", "workspace.yaml"))
	require.NoError(t, err)
	body := strings.ReplaceAll(string(raw), "/srv/workspace/app", p.root)
	body = strings.ReplaceAll(body, "/var/lib/workspace", p.data)
	cfg, err := daemon.ParseConfig([]byte(body))
	require.NoError(t, err)
	assert.Equal(t, "bubblewrap", cfg.Sandbox)
	assert.Equal(t, "127.0.0.1:7443", cfg.Listen)
	assert.Empty(t, cfg.Allow, "no host is reached until the owner adds one")
}

// A data directory too long for the daemon's sockets is a fault of the
// configuration, said with the numbers: it used to start, and then fail
// every command as the server's own failure with nothing to say why. A
// socket to listen on is held to the same.
func TestAPathTooLongForASocketIsSaidAtTheStart(t *testing.T) {
	p := newPlace(t)
	long := filepath.Join(filepath.Dir(p.data), strings.Repeat("d", 90))
	_, err := daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:7443\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, long)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "data: ")
	assert.Contains(t, err.Error(), "characters too long")
	assert.Contains(t, err.Error(), fmt.Sprintf("at most %d characters on this system", engine.SocketPathMax()))

	sock := filepath.Join(filepath.Dir(p.data), strings.Repeat("s", 100), "mcp.sock")
	_, err = daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: unix:%s\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, p.data, sock)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listen: the socket's path")

	// and a data directory that just fits is taken
	room := engine.SocketPathMax() - len("/run") - len("/ports/c9999999/65535.sock") - len(filepath.Dir(p.data)) - 1
	fits := filepath.Join(filepath.Dir(p.data), strings.Repeat("f", room))
	_, err = daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:7443\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, fits)))
	require.NoError(t, err)
	_, err = daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %sf\nlisten: 127.0.0.1:7443\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, fits)))
	require.Error(t, err, "one character more does not fit")
}

// A client keeps the list of tools it fetched when it connected, and the
// daemon keeps no session: so when a start lists other tools than the last
// start did, or the same with other descriptions or shapes, the daemon
// says in the log of that start that clients connected before must
// reconnect. A first start, and a start that lists what the last one did,
// say nothing.
func TestAStartSaysWhenItsListDiffersFromTheLastStarts(t *testing.T) {
	p := newPlace(t)
	_, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	start := func() string {
		before := len(p.log.String())
		d, err := daemon.New(context.Background(), p.cfg, p.deps())
		require.NoError(t, err)
		d.Close(context.Background())
		return p.log.String()[before:]
	}
	assert.NotContains(t, start(), "differ from its last start's", "a first start has nothing to compare with")
	assert.NotContains(t, start(), "differ from its last start's", "the same list again")

	// the configuration turns snapshots off: two tools go, and shell's
	// description says another thing
	off, err := daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: none\nsnapshots: {off: true}\nauthor:\n  name: Workspace test\n  email: test@workspace.invalid\n", p.root, p.data)))
	require.NoError(t, err)
	on := p.cfg
	p.cfg = off
	log := start()
	assert.Contains(t, log, "differ from its last start's")
	assert.Contains(t, log, "must reconnect")
	assert.Contains(t, log, `removed="file_snapshots restore_files"`)
	assert.Contains(t, log, "changed=", "and the tools whose description or shape changed are named")
	assert.Contains(t, log, "shell")
	assert.NotContains(t, start(), "differ from its last start's", "said once, at the start that changed it")

	p.cfg = on
	log = start()
	assert.Contains(t, log, `added="file_snapshots restore_files"`)
	fi, err := os.Stat(filepath.Join(p.data, "tools.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
}

// Every string of the configuration a tool's description says has a bound,
// and past it the daemon does not start, saying which setting and its bound.
func TestAStringADescriptionSaysIsBoundedAtTheStart(t *testing.T) {
	p := newPlace(t)
	base := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:7443\nsandbox: none\n", p.root, p.data)
	at := func(n int) string { return strings.Repeat("a", n) }
	email := func(n int) string { return at(n-len("@b.test")) + "@b.test" }
	for _, c := range []struct{ raw, says string }{
		{base + "author: {name: " + at(101) + ", email: a@b.test}\n", "author.name: 101 characters, and at most 100"},
		{base + "author: {name: A, email: " + email(255) + "}\n", "author.email: 255 characters, and at most 254"},
		{base + "author: {name: A, email: a@b.test}\ngit: {remote: https://example.test/" + at(513-len("https://example.test/")) + "}\n", "git.remote: 513 characters, and at most 512"},
		{base + "author: {name: A, email: a@b.test}\nallow: [" + at(261) + "]\n", "allow[0]: a host is at most 260 characters"},
		{base + "author: {name: A, email: a@b.test}\nenv: {" + strings.Repeat("A", 65) + ": x}\n", "is at most 64 characters"},
	} {
		_, err := daemon.ParseConfig([]byte(c.raw))
		require.Error(t, err, c.says)
		assert.Contains(t, err.Error(), c.says)
	}
	// at their bounds they are taken
	_, err := daemon.ParseConfig([]byte(base + "author: {name: " + at(100) + ", email: " + email(254) + "}\nallow: [" + at(260) + "]\nenv: {" + strings.Repeat("A", 64) + ": x}\n"))
	require.NoError(t, err)
}
