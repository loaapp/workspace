// Package egress is the node's address guard for outbound HTTP
// (docs/http-design.md §4): what arbor:http's calls and the outbound
// target's webhooks (docs/resource-design.md §5) may reach. A request goes
// to the public internet over https and nothing else, unless the operator
// allows more (--http-allow). Refused by default: loopback, RFC 1918,
// CGNAT, link-local (the cloud metadata address among it), unspecified,
// multicast, IPv6 ULA and link-local, and the IPv4-mapped forms of all of
// these. The node's own address is refused even when allowed.
//
// It imports nothing of ours: a caller maps its errors (Refused,
// Unresolved, BadTarget, BadAllow) to its own codes.
package egress

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Resolver resolves a host name to its addresses; net.DefaultResolver is
// one.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Refused is a target the guard refuses: a private, loopback or
// link-local address the operator did not allow, plain http to one it did
// not, or the node's own address.
type Refused struct{ Reason string }

func (e *Refused) Error() string { return e.Reason }

// Unresolved is a host that does not resolve (a connect failure).
type Unresolved struct {
	Host string
	Err  error
}

func (e *Unresolved) Error() string { return e.Host + " does not resolve" }
func (e *Unresolved) Unwrap() error { return e.Err }

// BadTarget is a URL the guard cannot judge (no port a request may use).
type BadTarget struct{ Reason string }

func (e *BadTarget) Error() string { return e.Reason }

// BadAllow is an --http-allow entry that is neither a CIDR nor host:port.
type BadAllow struct{ Entry string }

func (e *BadAllow) Error() string {
	return fmt.Sprintf("%q is neither a CIDR nor host:port", e.Entry)
}

// Guard is the operator's exemptions and the node's own addresses.
type Guard struct {
	nets  []netip.Prefix
	hosts map[string]bool // "host:port", lower-case
	self  []netip.AddrPort
}

// New is the guard over the operator's exemptions (allow: CIDRs and
// host:port pairs) and where the node serves (self: listen addresses; one
// the guard cannot read names nothing to refuse). A bad allow entry is a
// *BadAllow.
func New(allow, self []string) (*Guard, error) {
	g := &Guard{hosts: map[string]bool{}}
	for _, e := range allow {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if p, err := netip.ParsePrefix(e); err == nil {
			g.nets = append(g.nets, p.Masked())
			continue
		}
		host, port, err := net.SplitHostPort(e)
		if err != nil || host == "" || port == "" {
			return nil, &BadAllow{Entry: e}
		}
		g.hosts[strings.ToLower(net.JoinHostPort(host, port))] = true
	}
	g.self = parseSelf(self)
	return g, nil
}

func parseSelf(entries []string) []netip.AddrPort {
	var out []netip.AddrPort
	for _, e := range entries {
		host, port, err := net.SplitHostPort(strings.TrimSpace(e))
		if err != nil {
			continue // a listen address the guard cannot read names nothing to refuse
		}
		if host == "" {
			host = "0.0.0.0"
		}
		ap, err := netip.ParseAddrPort(net.JoinHostPort(host, port))
		if err != nil {
			if strings.EqualFold(host, "localhost") {
				ap, err = netip.ParseAddrPort(net.JoinHostPort("127.0.0.1", port))
			}
			if err != nil {
				continue
			}
		}
		out = append(out, ap)
	}
	return out
}

// Blocked reports whether ip is an address no request reaches by default.
func Blocked(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || cgnat.Contains(ip) || thisNetwork.Contains(ip)
}

var (
	cgnat       = netip.MustParsePrefix("100.64.0.0/10")
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
)

