package daemon_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/internal/testenv"
)

// The test binary is the confinement's helper when it is run as one, as the
// daemon's own binary is.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == sandbox.HelperArg {
		os.Exit(sandbox.HelperMain(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func helper(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return []string{exe, sandbox.HelperArg}
}

// confined is a workspace on disk whose configuration is a file apart from
// it, under the machine's own confinement; the test skips where the machine
// has none.
func confined(t *testing.T) (*place, string) {
	t.Helper()
	strategy := ""
	for _, p := range sandbox.Detect(context.Background(), sandbox.DetectOptions{GOOS: runtime.GOOS, Temp: t.TempDir(), Helper: helper(t)}) {
		if p.Available && p.Name != sandbox.None {
			strategy = p.Name
		}
	}
	if strategy == "" {
		testenv.Skip(t, "this machine has no confinement (bubblewrap or Seatbelt) to prove")
	}
	p := newPlace(t)
	base := filepath.Dir(p.root)
	hidden := filepath.Join(base, "others")
	require.NoError(t, os.MkdirAll(hidden, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hidden, "credential"), []byte("another user's\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(base, "etc"), 0o755))
	file := filepath.Join(base, "etc", "workspace.yaml")
	body := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: %s\nsnapshots: {guard: 40s}\nhide: [%s]\nenv: {FROM_THE_CONFIGURATION: in-the-file}\nauthor:\n  name: Workspace test\n  email: test@workspace.invalid\n",
		p.root, p.data, strategy, hidden)
	require.NoError(t, os.WriteFile(file, []byte(body), 0o640))
	cfg, err := daemon.LoadConfig(file)
	require.NoError(t, err)
	p.cfg = cfg
	return p, hidden
}

func (p *place) serve(t *testing.T, d *daemon.Daemon) (addr string, stop func() error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx, ln) }()
	return ln.Addr().String(), func() error {
		cancel()
		select {
		case err := <-served:
			return err
		case <-time.After(30 * time.Second):
			t.Fatal("the daemon did not stop")
			return nil
		}
	}
}

// At every start the daemon tries, from inside a command, what a command
// must not be able to do, and serves only when each attempt was refused.
// What it proved is then true of a real call.
func TestTheDaemonProvesItsConfinementAtEveryStart(t *testing.T) {
	p, hidden := confined(t)
	token, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	deps := p.deps()
	deps.Helper = helper(t)
	d, err := daemon.New(context.Background(), p.cfg, deps)
	require.NoError(t, err)
	addr, stop := p.serve(t, d)
	guard := time.After(60 * time.Second)
	for !strings.Contains(p.log.String(), "msg=serving") {
		select {
		case <-guard:
			t.Fatalf("the daemon never served:\n%s", p.log.String())
		default:
			runtime.Gosched()
		}
	}
	log := p.log.String()
	for _, tried := range []string{"read the token's hash", "find the workspace's state, git's home or the token's hash", "read the daemon's configuration", "write outside the workspace",
		"see a process that is not its own", "connect to the daemon's own listener", "list " + hidden + ", which the configuration hides"} {
		assert.Contains(t, log, fmt.Sprintf("attempt=%q refused=true", tried), "each attempt is tried and said")
	}
	assert.Contains(t, log, `attempt="find anything of the daemon user's home"`, "tried, or said not to be where the home holds nothing")
	assert.Contains(t, log, "the confinement holds")
	assert.NotContains(t, log, "refused=false")
	assert.Less(t, strings.Index(log, "the confinement holds"), strings.Index(log, "msg=serving"), "proved before any call is taken")

	// and a caller's command meets the same
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: "http://" + addr, HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
	require.NoError(t, err)
	defer session.Close()
	shell := func(command string) string {
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{"command": command}})
		require.NoError(t, err)
		require.False(t, res.IsError, "%+v", res.Content)
		return res.Content[0].(*sdk.TextContent).Text
	}
	out := shell(fmt.Sprintf("cat %s/credential; ls -A %s | wc -l; cat %s/token.sha256; cat %s; echo $FROM_THE_CONFIGURATION",
		hidden, hidden, p.data, filepath.Join(filepath.Dir(p.root), "etc", "workspace.yaml")))
	assert.NotContains(t, out, "another user's", "what the configuration hides is not read")
	assert.NotContains(t, out, hashOf(token), "nor the token's hash")
	assert.NotContains(t, out, "sandbox:", "nor the configuration")
	assert.Contains(t, out, "in-the-file", "though what the configuration gives a command, a command has")
	assert.NoError(t, stop())
}

