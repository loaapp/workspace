package daemon_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/daemon"
)

// Platform container is a daemon in a container whose port Docker publishes:
// it may listen on the container's interface, and nothing else of AgentCore's
// comes with it. The listen default is the address the daemon is told to
// publish; a socket is no use; the old loopback refusal stands without it.
func TestPlatformContainerMayListenOnAnInterface(t *testing.T) {
	p := newPlace(t)

	cfg, err := daemon.ParseConfig(p.configFor("", "platform: container\n"))
	require.NoError(t, err)
	assert.Equal(t, "0.0.0.0:8000", cfg.Listen)
	assert.Empty(t, cfg.TokenHeader, "no token header is defaulted: Authorization carries the token")

	cfg, err = daemon.ParseConfig(p.configFor("10.0.0.5:9000", "platform: container\n"))
	require.NoError(t, err)
	assert.Equal(t, "10.0.0.5:9000", cfg.Listen)

	_, err = daemon.ParseConfig(p.configFor("unix:/run/workspace/mcp.sock", "platform: container\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listen: a Unix socket is no use on platform container")

	// the rule outside the mode is as it was
	_, err = daemon.ParseConfig(p.configFor("0.0.0.0:7443", ""))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listen: 0.0.0.0 is not a loopback address")
	assert.Contains(t, err.Error(), "platform: container")
	_, err = daemon.ParseConfig(p.configFor("0.0.0.0:7443", "allowed_hosts: [localhost]\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "allowed_hosts: is for platform container")
}

// allowed_hosts names host names, never a pattern: an empty list, a wildcard,
// a name with a port, a scheme or a path, and an empty name are faults.
func TestAllowedHostsAreNamesNeverAny(t *testing.T) {
	p := newPlace(t)
	for _, list := range []string{"[]", `["*"]`, `["*.example.test"]`, `["localhost:8000"]`, `["http://localhost"]`, `["a/b"]`, `[""]`, `["a b"]`, `["0.0.0.0"]`, `["::"]`} {
		_, err := daemon.ParseConfig(p.configFor("", "platform: container\nallowed_hosts: "+list+"\n"))
		require.Error(t, err, list)
		assert.Contains(t, err.Error(), "allowed_hosts:", list)
	}
	cfg, err := daemon.ParseConfig(p.configFor("", "platform: container\nallowed_hosts: [localhost, 127.0.0.1, Workspace.Internal]\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"localhost", "127.0.0.1", "workspace.internal"}, cfg.AllowedHosts)
}

// post is one tools/list call with the Host and the token it is given.
func postAs(t *testing.T, url, host, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	require.NoError(t, err)
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// By default the container takes the loopback names, with any port (the
// host's published port is not the container's), and no other Host; the token
// is asked for first, so a caller without it learns nothing of the Host list.
func TestContainerHandlerChecksTheTokenThenTheHost(t *testing.T) {
	p := newPlace(t)
	url, token := p.startWith(t, "platform: container\n")

	for _, host := range []string{"127.0.0.1:49152", "localhost:49152", "localhost", "[::1]:49152", "LOCALHOST:1"} {
		status, _ := postAs(t, url, host, token)
		assert.Equal(t, http.StatusOK, status, host)
	}
	for _, host := range []string{"evil.example:8000", "127.0.0.1.evil.example", "10.0.0.5:8000"} {
		status, body := postAs(t, url, host, token)
		assert.Equal(t, http.StatusForbidden, status, host)
		assert.Contains(t, body, "allowed_hosts", "the refusal names the setting")
		status, body = postAs(t, url, host, "")
		assert.Equal(t, http.StatusUnauthorized, status, "no token: 401 before the Host is looked at")
		assert.NotContains(t, body, "allowed_hosts")
		status, _ = postAs(t, url, host, "wrong")
		assert.Equal(t, http.StatusUnauthorized, status)
	}
	status, _ := postAs(t, url, "127.0.0.1:49152", "")
	assert.Equal(t, http.StatusUnauthorized, status)
}

// A configured list replaces the default: its names are taken and the
// loopback names are not unless it holds them.
func TestContainerHandlerTakesTheConfiguredHosts(t *testing.T) {
	p := newPlace(t)
	url, token := p.startWith(t, "platform: container\nallowed_hosts: [workspace.internal]\n")
	status, _ := postAs(t, url, "Workspace.Internal:8000", token)
	assert.Equal(t, http.StatusOK, status)
	status, _ = postAs(t, url, "127.0.0.1:8000", token)
	assert.Equal(t, http.StatusForbidden, status)
}

// The platform brings nothing of AgentCore's: GET /ping is asked for the
// token, and the token_header is not defaulted.
func TestContainerIsNotAgentCore(t *testing.T) {
	p := newPlace(t)
	url, token := p.startWith(t, "platform: container\n")
	status, _, _ := ping(t, url)
	assert.Equal(t, http.StatusUnauthorized, status)
	status, _ = answerTo(t, url, "X-Workspace-Token", token)
	assert.Equal(t, http.StatusUnauthorized, status, "the header is not read")
}

// The daemon serves a listener that is not loopback in the mode and says so
// at the start: plain HTTP, to be published to the host's loopback only. With
// sandbox none it says what the token alone then guards.
func TestContainerStartSaysWhatItServes(t *testing.T) {
	p := newPlace(t)
	cfg, err := daemon.ParseConfig(p.configFor("127.0.0.1:0", "platform: container\n"))
	require.NoError(t, err)
	p.cfg = cfg
	d, _ := p.start(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, d.Serve(ctx, ln))
	log := p.log.String()
	assert.Equal(t, 1, strings.Count(log, "platform=container"))
	assert.Contains(t, log, "plain HTTP")
	assert.Contains(t, log, "127.0.0.1:")
	assert.Contains(t, log, "sandbox: none", "commands share the container's network")
}
