package daemon_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/daemon"
)

// headed sends one header with every request.
type headed struct{ name, value string }

func (h headed) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(h.name, h.value)
	return http.DefaultTransport.RoundTrip(r)
}

// startWith starts a daemon over the place with the configuration's extra
// lines, and serves its handler.
func (p *place) startWith(t *testing.T, extra string) (url, token string) {
	t.Helper()
	raw := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: none\nsnapshots: {guard: 40s}\nauthor: {name: A, email: a@b.test}\n%s", p.root, p.data, extra)
	cfg, err := daemon.ParseConfig([]byte(raw))
	require.NoError(t, err)
	p.cfg = cfg
	d, token := p.start(t)
	srv := httptest.NewServer(d.Handler())
	t.Cleanup(srv.Close)
	return srv.URL, token
}

// answerTo is the status and body of one POST carrying a header, none when
// name is "".
func answerTo(t *testing.T, url, name, value string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if name != "" {
		req.Header.Set(name, value)
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// Where token_header names a header, the token itself in that header is
// taken as Authorization's Bearer is: for a host whose signing occupies
// Authorization. Nothing else in the header is the token, and the 401 names
// the header and shows no value.
func TestTheTokenIsTakenFromTheConfiguredHeader(t *testing.T) {
	p := newPlace(t)
	url, token := p.startWith(t, "token_header: x-workspace-token\n")
	assert.Equal(t, "X-Workspace-Token", p.cfg.TokenHeader, "canonical")

	connect := func(rt http.RoundTripper) error {
		session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
			&sdk.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: rt}}, nil)
		if err == nil {
			session.Close()
		}
		return err
	}
	require.NoError(t, connect(headed{"X-Workspace-Token", token}), "the raw token in the header")
	require.NoError(t, connect(bearer{token}), "Authorization still works")

	for name, c := range map[string]struct{ header, value string }{
		"a wrong value":                         {"X-Workspace-Token", "wst_AAAA"},
		"Bearer in the header":                  {"X-Workspace-Token", "Bearer " + token},
		"nothing":                               {"", ""},
		"another header":                        {"X-Other-Token", token},
		"the token as Authorization, no scheme": {"Authorization", token},
	} {
		code, body := answerTo(t, url, c.header, c.value)
		assert.Equal(t, http.StatusUnauthorized, code, name)
		assert.Contains(t, body, "X-Workspace-Token", name)
		assert.NotContains(t, body, token, name)
	}
	assert.NotContains(t, p.log.String(), token)
	assert.NotContains(t, p.log.String(), "wst_AAAA")
}

// Without token_header the header is nothing to the daemon.
func TestTheTokenHeaderIsIgnoredUnlessConfigured(t *testing.T) {
	p := newPlace(t)
	url, token := p.startWith(t, "")
	assert.Empty(t, p.cfg.TokenHeader)
	code, body := answerTo(t, url, "X-Workspace-Token", token)
	assert.Equal(t, http.StatusUnauthorized, code)
	assert.NotContains(t, body, "X-Workspace-Token", "no header is named")
	assert.Contains(t, body, "Authorization: Bearer <token>")
}

// token_header is a header's name, and not Authorization or one of AWS's.
func TestTheTokenHeaderIsAName(t *testing.T) {
	p := newPlace(t)
	ok := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:7443\nsandbox: none\nauthor: {name: A, email: a@b.test}\n", p.root, p.data)

	for _, name := range []string{"X-Workspace-Token", "x-workspace-token", "Workspace_Token.1", strings.Repeat("a", 64)} {
		cfg, err := daemon.ParseConfig([]byte(ok + "token_header: " + name + "\n"))
		require.NoError(t, err, name)
		assert.NotEmpty(t, cfg.TokenHeader)
	}
	for name, want := range map[string]string{
		"Authorization":                     "Authorization is read already",
		"authorization":                     "Authorization is read already",
		"X-Amzn-Foo":                        "AWS's own",
		"x-amz-security-token":              "AWS's own",
		`"X Token"`:                         "not an HTTP header's name",
		`"X-Token:"`:                        "not an HTTP header's name",
		`"   "`:                             "the name is empty",
		`"` + strings.Repeat("a", 65) + `"`: "65 characters, and at most 64",
	} {
		_, err := daemon.ParseConfig([]byte(ok + "token_header: " + name + "\n"))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "token_header: ", name)
		assert.Contains(t, err.Error(), want, name)
	}
}
