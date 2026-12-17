package daemon_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/daemon"
)

// configFor is a configuration's text over the place, with listen given only
// where it is not "", and the extra lines after it.
func (p *place) configFor(listen, extra string) []byte {
	raw := fmt.Sprintf("root: %s\ndata: %s\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, p.data)
	if listen != "" {
		raw += "listen: " + listen + "\n"
	}
	return []byte(raw + extra)
}

// Platform agentcore gives the daemon the port AgentCore reaches an MCP server
// on and the header its allowlist can carry a token in, and each stays
// settable. Without the platform neither is defaulted.
func TestPlatformAgentCoreHasItsDefaults(t *testing.T) {
	p := newPlace(t)

	cfg, err := daemon.ParseConfig(p.configFor("", "platform: agentcore\n"))
	require.NoError(t, err)
	assert.True(t, cfg.AgentCore())
	assert.Equal(t, "0.0.0.0:8000", cfg.Listen)
	assert.Equal(t, "X-Workspace-Token", cfg.TokenHeader)

	cfg, err = daemon.ParseConfig(p.configFor("10.0.0.5:9000", "platform: agentcore\ntoken_header: x-token\n"))
	require.NoError(t, err)
	assert.Equal(t, "10.0.0.5:9000", cfg.Listen)
	assert.Equal(t, "X-Token", cfg.TokenHeader)

	_, err = daemon.ParseConfig(p.configFor("", ""))
	require.Error(t, err, "no listen, and no platform to default it")
	assert.Contains(t, err.Error(), "listen:")

	cfg, err = daemon.ParseConfig(p.configFor("127.0.0.1:7443", ""))
	require.NoError(t, err)
	assert.False(t, cfg.AgentCore())
	assert.Empty(t, cfg.TokenHeader)
}

// A non-loopback address is the platform's alone; a socket is no use there; a
// platform that is not known is a fault.
func TestPlatformDecidesWhereTheDaemonMayListen(t *testing.T) {
	p := newPlace(t)

	_, err := daemon.ParseConfig(p.configFor("0.0.0.0:7443", ""))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listen: 0.0.0.0 is not a loopback address")
	assert.Contains(t, err.Error(), "platform: agentcore and platform: container are the exceptions")

	_, err = daemon.ParseConfig(p.configFor("0.0.0.0:7443", "platform: agentcore\n"))
	assert.NoError(t, err)

	_, err = daemon.ParseConfig(p.configFor("unix:/run/workspace/mcp.sock", "platform: agentcore\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listen: a Unix socket is no use on platform agentcore")

	for _, name := range []string{"aws", "AgentCore", `"  "`} {
		_, err = daemon.ParseConfig(p.configFor("127.0.0.1:7443", "platform: "+name+"\n"))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "platform: ", name)
		assert.Contains(t, err.Error(), "is not known", name)
	}
}

// The start log says the platform once, in the line that says where the daemon
// serves, and says nothing of one where there is none. On the platform the
// daemon serves a listener that is not loopback.
func TestTheStartLogSaysThePlatform(t *testing.T) {
	for _, platform := range []string{"agentcore", ""} {
		p := newPlace(t)
		extra := ""
		if platform != "" {
			extra = "platform: " + platform + "\n"
		}
		cfg, err := daemon.ParseConfig(p.configFor("127.0.0.1:0", extra))
		require.NoError(t, err)
		p.cfg = cfg
		d, _ := p.start(t)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.NoError(t, d.Serve(ctx, ln))
		if platform == "" {
			assert.NotContains(t, p.log.String(), "platform=")
		} else {
			assert.Equal(t, 1, strings.Count(p.log.String(), "platform=agentcore"))
		}
	}
}

// Off the platform, GET /ping is nothing special: it is asked for the token as
// every request is, and with it reaches the MCP server, which answers no ping.
func TestPingIsAnyOtherRequestOffThePlatform(t *testing.T) {
	p := newPlace(t)
	d, token := p.start(t)
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	status, _, _ := ping(t, srv.URL)
	assert.Equal(t, http.StatusUnauthorized, status)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/ping", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	assert.NotContains(t, string(body), "Healthy", "no ping is answered")
	assert.NotEqual(t, http.StatusUnauthorized, res.StatusCode, "the token is taken")
}

// With the platform, a request that carries AgentCore's Host is taken on a
// loopback listener, where the MCP library alone answers it 403; the token
// still decides.
func TestPlatformTakesAHostThatIsNotLoopback(t *testing.T) {
	const host = "bedrock-agentcore.us-east-1.amazonaws.com"
	for _, platform := range []bool{true, false} {
		p := newPlace(t)
		extra := ""
		if platform {
			extra = "platform: agentcore\n"
		}
		url, token := p.startWith(t, extra)

		post := func(token string) int {
			req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			require.NoError(t, err)
			req.Host = host
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			res.Body.Close()
			return res.StatusCode
		}
		assert.Equal(t, http.StatusUnauthorized, post(""), "platform %v: no token", platform)
		if platform {
			assert.Equal(t, http.StatusOK, post(token))
		} else {
			assert.Equal(t, http.StatusForbidden, post(token))
		}
	}
}