// allowedNet says the operator allowed ip.
func (g *Guard) allowedNet(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range g.nets {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// isSelf says ip:port is where this node serves: the same address, or a
// loopback one when the node listens on every address.
func (g *Guard) isSelf(ip netip.Addr, port uint16) bool {
	ip = ip.Unmap()
	for _, s := range g.self {
		if s.Port() != port {
			continue
		}
		if s.Addr().Unmap() == ip || (s.Addr().IsUnspecified() && (ip.IsLoopback() || ip.IsUnspecified())) {
			return true
		}
	}
	return false
}

// CheckAddr is the guard on one resolved address; hostAllowed says the
// operator allowed the request's host:port by name.
func (g *Guard) CheckAddr(ip netip.Addr, port uint16, hostAllowed bool) error {
	if g.isSelf(ip, port) {
		return &Refused{Reason: fmt.Sprintf("%s is this node's own address; reach the node through arbor:node, not over HTTP", netip.AddrPortFrom(ip, port))}
	}
	if Blocked(ip) && !hostAllowed && !g.allowedNet(ip) {
		return &Refused{Reason: fmt.Sprintf("%s is a private, loopback or link-local address; the operator allows such targets with --http-allow", ip)}
	}
	return nil
}

// dialControl re-checks the address the transport is about to connect
// to, after its own resolution: a name that resolved to a public address
// for the guard and to a private one for the dial is refused here. For a
// host:port the operator allowed by name, only the node's own address is.
func (g *Guard) dialControl(hostAllowed bool) func(string, string, syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return &Refused{Reason: fmt.Sprintf("cannot read the address %q", address)}
		}
		return g.CheckAddr(ap.Addr(), ap.Port(), hostAllowed)
	}
}

// DialContext is a guarded transport's dialer: addr is the request's
// host:port before resolution, so an operator's host:port exemption
// applies by name, and every address the dialer connects to is checked
// (which defeats DNS rebinding).
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	allowed := g.hosts[strings.ToLower(addr)]
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: g.dialControl(allowed)}
	return d.DialContext(ctx, network, addr)
}

// Transport is a transport that reads no proxy from the environment and
// whose dialer refuses an address the guard refuses, at connect time.
func (g *Guard) Transport() *http.Transport {
	return &http.Transport{
		Proxy: nil, DialContext: g.DialContext, ForceAttemptHTTP2: true,
		MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}

// PortOf is u's port, or its scheme's.
func PortOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "http" {
		return "80"
	}
	return "443"
}

// Check is the guard on a URL about to be sent: its scheme, the operator's
// host:port exemptions, and every address its host resolves to (through
// r; nil is net.DefaultResolver). allowed says whether the target is one
// the operator allowed. A name that does not resolve is *Unresolved.
func (g *Guard) Check(ctx context.Context, u *url.URL, r Resolver) (allowed bool, err error) {
	if r == nil {
		r = net.DefaultResolver
	}
	host, port := u.Hostname(), PortOf(u)
	var p uint16
	if _, err := fmt.Sscanf(port, "%d", &p); err != nil {
		return false, &BadTarget{Reason: fmt.Sprintf("%q has no port a request may use", u.Redacted())}
	}
	hostAllowed := g.hosts[strings.ToLower(net.JoinHostPort(host, port))]
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		addrs, err := r.LookupIPAddr(ctx, host)
		if err != nil || len(addrs) == 0 {
			return false, &Unresolved{Host: host, Err: err}
		}
		for _, a := range addrs {
			if ip, ok := netip.AddrFromSlice(a.IP); ok {
				ips = append(ips, ip)
			}
		}
	}
	netsAllowed := len(ips) > 0
	for _, ip := range ips {
		if err := g.CheckAddr(ip, p, hostAllowed); err != nil {
			return false, err
		}
		netsAllowed = netsAllowed && g.allowedNet(ip)
	}
	allowed = hostAllowed || netsAllowed
	if u.Scheme != "https" && !(u.Scheme == "http" && allowed) {
		return false, &Refused{Reason: fmt.Sprintf("%s://%s: only https, or http to an address the operator allows with --http-allow", u.Scheme, u.Host)}
	}
	return allowed, nil
}

// PrivateHost says a URL names a loopback host, or an address literal the
// guard refuses by default: the static check (no resolution) a settings
// check makes of a URL a node refuses unless the operator allows it.
func PrivateHost(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return Blocked(ip)
}
