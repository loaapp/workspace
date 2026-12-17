package proxy

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/egress"
)

// names resolves the test's host names to loopback, as a DNS would to a
// real host: the proxy resolves every admitted name itself.
type names map[string]string

func (n names) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ip, ok := n[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
}

// upstream is an HTTP server on loopback that answers its own name.
func upstream(t *testing.T, name string) (*httptest.Server, int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s", name, r.URL.Path)
	}))
	t.Cleanup(srv.Close)
	port, _ := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	return srv, port
}

// newProxy is a proxy whose guard lets loopback through as the operator's
// --http-allow would (the test's upstreams live there), so the rules under
// test are the allowlist's and the loopback rule's.
func newProxy(t *testing.T, n names, allow ...string) *Proxy {
	t.Helper()
	g, err := egress.New(allow, nil)
	require.NoError(t, err)
	return New(Options{Guard: g, Resolver: n})
}

func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "px")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func client(ep *Endpoint) *http.Client {
	u, _ := url.Parse("http://" + ep.Addr)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}, Timeout: 10 * time.Second}
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	resp, err := c.Get(u)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// A host coding.network.allow names (exact or *.suffix) is reached through
// the proxy, plain HTTP and CONNECT alike; any other is refused, and the
// refusal is kept for the command's result.
func TestTheProxyAdmitsTheAllowedNamesOnly(t *testing.T) {
	_, port := upstream(t, "up")
	p := newProxy(t, names{"api.allowed.test": "127.0.0.1", "deep.cdn.test": "127.0.0.1", "denied.test": "127.0.0.1"}, "127.0.0.0/8")
	ep, err := p.Open(Rules{Allow: []string{"api.allowed.test", "*.cdn.test"}}, shortDir(t))
	require.NoError(t, err)
	defer ep.Close()
	c := client(ep)

	code, body := get(t, c, fmt.Sprintf("http://api.allowed.test:%d/x", port))
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "up /x", body)
	code, body = get(t, c, fmt.Sprintf("http://deep.cdn.test:%d/y", port))
	require.Equal(t, http.StatusOK, code, body)

	code, body = get(t, c, fmt.Sprintf("http://denied.test:%d/z", port))
	assert.Equal(t, http.StatusForbidden, code)
	assert.Contains(t, body, "coding.network.allow")
	code, _ = get(t, c, fmt.Sprintf("http://cdn.test:%d/", port))
	assert.Equal(t, http.StatusForbidden, code, "*.cdn.test is the subdomains, not the name itself")

	// CONNECT, as a client of an https URL opens it
	conn, err := net.Dial("tcp", ep.Addr)
	require.NoError(t, err)
	fmt.Fprintf(conn, "CONNECT api.allowed.test:%d HTTP/1.1\r\nHost: api.allowed.test:%d\r\n\r\n", port, port)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	fmt.Fprintf(conn, "GET /tunnel HTTP/1.1\r\nHost: api.allowed.test\r\nConnection: close\r\n\r\n")
	resp, err = http.ReadResponse(br, nil)
	require.NoError(t, err)
	b, _ := io.ReadAll(resp.Body)
	assert.Equal(t, "up /tunnel", string(b))
	conn.Close()

	refused := ep.Refusals()
	require.NotEmpty(t, refused)
	assert.Contains(t, strings.Join(refused, "\n"), "denied.test")
	assert.Empty(t, ep.Refusals(), "drained once read")
}

// The proxy resolves an admitted name and refuses an address the node's
// guard refuses (loopback, private, link-local and the metadata address,
// multicast) unless the operator allowed it: a name in the allowlist that
// resolves to 169.254.169.254 reaches nothing.
func TestTheProxyRefusesWhatTheGuardRefuses(t *testing.T) {
	_, port := upstream(t, "up")
	p := newProxy(t, names{"rebind.test": "127.0.0.1", "meta.test": "169.254.169.254", "multi.test": "224.0.0.1"})
	ep, err := p.Open(Rules{Allow: []string{"rebind.test", "meta.test", "multi.test", "nowhere.test"}}, shortDir(t))
	require.NoError(t, err)
	defer ep.Close()
	c := client(ep)
	for _, host := range []string{"rebind.test", "meta.test", "multi.test"} {
		code, body := get(t, c, fmt.Sprintf("http://%s:%d/", host, port))
		assert.Equal(t, http.StatusForbidden, code, host)
		assert.Contains(t, body, "address", host)
	}
	code, body := get(t, c, fmt.Sprintf("http://nowhere.test:%d/", port))
	assert.Equal(t, http.StatusBadGateway, code)
	assert.Contains(t, body, "resolve")
}

