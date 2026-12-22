package daemon_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/engine/enginetest"
)

// ping fetches GET /ping of the handler's server, with no token.
func ping(t *testing.T, url string) (status int, contentType string, body map[string]any) {
	t.Helper()
	res, err := http.Get(url + "/ping")
	require.NoError(t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	if res.StatusCode == http.StatusOK {
		require.NoError(t, json.Unmarshal(raw, &body), string(raw))
	}
	return res.StatusCode, res.Header.Get("Content-Type"), body
}

// On platform agentcore, a host that keeps a session by its liveness asks
// GET /ping, without the token, and is told Healthy or HealthyBusy and when that last changed. It
// is busy while a process runs or a call is held, and the answer holds
// nothing else. The ping never reaches the MCP server, and nothing else
// loses the token's check.
func TestPingSaysHealthyOrBusyWithoutTheToken(t *testing.T) {
	p := newPlace(t)
	token, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	p.cfg.Platform = daemon.PlatformAgentCore
	// this test is of the process and the held call: the grace after a call
	// is the busy tests' (busy_test.go)
	p.cfg.IdleGrace = -1
	deps := p.deps()
	clock := enginetest.NewClock(enginetest.T0)
	deps.Clock = clock
	d, err := daemon.New(context.Background(), p.cfg, deps)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close(context.Background()) })
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	status, contentType, body := ping(t, srv.URL)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "application/json", contentType)
	assert.Equal(t, map[string]any{"status": "Healthy", "time_of_last_update": float64(enginetest.T0.Unix())}, body, "nothing but the status and when it changed")

	// the time changes with the status and not with the pings
	clock.Advance(time.Minute)
	_, _, body = ping(t, srv.URL)
	assert.Equal(t, "Healthy", body["status"])
	assert.Equal(t, float64(enginetest.T0.Unix()), body["time_of_last_update"])

	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
	require.NoError(t, err)
	defer session.Close()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{"command": "sleep 300", "background": true}})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res.Content)

	busyAt := enginetest.T0.Add(time.Minute).Unix()
	_, _, body = ping(t, srv.URL)
	assert.Equal(t, "HealthyBusy", body["status"], "a process is running")
	assert.Equal(t, float64(busyAt), body["time_of_last_update"])
	clock.Advance(time.Minute)
	_, _, body = ping(t, srv.URL)
	assert.Equal(t, float64(busyAt), body["time_of_last_update"], "still busy: unchanged")

	// a call held is work too: the wait ends when the process does
	held := make(chan error, 1)
	go func() {
		_, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "process_wait", Arguments: map[string]any{"process": "p1", "until": "exit"}})
		held <- err
	}()
	killed, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "process_kill", Arguments: map[string]any{"process": "p1"}})
	require.NoError(t, err)
	require.False(t, killed.IsError, "%+v", killed.Content)
	require.NoError(t, <-held)

	// the server counts a call in flight until its handler returns, which can be a
	// moment after the client has the reply: ask again until it says Healthy
	clock.Advance(time.Minute)
	guard := time.After(30 * time.Second) // a hang guard only
	for {
		_, _, body = ping(t, srv.URL)
		if body["status"] == "Healthy" {
			break
		}
		select {
		case <-guard:
			t.Fatalf("still %v: the process ended and no call is held", body["status"])
		default:
			runtime.Gosched()
		}
	}
	assert.Equal(t, "Healthy", body["status"], "the process ended and no call is held")
	assert.Equal(t, float64(enginetest.T0.Add(3*time.Minute).Unix()), body["time_of_last_update"])

	// nothing else is answered without the token, and a ping is not recorded
	for name, method := range map[string]string{"POST /ping": http.MethodPost, "PUT /ping": http.MethodPut} {
		req, err := http.NewRequest(method, srv.URL+"/ping", strings.NewReader(`{}`))
		require.NoError(t, err)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err, name)
		res.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, res.StatusCode, name)
	}
	for _, path := range []string{"/", "/other", "/ping/", "/ping/x"} {
		res, err := http.Get(srv.URL + path)
		require.NoError(t, err, path)
		res.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, res.StatusCode, "GET "+path)
	}
	log := p.log.String()
	assert.NotContains(t, log, "ping")
	assert.Equal(t, 1, strings.Count(log, "tool=shell"), "no ping was a call")
}
