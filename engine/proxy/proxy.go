// Package proxy is the coding module's egress (docs/coding-tools-design.md
// §3 "Network"): one HTTP CONNECT and SOCKS5 proxy per node on loopback,
// outside every sandbox, the only route a workspace's processes have out.
// Each workspace has its own endpoint (Open: a loopback port, and a Unix
// socket for bubblewrap's helper) bound to the workspace's rules, so the
// proxy knows whose a connection is without a credential in the child's
// environment.
//
// A host is admitted when the workspace's allowlist (coding.network.allow)
// names it, exactly or as *.suffix; the proxy resolves it itself and
// refuses an address the node's egress guard refuses (loopback, private,
// link-local and the metadata address, multicast, unless the operator
// allowed it with --http-allow), then dials that address, never the name
// again (DNS rebinding). Loopback is reached only at the ports the
// workspace's own processes bound (a dev server), whatever the operator
// allows. TLS is not terminated: a CONNECT is a tunnel, and domain
// fronting is the known gap. The proxy attaches nothing to a request: a
// request reaches its host with the headers the process sent, less
// Proxy-Authorization, and a tunnel as the process wrote it.
//
// It imports egress only.
package proxy

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/loaapp/workspace/egress"
)

// Guard is the node's address guard (*egress.Guard).
type Guard interface {
	CheckAddr(ip netip.Addr, port uint16, hostAllowed bool) error
}

// Options build a Proxy.
type Options struct {
	// Guard refuses the addresses the node never reaches; required.
	Guard Guard
	// Resolver resolves an admitted name (nil: net.DefaultResolver).
	Resolver egress.Resolver
	// Dial opens the upstream connection to an admitted address (nil: a
	// TCP dial).
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// DialTimeout bounds an upstream dial (0: 30s).
	DialTimeout time.Duration
}

// Proxy is the node's proxy: its endpoints, one per workspace.
type Proxy struct {
	o Options

	mu        sync.Mutex
	endpoints map[*Endpoint]bool
}

// New is a proxy over o.
func New(o Options) *Proxy {
	if o.Resolver == nil {
		o.Resolver = net.DefaultResolver
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = 30 * time.Second
	}
	if o.Dial == nil {
		d := &net.Dialer{Timeout: o.DialTimeout}
		o.Dial = d.DialContext
	}
	return &Proxy{o: o, endpoints: map[*Endpoint]bool{}}
}

// Rules are one workspace's.
type Rules struct {
	// Allow are the hosts coding.network.allow names: exact, or *.suffix
	// for the subdomains of suffix.
	Allow []string
	// Loopback are the loopback ports the workspace's own processes bound
	// now (nil: none).
	Loopback func() []int
	// PortSocket is the Unix socket a bound port is reached through
	// (bubblewrap's helper publishes them), "" for a TCP dial.
	PortSocket func(port int) string
	// Record is told of each connection a command asked for to a host
	// outside the machine, once it is decided: the host, the port, and
	// whether it was allowed. It is the whole of what the proxy knows of a
	// connection and may say: never a path, a query, a header or a body,
	// which for a CONNECT it never sees. A connection to one of the
	// workspace's own ports is not recorded. Nil: nothing is told.
	Record func(Connection)
}

// Connection is one connection a command asked the proxy for, as it was
// decided.
type Connection struct {
	Host string
	Port int
	// Allowed says the rules let it through. Why says, for one that was
	// not, which rule refused it: NotAllowed, NotReached or NotAPort.
	Allowed bool
	Why     string
	// Failed says an allowed connection could not be made (the host did
	// not resolve, or did not answer).
	Failed bool
}

// Why a connection was refused.
const (
	// NotAllowed: the host is not among the hosts the workspace may reach.
	NotAllowed = "the host is not allowed"
	// NotReached: the host resolves to an address the machine's guard does
	// not let a workspace reach (its own, a private network's).
	NotReached = "the host's address is not one a workspace reaches"
	// NotAPort: the port is no port.
	NotAPort = "not a port"
)

// Endpoint is one workspace's way to the proxy: a loopback port (what
// HTTP_PROXY names) and a Unix socket (what bubblewrap's helper forwards
// to).
type Endpoint struct {
	Addr   string
	Socket string

	p     *Proxy
	rules Rules
	tcp   net.Listener
	unix  net.Listener
	ctx   context.Context
	stop  context.CancelFunc

	mu       sync.Mutex
	refusals []string
}

// maxRefusals bounds the refusals an endpoint keeps between reads.
const maxRefusals = 20

