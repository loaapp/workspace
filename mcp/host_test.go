package mcp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A server on a loopback address refuses, as the SDK does by default, a
// request whose Host is not one (DNS rebinding); AnyHost takes it, for a
// server behind a front door that keeps the caller's Host.
func TestAnyHostTakesAHostThatIsNotLoopback(t *testing.T) {
	const host = "bedrock-agentcore.us-east-1.amazonaws.com"
	for _, anyHost := range []bool{false, true} {
		srv := httptest.NewServer(Handler(reporting(t, map[string]any{}, nil), Options{Name: "t", Version: "0", AnyHost: anyHost}))
		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		require.NoError(t, err)
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		res.Body.Close()
		srv.Close()
		if anyHost {
			assert.Equal(t, http.StatusOK, res.StatusCode)
		} else {
			assert.Equal(t, http.StatusForbidden, res.StatusCode)
		}
	}
}
