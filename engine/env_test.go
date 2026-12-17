package engine_test

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/egress"
	"github.com/loaapp/workspace/engine/proxy"
	"github.com/loaapp/workspace/engine/sandbox"

	"github.com/loaapp/workspace/internal/testenv"
)

// TestMain lets the test binary be bubblewrap's helper, as the arbor binary
// is on a node.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == sandbox.HelperArg {
		os.Exit(sandbox.HelperMain(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == holdArg {
		holdMain(os.Args[2:])
	}
	os.Exit(m.Run())
}

// hosts resolves the test's names to loopback.
type hosts map[string]string

func (h hosts) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ip, ok := h[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
}

type secretsMap map[string]string

func (s secretsMap) resolve(_ context.Context, ref string) (string, error) {
	name, ok := strings.CutPrefix(ref, "secret:")
	if !ok {
		return ref, nil // a literal is itself
	}
	v, ok := s[name]
	if !ok {
		return "", fmt.Errorf("no secret %s", name)
	}
	return v, nil
}

func shortTemp(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "cw")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// helperArgv is this test binary as bubblewrap's helper.
func helperArgv(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return []string{exe, sandbox.HelperArg}
}

// strategies are none and the machine's OS sandbox when it has one.
func strategies(t *testing.T) []string {
	t.Helper()
	out := []string{sandbox.None}
	for _, p := range sandbox.Detect(context.Background(), sandbox.DetectOptions{GOOS: runtime.GOOS, Temp: t.TempDir(), Helper: helperArgv(t)}) {
		if p.Available && p.Name != sandbox.None {
			out = append(out, p.Name)
		}
	}
	return out
}

// shellFixture is a git fixture whose engines have the machine's sandboxes
// (none allowed beside the OS's), a proxy over a guard that lets the test's
// loopback upstreams through as an operator's --http-allow would, and the
// test's secrets.
type shellFixture struct {
	*gitFixture
	px      *proxy.Proxy
	secrets secretsMap
}

func newShellFixture(t *testing.T, sec secretsMap, names hosts) *shellFixture {
	t.Helper()
	f := newGitFixture(t)
	g, err := egress.New([]string{"127.0.0.0/8"}, nil)
	require.NoError(t, err)
	px := proxy.New(proxy.Options{Guard: g, Resolver: names})
	probes := sandbox.Detect(context.Background(), sandbox.DetectOptions{GOOS: runtime.GOOS, Temp: t.TempDir(), Helper: helperArgv(t)})
	node := sandbox.NewNode(probes, []string{sandbox.Seatbelt, sandbox.Bubblewrap, sandbox.None}, helperArgv(t))
	f.Config.Sandbox, f.Config.Proxy, f.Config.PATH = node, px, "/usr/bin:/bin:/usr/sbin:/sbin"
	f.Config.IsSecretRef, f.Config.Secrets = isSecretRef, sec.resolve
	return &shellFixture{gitFixture: f, px: px, secrets: sec}
}

// run runs argv as the engine would run a workspace's command and answers
// what it printed and its exit code.
func (f *shellFixture) run(t *testing.T, actor string, argv ...string) (string, int) {
	t.Helper()
	cmd, done, err := f.eng(t, actor).Command(context.Background(), argv, "")
	require.NoError(t, err)
	defer done()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return out.String(), ee.ExitCode()
	}
	require.NoError(t, err, out.String())
	return out.String(), 0
}

// The child's environment is built from scratch (docs/coding-tools-design.md
// §3 "Credentials"): the engine's fixed variables (PATH the node's, a HOME
// and a TMPDIR of the workspace's own, the non-interactive set), the proxy's,
// and coding.env (a literal as written, a secret: reference resolved at the
// call); nothing of the node's own environment.
func TestTheChildsEnvironmentIsBuiltFromScratch(t *testing.T) {
	t.Setenv("ARBOR_NODE_ONLY", "leaked")
	ctx := context.Background()
	f := newShellFixture(t, secretsMap{"npm": "tok-123"}, hosts{})
	f.Policy.Sandbox = sandbox.None
	f.Policy.Env = map[string]string{"NODE_ENV": "development", "NPM_TOKEN": "secret:npm"}
	_, err := f.open(t, "p.a1", openInput{})
	require.NoError(t, err)
	out, code := f.run(t, "p.a1", "/usr/bin/env")
	require.Equal(t, 0, code, out)
	env := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		k, v, _ := strings.Cut(line, "=")
		env[k] = v
	}
	assert.NotContains(t, env, "ARBOR_NODE_ONLY")
	assert.Equal(t, "/usr/bin:/bin:/usr/sbin:/sbin", env["PATH"])
	assert.Equal(t, "development", env["NODE_ENV"])
	assert.Equal(t, "tok-123", env["NPM_TOKEN"], "a reference resolved for the child")
	for k, v := range map[string]string{"PAGER": "cat", "GIT_PAGER": "cat", "LESS": "-R", "PIP_PROGRESS_BAR": "off", "TQDM_DISABLE": "1", "NO_COLOR": "1", "CI": "1"} {
		assert.Equal(t, v, env[k], k)
	}
	require.NotEmpty(t, env["HOME"])
	require.NotEmpty(t, env["TMPDIR"])
	w := f.Space("p.a1")
	assert.False(t, strings.HasPrefix(env["HOME"], w.Root), "HOME is outside the clone")
	assert.NotEqual(t, os.Getenv("HOME"), env["HOME"])
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy"} {
		assert.True(t, strings.Contains(env[k], "127.0.0.1:"), "%s=%s", k, env[k])
	}
	assert.Contains(t, env, "NO_PROXY")
	assert.Contains(t, env["ALL_PROXY"], "socks5h://")

	// a reference that does not resolve refuses the command, naming it, never its value
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:missing"}
	_, err = f.open(t, "p.a2", openInput{})
	require.NoError(t, err)
	_, _, err = f.eng(t, "p.a2").Command(ctx, []string{"/usr/bin/true"}, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "NPM_TOKEN")
}