// Open makes an endpoint for rules: 127.0.0.1 on a free port, and
// socketDir/proxy.sock.
func (p *Proxy) Open(rules Rules, socketDir string) (*Endpoint, error) {
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("the proxy's endpoint: %w", err)
	}
	sock := filepath.Join(socketDir, "proxy.sock")
	_ = os.Remove(sock)
	unix, err := net.Listen("unix", sock)
	if err != nil {
		tcp.Close()
		return nil, fmt.Errorf("the proxy's socket: %w", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	e := &Endpoint{Addr: tcp.Addr().String(), Socket: sock, p: p, rules: rules, tcp: tcp, unix: unix, ctx: ctx, stop: stop}
	p.mu.Lock()
	p.endpoints[e] = true
	p.mu.Unlock()
	go e.serve(tcp)
	go e.serve(unix)
	return e, nil
}

// Endpoints is how many endpoints are open.
func (p *Proxy) Endpoints() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.endpoints)
}

// Close stops the endpoint's listeners (a tunnel open now ends with its
// sides) and its dials.
func (e *Endpoint) Close() error {
	e.stop()
	err := e.tcp.Close()
	_ = e.unix.Close()
	_ = os.Remove(e.Socket)
	e.p.mu.Lock()
	delete(e.p.endpoints, e)
	e.p.mu.Unlock()
	return err
}

// Refusals are the connections refused since the last read, each a line
// naming the host and why (what a command's result tells the agent).
func (e *Endpoint) Refusals() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.refusals
	e.refusals = nil
	return out
}

func (e *Endpoint) refuse(line string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.refusals) < maxRefusals && !slices.Contains(e.refusals, line) {
		e.refusals = append(e.refusals, line)
	}
}

func (e *Endpoint) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go e.handle(c)
	}
}

// handle reads a connection's first byte: SOCKS5 (5), else HTTP.
func (e *Endpoint) handle(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	if first[0] == 5 {
		e.socks(c, br)
		return
	}
	e.http(c, br)
}

// Refused is a target the rules refuse; Unreachable one that could not be
// reached.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return r.Reason }

// dial is the rules applied to host:port and the upstream connection, and
// the telling of what was decided.
func (e *Endpoint) dial(host string, port int) (net.Conn, error) {
	c, conn, err := e.decide(host, port)
	if e.rules.Record != nil && conn.Host != "" {
		conn.Failed = conn.Allowed && err != nil
		e.rules.Record(conn)
	}
	return c, err
}

// decide is the rules applied to host:port, the upstream connection, and
// what to tell of it: a Connection with no host is one that is not told (a
// port of the workspace's own).
func (e *Endpoint) decide(host string, port int) (net.Conn, Connection, error) {
	c, why, err := e.dialTo(host, port)
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if why == ownPort {
		return c, Connection{}, err
	}
	return c, Connection{Host: host, Port: port, Allowed: why == "", Why: why}, err
}

// ownPort marks a connection to one of the workspace's own ports.
const ownPort = "own"

// dialTo is the rules applied to host:port and the upstream connection.
// why is "" for a connection the rules allowed, ownPort for one to the
// workspace's own loopback, else the rule that refused it.
func (e *Endpoint) dialTo(host string, port int) (c net.Conn, why string, err error) {
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if port <= 0 || port > 65535 {
		return nil, NotAPort, &Refused{Reason: fmt.Sprintf("%s:%d: not a port", host, port)}
	}
	target := net.JoinHostPort(host, strconv.Itoa(port))
	if ip, err := netip.ParseAddr(host); (err == nil && ip.Unmap().IsLoopback()) || host == "localhost" {
		var bound []int
		if e.rules.Loopback != nil {
			bound = e.rules.Loopback()
		}
		if !slices.Contains(bound, port) {
			return nil, ownPort, &Refused{Reason: fmt.Sprintf("%s: nothing this workspace started listens on port %d now; the ports its processes have bound: %s. A server just started may not have bound its port yet: wait for it with `process_wait` until `listening`", target, port, ports(bound))}
		}
		if e.rules.PortSocket != nil {
			if sock := e.rules.PortSocket(port); sock != "" {
				c, err := e.p.o.Dial(e.ctx, "unix", sock)
				return c, ownPort, err
			}
		}
		c, err := e.p.o.Dial(e.ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		return c, ownPort, err
	}
	if !allowed(e.rules.Allow, host) {
		return nil, NotAllowed, &Refused{Reason: fmt.Sprintf("%s is not in coding.network.allow (%s)", host, strings.Join(orNone(e.rules.Allow), ", "))}
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		ctx, cancel := context.WithTimeout(e.ctx, e.p.o.DialTimeout)
		addrs, err := e.p.o.Resolver.LookupIPAddr(ctx, host)
		cancel()
		if err != nil || len(addrs) == 0 {
			return nil, "", fmt.Errorf("%s does not resolve", host)
		}
		for _, a := range addrs {
			if ip, ok := netip.AddrFromSlice(a.IP); ok {
				ips = append(ips, ip.Unmap())
			}
		}
	}
	for _, ip := range ips {
		if err := e.p.o.Guard.CheckAddr(ip, uint16(port), false); err != nil {
			return nil, NotReached, &Refused{Reason: fmt.Sprintf("%s resolves to an address this node does not reach: %v", host, err)}
		}
	}
	var last error
	for _, ip := range ips {
		c, err := e.p.o.Dial(e.ctx, "tcp", netip.AddrPortFrom(ip, uint16(port)).String())
		if err == nil {
			return c, "", nil
		}
		last = err
	}
	return nil, "", fmt.Errorf("%s: %v", target, last)
}

func ports(xs []int) string {
	if len(xs) == 0 {
		return "none"
	}
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, ", ")
}