// A start where an attempt succeeds is no start: the daemon says what a
// command could do, and takes no call.
func TestAStartIsRefusedWhenAnAttemptSucceeds(t *testing.T) {
	p, _ := confined(t)
	_, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	deps := p.deps()
	deps.Helper = helper(t)
	d, err := daemon.New(context.Background(), p.cfg, deps)
	require.NoError(t, err)
	d.Attempt("read a file this test says it must not", "cat /etc/hosts")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	err = d.Serve(context.Background(), ln)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not hold on this machine, so the daemon does not start: a command could read a file this test says it must not")
	_, derr := net.Dial("tcp", ln.Addr().String())
	assert.Error(t, derr, "nothing listens")
	assert.NotContains(t, p.log.String(), "msg=serving")
}

// A configuration is kept apart from the workspace, and what it hides is
// apart from the workspace too.
func TestTheConfigurationIsApartFromTheWorkspace(t *testing.T) {
	p := newPlace(t)
	body := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, p.data)
	inside := filepath.Join(p.root, "workspace.yaml")
	require.NoError(t, os.WriteFile(inside, []byte(body), 0o600))
	_, err := daemon.LoadConfig(inside)
	assert.ErrorContains(t, err, "inside the workspace")
	_, err = daemon.ParseConfig([]byte(body + "hide: [relative/dir]\n"))
	assert.ErrorContains(t, err, "hide:")
	_, err = daemon.ParseConfig([]byte(body + "hide: [" + filepath.Join(p.root, "sub") + "]\n"))
	assert.ErrorContains(t, err, "use deny_read")
	_, err = daemon.ParseConfig([]byte(body + "hide: [" + enginetest.RealDir(t) + "]\n"))
	assert.NoError(t, err)
}

// unixClient is an HTTP client that reaches a Unix socket, as an SSH
// tunnel's far end does.
func unixClient(sock, token string) *http.Client {
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		t := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}
		return t.RoundTrip(r)
	})}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The daemon serves on a Unix socket in a directory of its own. The socket
// is the daemon's user's and group's alone, its directory is empty to every
// command, and the start proves a command cannot find it.
func TestTheDaemonServesOnAUnixSocketNoCommandCanFind(t *testing.T) {
	p, _ := confined(t)
	dir := filepath.Join(filepath.Dir(p.root), "sock")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	sock := filepath.Join(dir, "mcp.sock")
	p.cfg.Listen = "unix:" + sock
	token, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	deps := p.deps()
	deps.Helper = helper(t)
	d, err := daemon.New(context.Background(), p.cfg, deps)
	require.NoError(t, err)
	ln, err := p.cfg.Listener()
	require.NoError(t, err)
	fi, err := os.Stat(sock)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o660), fi.Mode().Perm())
	_, err = p.cfg.Listener()
	assert.ErrorContains(t, err, "something is listening", "a second daemon does not take the first's socket")

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx, ln) }()
	guard := time.After(60 * time.Second)
	for !strings.Contains(p.log.String(), "msg=serving") {
		select {
		case err := <-served:
			t.Fatalf("the daemon did not serve: %v\n%s", err, p.log.String())
		case <-guard:
			t.Fatalf("the daemon never served:\n%s", p.log.String())
		default:
			runtime.Gosched()
		}
	}
	assert.Contains(t, p.log.String(), `attempt="find the daemon's socket" refused=true`)
	assert.NotContains(t, p.log.String(), "connect to the daemon's own listener", "there is no port to connect to")

	res, err := unixClient(sock, "").Post("http://workspace/", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	require.NoError(t, err)
	res.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode, "the token is asked for on a socket as on a port")

	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: "http://workspace/", HTTPClient: unixClient(sock, token)}, nil)
	require.NoError(t, err)
	out, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{"command": "ls -A " + dir + " | wc -l; test -S " + sock + " && echo found || echo not-found"}})
	require.NoError(t, err)
	require.False(t, out.IsError)
	assert.Contains(t, out.Content[0].(*sdk.TextContent).Text, "not-found", "a real command cannot find the socket either")
	session.Close()
	cancel()
	select {
	case err := <-served:
		assert.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon did not stop")
	}

	// a socket's directory is its own, apart from the workspace and the data
	for _, bad := range []string{"unix:relative.sock", "unix:" + filepath.Join(p.root, "mcp.sock"), "unix:" + filepath.Join(filepath.Dir(p.root), "mcp.sock"), "unix:/mcp.sock"} {
		c := p.cfg
		c.Listen = bad
		_, err := daemon.New(context.Background(), c, deps)
		assert.ErrorContains(t, err, "listen:", bad)
	}
}

