package egress_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/egress"
)

// resolver answers every host with one address ("" for none).
type resolver map[string]string

func (r resolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ip, ok := r[host]
	if !ok {
		ip = "93.184.216.34"
	}
	if ip == "" {
		return nil, fmt.Errorf("no such host %s", host)
	}
	return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u
}

// The address guard: private, loopback, link-local and metadata addresses
// are refused unless the operator allows them; the node's own address
// never (moved here from arbor:http's tests with the guard).
func TestTheAddressGuard(t *testing.T) {
	cases := map[string]struct {
		ip      string
		allow   []string
		self    []string
		refused bool
	}{
		"public":           {ip: "93.184.216.34"},
		"loopback":         {ip: "127.0.0.1", refused: true},
		"ipv6 loopback":    {ip: "::1", refused: true},
		"rfc1918":          {ip: "10.1.2.3", refused: true},
		"metadata":         {ip: "169.254.169.254", refused: true},
		"cgnat":            {ip: "100.64.0.9", refused: true},
		"ipv4-mapped":      {ip: "::ffff:10.0.0.1", refused: true},
		"ula":              {ip: "fd00::1", refused: true},
		"allowed cidr":     {ip: "10.1.2.3", allow: []string{"10.0.0.0/8"}},
		"allowed but self": {ip: "10.1.2.3", allow: []string{"10.0.0.0/8"}, self: []string{"10.1.2.3:443"}, refused: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			g, err := egress.New(c.allow, c.self)
			require.NoError(t, err)
			_, err = g.Check(context.Background(), mustURL(t, "https://billing.example/api"), resolver{"billing.example": c.ip})
			if !c.refused {
				assert.NoError(t, err)
				return
			}
			var r *egress.Refused
			assert.True(t, errors.As(err, &r), "%v", err)
		})
	}
}

// Plain http only to a target the operator allows (a CIDR or a
// host:port); an allowed target says so.
func TestPlainHTTPOnlyWhenAllowed(t *testing.T) {
	g, err := egress.New(nil, nil)
	require.NoError(t, err)
	_, err = g.Check(context.Background(), mustURL(t, "http://127.0.0.1:9000/x"), nil)
	var r *egress.Refused
	assert.True(t, errors.As(err, &r))

	g, err = egress.New([]string{"127.0.0.1:9000"}, nil)
	require.NoError(t, err)
	allowed, err := g.Check(context.Background(), mustURL(t, "http://127.0.0.1:9000/x"), nil)
	require.NoError(t, err)
	assert.True(t, allowed)

	g, err = egress.New([]string{"127.0.0.0/8"}, nil)
	require.NoError(t, err)
	allowed, err = g.Check(context.Background(), mustURL(t, "http://127.0.0.1:9000/x"), nil)
	require.NoError(t, err)
	assert.True(t, allowed)

	// a public host over plain http: refused, not allowed
	g, err = egress.New(nil, nil)
	require.NoError(t, err)
	_, err = g.Check(context.Background(), mustURL(t, "http://billing.example/x"), resolver{})
	assert.True(t, errors.As(err, &r))
}

// A host that does not resolve is Unresolved; a bad --http-allow entry is
// BadAllow; a URL without a usable port is BadTarget.
func TestTheGuardsOtherFailures(t *testing.T) {
	g, err := egress.New(nil, nil)
	require.NoError(t, err)
	_, err = g.Check(context.Background(), mustURL(t, "https://gone.example/x"), resolver{"gone.example": ""})
	var un *egress.Unresolved
	require.True(t, errors.As(err, &un))
	assert.Equal(t, "gone.example", un.Host)

	_, err = egress.New([]string{"not an address"}, nil)
	var ba *egress.BadAllow
	assert.True(t, errors.As(err, &ba))

	_, err = g.Check(context.Background(), mustURL(t, "https://billing.example:99999/x"), resolver{})
	var bt *egress.BadTarget
	assert.True(t, errors.As(err, &bt))
}

// The node's own address is refused even when its network is allowed, and
// a node listening on every address refuses loopback on its port.
func TestTheNodesOwnAddress(t *testing.T) {
	g, err := egress.New([]string{"127.0.0.0/8"}, []string{":8787"})
	require.NoError(t, err)
	_, err = g.Check(context.Background(), mustURL(t, "http://127.0.0.1:8787/v1"), nil)
	var r *egress.Refused
	assert.True(t, errors.As(err, &r))
	assert.Error(t, g.CheckAddr(netip.MustParseAddr("127.0.0.1"), 8787, true), "allowed by name, still the node")
	assert.NoError(t, g.CheckAddr(netip.MustParseAddr("127.0.0.1"), 9000, true))
}

// The guarded dialer refuses a refused address at connect time.
func TestTheGuardedDialer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	g, err := egress.New(nil, nil)
	require.NoError(t, err)
	_, err = g.DialContext(context.Background(), "tcp", ln.Addr().String())
	var r *egress.Refused
	assert.True(t, errors.As(err, &r), "%v", err)

	g, err = egress.New([]string{ln.Addr().String()}, nil)
	require.NoError(t, err)
	c, err := g.DialContext(context.Background(), "tcp", ln.Addr().String())
	require.NoError(t, err)
	_ = c.Close()
}

// PrivateHost is the static check: a literal loopback or private address,
// or localhost; never a name it would have to resolve.
func TestPrivateHost(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://127.0.0.1/x": true, "http://localhost:9000": true, "https://10.0.0.5": true,
		"https://169.254.169.254/latest": true, "https://example.com/hook": false, "https://93.184.216.34": false,
	} {
		assert.Equal(t, want, egress.PrivateHost(raw), raw)
	}
}