func orNone(xs []string) []string {
	if len(xs) == 0 {
		return []string{"empty"}
	}
	return xs
}

// allowed says the allowlist admits host: an exact entry, or *.suffix for
// a subdomain of suffix (never suffix itself).
func allowed(list []string, host string) bool {
	for _, a := range list {
		a = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(a)), ".")
		if suffix, ok := strings.CutPrefix(a, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if a == host {
			return true
		}
	}
	return false
}

// http serves one HTTP request: a CONNECT is a tunnel, any other an
// absolute-form request forwarded with Connection: close.
func (e *Endpoint) http(c net.Conn, br *bufio.Reader) {
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	host, portText := req.URL.Hostname(), req.URL.Port()
	if req.Method == http.MethodConnect {
		h, p, err := net.SplitHostPort(req.Host)
		if err != nil {
			writeStatus(c, http.StatusBadRequest, "CONNECT names host:port")
			return
		}
		host, portText = h, p
	} else if host == "" {
		writeStatus(c, http.StatusBadRequest, "a proxied request names an absolute URL")
		return
	}
	if portText == "" {
		portText = "80"
		if req.URL.Scheme == "https" {
			portText = "443"
		}
	}
	port, _ := strconv.Atoi(portText)
	up, err := e.dial(host, port)
	if err != nil {
		var r *Refused
		if errors.As(err, &r) {
			e.refuse(r.Reason)
			writeStatus(c, http.StatusForbidden, "refused by the workspace's proxy: "+r.Reason)
			return
		}
		writeStatus(c, http.StatusBadGateway, "the workspace's proxy could not reach "+host+": "+err.Error())
		return
	}
	defer up.Close()
	if req.Method == http.MethodConnect {
		if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		pipe(c, up, br)
		return
	}
	req.Close = true
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authorization")
	if err := req.Write(up); err != nil {
		writeStatus(c, http.StatusBadGateway, "the workspace's proxy: "+err.Error())
		return
	}
	_, _ = io.Copy(c, up)
}

func writeStatus(c net.Conn, code int, text string) {
	body := text + "\n"
	fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		code, http.StatusText(code), len(body), body)
}

// socks serves one SOCKS5 CONNECT, without authentication.
func (e *Endpoint) socks(c net.Conn, br *bufio.Reader) {
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(br, hdr); err != nil {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	if !slices.Contains(methods, 0) {
		_, _ = c.Write([]byte{5, 0xff})
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(br, req); err != nil {
		return
	}
	reply := func(code byte) { _, _ = c.Write([]byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0}) }
	if req[1] != 1 {
		reply(7) // command not supported
		return
	}
	var host string
	switch req[3] {
	case 1:
		b := make([]byte, 4)
		if _, err := io.ReadFull(br, b); err != nil {
			return
		}
		host = netip.AddrFrom4([4]byte(b)).String()
	case 4:
		b := make([]byte, 16)
		if _, err := io.ReadFull(br, b); err != nil {
			return
		}
		host = netip.AddrFrom16([16]byte(b)).String()
	case 3:
		n, err := br.ReadByte()
		if err != nil {
			return
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(br, b); err != nil {
			return
		}
		host = string(b)
	default:
		reply(8) // address type not supported
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(br, pb); err != nil {
		return
	}
	up, err := e.dial(host, int(binary.BigEndian.Uint16(pb)))
	if err != nil {
		var r *Refused
		if errors.As(err, &r) {
			e.refuse(r.Reason)
			reply(2) // connection not allowed by ruleset
			return
		}
		reply(4) // host unreachable
		return
	}
	defer up.Close()
	reply(0)
	pipe(c, up, br)
}

// pipe copies both ways until both sides end: what the client buffered
// first (br), then the connection itself.
func pipe(c, up net.Conn, br *bufio.Reader) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(up, br)
		closeWrite(up)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(c, up)
		closeWrite(c)
	}()
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}