// The form of a reference is the embedder's (Config.IsSecretRef). An engine
// that was handed no rule takes every value of a policy's env as a literal:
// a value that looks like an embedder's reference reaches the child as it
// is written, and the resolver is never asked.
func TestWithNoRuleForReferencesEveryValueIsALiteral(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	f.Config.IsSecretRef = nil
	f.Config.Secrets = func(_ context.Context, ref string) (string, error) {
		t.Errorf("the resolver was asked for %q, and nothing said it was a reference", ref)
		return "resolved", nil
	}
	f.Policy.Sandbox = sandbox.None
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm", "GREETING": "hello ${NAME}"}
	_, err := f.open(t, "p.lit", openInput{})
	require.NoError(t, err)
	out, code := f.run(t, "p.lit", "/usr/bin/env")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "NPM_TOKEN=secret:npm\n")
	assert.Contains(t, out, "GREETING=hello ${NAME}\n")
}

// A command reaches an allowed name through the workspace's proxy, and a
// name coding.network.allow does not list is refused, under every strategy
// the machine has.
func TestACommandReachesTheNetworkThroughTheProxyOnly(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		testenv.Skip(t, "curl is not on this machine's PATH: the test drives it through the proxy")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "registry says hi") }))
	defer srv.Close()
	port, _ := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			f := newShellFixture(t, nil, hosts{"registry.allowed.test": "127.0.0.1", "evil.test": "127.0.0.1"})
			f.Policy.Sandbox = strategy
			f.Policy.Allow = []string{"registry.allowed.test"}
			actor := fmt.Sprintf("p.n%d", i)
			_, err := f.open(t, actor, openInput{})
			require.NoError(t, err)
			out, code := f.run(t, actor, "/usr/bin/curl", "-sS", "--max-time", "10", fmt.Sprintf("http://registry.allowed.test:%d/", port))
			require.Equal(t, 0, code, out)
			assert.Equal(t, "registry says hi", out)
			out, code = f.run(t, actor, "/usr/bin/curl", "-sS", "-f", "--max-time", "10", fmt.Sprintf("http://evil.test:%d/", port))
			assert.NotEqual(t, 0, code, out)
			// straight to the server, around the proxy: no route
			out, code = f.run(t, actor, "/usr/bin/curl", "-sS", "--noproxy", "*", "--max-time", "5", srv.URL)
			if strategy == sandbox.None {
				assert.Equal(t, 0, code, "no sandbox: nothing stops it (%s)", out)
			} else {
				assert.NotEqual(t, 0, code, "the sandbox has no route around the proxy: %s", out)
			}
			assert.Contains(t, strings.Join(f.eng(t, actor).NetworkRefusals(), "\n"), "evil.test")
		})
	}
}

// The scope a workspace's references resolve in is its resolver's own: an
// embedder makes a resolver for each workspace, and the engine hands it the
// reference and nothing about whose it is. Two workspaces of one embedder,
// each with its resolver, each get their own value for the same reference.
func TestAWorkspacesSecretsResolveThroughItsOwnResolver(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	f.Policy.Sandbox = sandbox.None
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
	asked := map[string][]string{}
	for name, token := range map[string]string{"p.t1": "tok-acme", "p.t2": "tok-app"} {
		f.Config.Secrets = func(_ context.Context, ref string) (string, error) {
			asked[name] = append(asked[name], ref)
			return token, nil
		}
		_, err := f.open(t, name, openInput{})
		require.NoError(t, err)
	}
	out, code := f.run(t, "p.t1", "/usr/bin/env")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "NPM_TOKEN=tok-acme", "the tenant's own token")
	out, code = f.run(t, "p.t2", "/usr/bin/env")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "NPM_TOKEN=tok-app")
	assert.Equal(t, map[string][]string{"p.t1": {"secret:npm"}, "p.t2": {"secret:npm"}}, asked, "each resolver was asked for the reference, by its own workspace only")
}