// Loopback is reached only at the ports the workspace's own processes
// bound (a dev server), through the socket the rules name for the port when
// there is one (bubblewrap's helper), else over TCP; every other loopback
// port is refused, whatever the operator allows.
func TestLoopbackIsTheWorkspacesOwnPortsOnly(t *testing.T) {
	_, own := upstream(t, "devserver")
	_, other := upstream(t, "node")
	bound := []int{own}
	p := newProxy(t, names{}, "127.0.0.0/8")
	ep, err := p.Open(Rules{Loopback: func() []int { return bound }}, shortDir(t))
	require.NoError(t, err)
	defer ep.Close()
	c := client(ep)
	for _, host := range []string{"localhost", "127.0.0.1"} {
		code, body := get(t, c, fmt.Sprintf("http://%s:%d/app", host, own))
		require.Equal(t, http.StatusOK, code, body)
		assert.Equal(t, "devserver /app", body)
		code, body = get(t, c, fmt.Sprintf("http://%s:%d/", host, other))
		assert.Equal(t, http.StatusForbidden, code, "a port the workspace did not bind")
		assert.Contains(t, body, fmt.Sprintf("nothing this workspace started listens on port %d now", other))
		assert.Contains(t, body, fmt.Sprintf("have bound: %d.", own), "the ports bound are listed")
		assert.Contains(t, body, "wait for it with `process_wait` until `listening`", "a server just started may not have bound yet")
	}

	// once its process is gone the port is refused, and the reason says what
	// is bound now: "none yet" would be said of a server that had just died
	bound = nil
	code, body := get(t, c, fmt.Sprintf("http://127.0.0.1:%d/app", own))
	assert.Equal(t, http.StatusForbidden, code)
	assert.Contains(t, body, "have bound: none.")

	// through a socket: the port's socket answers, not the TCP port
	sockDir := shortDir(t)
	sock := filepath.Join(sockDir, "s.sock")
	ul, err := net.Listen("unix", sock)
	require.NoError(t, err)
	defer ul.Close()
	go http.Serve(ul, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "via socket") }))
	ep2, err := p.Open(Rules{Loopback: func() []int { return []int{4242} }, PortSocket: func(port int) string {
		if port == 4242 {
			return sock
		}
		return ""
	}}, shortDir(t))
	require.NoError(t, err)
	defer ep2.Close()
	code, body = get(t, client(ep2), "http://localhost:4242/")
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "via socket", body)
}

// SOCKS5 on the same port (ALL_PROXY=socks5h://...), names resolved by the
// proxy: the same rules.
func TestSOCKS5KeepsTheSameRules(t *testing.T) {
	_, port := upstream(t, "up")
	p := newProxy(t, names{"api.allowed.test": "127.0.0.1"}, "127.0.0.0/8")
	ep, err := p.Open(Rules{Allow: []string{"api.allowed.test"}}, shortDir(t))
	require.NoError(t, err)
	defer ep.Close()
	ok := socks(t, ep.Addr, "api.allowed.test", port)
	require.NotNil(t, ok)
	fmt.Fprintf(ok, "GET /s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(ok), nil)
	require.NoError(t, err)
	b, _ := io.ReadAll(resp.Body)
	assert.Equal(t, "up /s", string(b))
	ok.Close()
	assert.Nil(t, socks(t, ep.Addr, "denied.test", port))

	// and through the endpoint's Unix socket, as bubblewrap's helper reaches it
	conn, err := net.Dial("unix", ep.Socket)
	require.NoError(t, err)
	fmt.Fprintf(conn, "GET http://api.allowed.test:%d/u HTTP/1.1\r\nHost: api.allowed.test\r\n\r\n", port)
	resp, err = http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	b, _ = io.ReadAll(resp.Body)
	assert.Equal(t, "up /u", string(b))
	conn.Close()
}

// socks opens a SOCKS5 CONNECT to host:port; nil when the proxy refused.
func socks(t *testing.T, proxy, host string, port int) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", proxy)
	require.NoError(t, err)
	_, err = c.Write([]byte{5, 1, 0})
	require.NoError(t, err)
	hello := make([]byte, 2)
	_, err = io.ReadFull(c, hello)
	require.NoError(t, err)
	require.Equal(t, []byte{5, 0}, hello)
	req := []byte{5, 1, 0, 3, byte(len(host))}
	req = append(req, host...)
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	_, err = c.Write(req)
	require.NoError(t, err)
	rep := make([]byte, 10)
	_, err = io.ReadFull(c, rep)
	require.NoError(t, err)
	if rep[1] != 0 {
		c.Close()
		return nil
	}
	return c
}

// Close stops the endpoint's listeners; the proxy's other endpoints stay.
func TestCloseStopsOneEndpoint(t *testing.T) {
	p := newProxy(t, names{})
	a, err := p.Open(Rules{}, shortDir(t))
	require.NoError(t, err)
	b, err := p.Open(Rules{}, shortDir(t))
	require.NoError(t, err)
	defer b.Close()
	require.NoError(t, a.Close())
	_, err = net.Dial("tcp", a.Addr)
	assert.Error(t, err)
	c, err := net.Dial("tcp", b.Addr)
	require.NoError(t, err)
	c.Close()
	assert.Equal(t, 1, p.Endpoints())
}