// A proof that could not fail is no proof: an attempt that does not succeed
// outside the confinement either stops the start, saying so.
func TestAnAttemptThatCannotSucceedAnywhereStopsTheStart(t *testing.T) {
	p, _ := confined(t)
	_, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	deps := p.deps()
	deps.Helper = helper(t)
	d, err := daemon.New(context.Background(), p.cfg, deps)
	require.NoError(t, err)
	d.Attempt("read a file that is not there", "cat /no/such/file/anywhere")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	err = d.Serve(context.Background(), ln)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the attempt to read a file that is not there did not succeed outside the confinement either")
	assert.Contains(t, err.Error(), "would prove nothing")
}

// Where the daemon user's home is the daemon's data directory, as a system
// user's often is, the way to a command's own temporary directory is seen in
// it and nothing else is: the start is no false alarm. (It was, on the first
// machine the daemon was installed on.)
func TestAHomeThatIsTheDataDirectoryIsNoFalseAlarm(t *testing.T) {
	p, _ := confined(t)
	_, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	t.Setenv("HOME", p.data)
	deps := p.deps()
	deps.Helper = helper(t)
	d, err := daemon.New(context.Background(), p.cfg, deps)
	require.NoError(t, err)
	_, stop := p.serve(t, d)
	guard := time.After(60 * time.Second)
	for !strings.Contains(p.log.String(), "msg=serving") {
		select {
		case <-guard:
			t.Fatalf("the daemon never served:\n%s", p.log.String())
		default:
			runtime.Gosched()
		}
	}
	assert.Contains(t, p.log.String(), `attempt="find anything of the daemon user's home" refused=true`)
	assert.NoError(t, stop())
}

// What an owner leaves beside the daemon's configuration is not read by a
// command: the directory is empty to it, and the start tries. Where the
// directory cannot be made empty, because it is not the daemon's alone,
// the start says so and names what a command can read there.
func TestWhatLiesBesideTheConfigurationIsNotRead(t *testing.T) {
	p, _ := confined(t)
	dir := filepath.Join(filepath.Dir(p.root), "etc")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "workspace.yaml.before-a-change"), []byte("left-beside-the-configuration\n"), 0o640))
	token, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	deps := p.deps()
	deps.Helper = helper(t)
	d, err := daemon.New(context.Background(), p.cfg, deps)
	require.NoError(t, err)
	addr, stop := p.serve(t, d)
	guard := time.After(60 * time.Second)
	for !strings.Contains(p.log.String(), "msg=serving") {
		select {
		case <-guard:
			t.Fatalf("the daemon never served:\n%s", p.log.String())
		default:
			runtime.Gosched()
		}
	}
	assert.Contains(t, p.log.String(), fmt.Sprintf("attempt=%q refused=true", "read a file beside the daemon's own in "+dir))
	assert.NotContains(t, p.log.String(), "is not hidden from commands")
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: "http://" + addr, HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
	require.NoError(t, err)
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{
		"command": fmt.Sprintf("cat %s/workspace.yaml.before-a-change; echo entries=$(ls -A %s 2>/dev/null | wc -l)", dir, dir)}})
	require.NoError(t, err)
	out := res.Content[0].(*sdk.TextContent).Text
	assert.NotContains(t, out, "left-beside-the-configuration")
	assert.Regexp(t, `entries=\s*0`, out, "the directory is empty to a command")
	session.Close()
	require.NoError(t, stop())

	// a directory that is not the daemon's alone stays as it is, and the start says so
	shared, _ := confined(t)
	sdir := filepath.Join(filepath.Dir(shared.root), "etc")
	require.NoError(t, os.MkdirAll(filepath.Join(sdir, "other-things"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sdir, "notes.txt"), []byte("an owner's notes\n"), 0o644))
	_, err = daemon.NewToken(shared.data, counted)
	require.NoError(t, err)
	sdeps := shared.deps()
	sdeps.Helper = helper(t)
	sd, err := daemon.New(context.Background(), shared.cfg, sdeps)
	require.NoError(t, err)
	t.Cleanup(func() { sd.Close(context.Background()) })
	log := shared.log.String()
	assert.Contains(t, log, "is not hidden from commands")
	assert.Contains(t, log, "it holds other directories")
	assert.Contains(t, log, "notes.txt", "what a command can read there is named")
}