// The proxy attaches nothing to a request: a plain-HTTP request and a
// tunnel reach the host with no Authorization the process did not send,
// and the process's own Authorization reaches it as the process sent it.
// Only Proxy-Authorization, which is the proxy's, is taken off.
func TestTheProxyAttachesNoAuthorization(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Authorization")+"|"+r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		fmt.Fprint(w, "ok")
	}))
	t.Cleanup(srv.Close)
	port, _ := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	p := newProxy(t, names{"api.allowed.test": "127.0.0.1"}, "127.0.0.0/8")
	ep, err := p.Open(Rules{Allow: []string{"api.allowed.test"}}, shortDir(t))
	require.NoError(t, err)
	defer ep.Close()
	c := client(ep)

	code, _ := get(t, c, fmt.Sprintf("http://api.allowed.test:%d/", port))
	assert.Equal(t, http.StatusOK, code)
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://api.allowed.test:%d/me", port), nil)
	req.Header.Set("Authorization", "Bearer made-up-own")
	req.Header.Set("Proxy-Authorization", "Basic made-up-proxy")
	resp, err := c.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// a tunnel, without and with the process's own header
	for _, own := range []string{"", "Bearer made-up-own"} {
		conn, err := net.Dial("tcp", ep.Addr)
		require.NoError(t, err)
		fmt.Fprintf(conn, "CONNECT api.allowed.test:%d HTTP/1.1\r\nHost: api.allowed.test:%d\r\n\r\n", port, port)
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		header := ""
		if own != "" {
			header = "Authorization: " + own + "\r\n"
		}
		fmt.Fprintf(conn, "GET /t HTTP/1.1\r\nHost: api.allowed.test\r\n%sConnection: close\r\n\r\n", header)
		resp, err = http.ReadResponse(br, nil)
		require.NoError(t, err)
		_, _ = io.ReadAll(resp.Body)
		conn.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"|", "Bearer made-up-own|", "|", "Bearer made-up-own|"}, got)
}

// Each connection a command asks for to a host outside the machine is
// told once it is decided: the host, the port, and whether it was allowed,
// with the rule that refused it. Nothing more is told, because nothing
// more may be: not the path, not a query, not a header, not a body. A
// connection to one of the workspace's own ports is not told.
func TestTheProxyTellsOfEachConnectionAndNothingMoreThanItsHost(t *testing.T) {
	_, port := upstream(t, "up")
	own, ownPort := upstream(t, "own")
	_ = own
	p := newProxy(t, names{"api.allowed.test": "127.0.0.1", "denied.test": "127.0.0.1", "meta.test": "169.254.169.254"}, "127.0.0.0/8")
	var mu sync.Mutex
	var told []Connection
	ep, err := p.Open(Rules{Allow: []string{"api.allowed.test", "meta.test", "nowhere.test"}, Loopback: func() []int { return []int{ownPort} },
		Record: func(c Connection) {
			mu.Lock()
			defer mu.Unlock()
			told = append(told, c)
		}}, shortDir(t))
	require.NoError(t, err)
	defer ep.Close()
	c := client(ep)

	// what a request can carry beside its host: a path, a query, a header, a body
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://api.allowed.test:%d/private/path?token=query-secret", port), strings.NewReader("body-secret"))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer header-secret")
	req.Header.Set("Cookie", "session=cookie-secret")
	resp, err := c.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	code, _ := get(t, c, fmt.Sprintf("http://denied.test:%d/other/path?q=1", port))
	require.Equal(t, http.StatusForbidden, code)
	code, _ = get(t, c, fmt.Sprintf("http://meta.test:%d/latest/meta-data", port))
	require.Equal(t, http.StatusForbidden, code)
	code, _ = get(t, c, fmt.Sprintf("http://nowhere.test:%d/", port))
	require.Equal(t, http.StatusBadGateway, code)
	// a tunnel, as an https client opens one
	conn, err := net.Dial("tcp", ep.Addr)
	require.NoError(t, err)
	fmt.Fprintf(conn, "CONNECT denied.test:443 HTTP/1.1\r\nHost: denied.test:443\r\n\r\n")
	_, err = http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	conn.Close()
	// the workspace's own server, through the proxy: not told
	code, _ = get(t, c, fmt.Sprintf("http://127.0.0.1:%d/", ownPort))
	require.Equal(t, http.StatusOK, code)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []Connection{
		{Host: "api.allowed.test", Port: port, Allowed: true},
		{Host: "denied.test", Port: port, Why: NotAllowed},
		{Host: "meta.test", Port: port, Why: NotReached},
		{Host: "nowhere.test", Port: port, Allowed: true, Failed: true},
		{Host: "denied.test", Port: 443, Why: NotAllowed},
	}, told)
	all := fmt.Sprintf("%+v", told)
	for _, never := range []string{"private", "path", "query-secret", "header-secret", "cookie-secret", "body-secret", "meta-data", "Bearer"} {
		assert.NotContains(t, all, never)
	}
}
